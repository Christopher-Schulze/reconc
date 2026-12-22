package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const maxSourceBytes = 2 << 20

var (
	mainElement   = regexp.MustCompile(`(?is)<main\b[^>]*>(.*?)</main\s*>`)
	scriptElement = regexp.MustCompile(`(?is)<script\b[^>]*>.*?</script\s*>`)
	styleElement  = regexp.MustCompile(`(?is)<style\b[^>]*>.*?</style\s*>`)
	htmlComment   = regexp.MustCompile(`(?s)<!--.*?-->`)
	htmlTag       = regexp.MustCompile(`<[^>]*>`)
	preElement    = regexp.MustCompile(`(?is)<pre\b[^>]*>(.*?)</pre\s*>`)
	htmlLineBreak = regexp.MustCompile(`(?i)<br\s*/?>`)
	// codeFence matches a trimmed code fence line: its marker run and info
	// string, which never contains a backtick after a backtick run.
	codeFence = regexp.MustCompile("^(?:(`{3,})([^`]*)|(~{3,})(.*))$")
	// delimiterCell and compactDelimiterRow match GFM table delimiter cells.
	delimiterCell       = regexp.MustCompile(`^:?-+:?$`)
	compactDelimiterRow = regexp.MustCompile(`^\|(:?-+:?\|)+$`)
	delimiterHyphens    = regexp.MustCompile(`-+`)
)

func digest(body []byte) string {
	value := sha256.Sum256(body)
	return hex.EncodeToString(value[:])
}

// contractDigest pins a source's contract by its normalized text. A markdown
// contract additionally ignores only presentation the CommonMark and GFM
// specifications define as meaningless: the info string of a fenced code
// block, which is not rendered as content, and the number of hyphens in a
// table delimiter cell. Code block lines, escapes, operators, quoting,
// alignment colons, and every other character stay significant.
func contractDigest(contract []byte, mode string) string {
	if mode != "markdown" {
		return digest(contract)
	}
	lines := strings.Split(string(contract), "\n")
	open := ""
	for index, line := range lines {
		if open != "" {
			if closesFence(line, open) {
				open = ""
			}
			continue
		}
		if marker, ok := fenceOpener(line); ok {
			open = marker
			lines[index] = marker
			continue
		}
		// Prose lines are trimmed; a line that starts with whitespace is an
		// indented code line and stays exact.
		if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			continue
		}
		lines[index] = normalizeDelimiterCells(line)
	}
	return digest([]byte(strings.Join(lines, "\n")))
}

// normalizeDelimiterCells rewrites table delimiter cells in one collapsed
// prose line to three hyphens each.
func normalizeDelimiterCells(line string) string {
	spans := codeSpanRanges(line)
	tokens := strings.Split(line, " ")
	var out strings.Builder
	offset := 0
	for index, token := range tokens {
		if index > 0 {
			out.WriteByte(' ')
		}
		inCode := false
		for _, span := range spans {
			inCode = inCode || offset < span[1] && span[0] < offset+len(token)
		}
		if !inCode && (compactDelimiterRow.MatchString(token) ||
			delimiterCell.MatchString(token) && index > 0 && index+1 < len(tokens) && tokens[index-1] == "|" && tokens[index+1] == "|") {
			token = delimiterHyphens.ReplaceAllString(token, "---")
		}
		out.WriteString(token)
		offset += len(token) + 1
	}
	return out.String()
}

// fenceOpener reports the marker run of a code fence opening line.
func fenceOpener(line string) (string, bool) {
	match := codeFence.FindStringSubmatch(strings.TrimSpace(line))
	if match == nil {
		return "", false
	}
	return match[1] + match[3], true
}

// closesFence reports a bare fence of the opening kind and at least its
// length, which ends a fenced code block.
func closesFence(line, open string) bool {
	match := codeFence.FindStringSubmatch(strings.TrimSpace(line))
	if match == nil || strings.TrimSpace(match[2]+match[4]) != "" {
		return false
	}
	marker := match[1] + match[3]
	return marker[0] == open[0] && len(marker) >= len(open)
}

// normalizeMarkdown collapses whitespace in prose and keeps code exactly as
// written: fenced and indented code blocks line by line, including trailing
// whitespace and blank lines inside them, and inline code spans with their
// spaces. Each prose run and each code line is one output line; only fence
// lines, which carry no content, are trimmed.
func normalizeMarkdown(text string) string {
	var output []string
	var prose []string
	// Blank lines belong to an indented code block only when code follows.
	var pendingBlank []string
	flushProse := func() {
		if collapsed := collapseProse(prose); collapsed != "" {
			output = append(output, collapsed)
		}
		prose = prose[:0]
	}
	open := ""
	afterBlank, indented := true, false
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimRight(line, " \t")
		switch {
		case open != "" && closesFence(trimmed, open):
			output = append(output, strings.TrimSpace(trimmed))
			open = ""
		case open != "":
			output = append(output, line)
		case trimmed == "":
			afterBlank = true
			if indented {
				pendingBlank = append(pendingBlank, line)
			}
			prose = append(prose, "")
		case (afterBlank || indented) && indentedCodeLine(trimmed):
			flushProse()
			output = append(output, pendingBlank...)
			output = append(output, line)
			pendingBlank = pendingBlank[:0]
			afterBlank, indented = false, true
		default:
			pendingBlank = pendingBlank[:0]
			afterBlank, indented = false, false
			if marker, ok := fenceOpener(trimmed); ok {
				flushProse()
				output = append(output, strings.TrimSpace(trimmed))
				open = marker
				continue
			}
			prose = append(prose, line)
		}
	}
	flushProse()
	return strings.Join(output, "\n")
}

// indentedCodeLine reports a line indented by at least four columns, counting
// a tab as four, which CommonMark reads as indented code after a blank line.
func indentedCodeLine(line string) bool {
	columns := 0
	for _, character := range line {
		switch character {
		case ' ':
			columns++
		case '\t':
			columns += 4 - columns%4
		default:
			return columns >= 4
		}
		if columns >= 4 {
			return true
		}
	}
	return false
}

// collapseProse joins the paragraphs of a prose run with single spaces and
// collapses every whitespace run outside inline code spans to one space. As
// CommonMark parses a paragraph, each line loses its leading whitespace and a
// code span keeps its spaces exactly, a line end inside it reading as one
// space. Backtick runs without a closing run of the same length are literal.
func collapseProse(lines []string) string {
	var paragraphs []string
	var current []string
	flush := func() {
		if collapsed := collapseParagraph(strings.Join(current, "\n")); collapsed != "" {
			paragraphs = append(paragraphs, collapsed)
		}
		current = current[:0]
	}
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			flush()
			continue
		}
		current = append(current, strings.TrimLeft(line, " \t"))
	}
	flush()
	return strings.Join(paragraphs, " ")
}

func collapseParagraph(text string) string {
	var out strings.Builder
	pendingSpace := false
	write := func(fragment string) {
		if pendingSpace && out.Len() > 0 {
			out.WriteByte(' ')
		}
		pendingSpace = false
		out.WriteString(fragment)
	}
	spans := codeSpanRanges(text)
	for index := 0; index < len(text); {
		if len(spans) > 0 && spans[0][0] == index {
			write(strings.ReplaceAll(text[spans[0][0]:spans[0][1]], "\n", " "))
			index = spans[0][1]
			spans = spans[1:]
			continue
		}
		character, size := utf8.DecodeRuneInString(text[index:])
		if unicode.IsSpace(character) {
			pendingSpace = true
		} else {
			write(text[index : index+size])
		}
		index += size
	}
	return out.String()
}

// codeSpanRanges returns the byte ranges of the inline code spans in text,
// backticks included. A backslash-escaped backtick opens no span, and a
// backtick run without a closing run of the same length is literal text.
func codeSpanRanges(text string) [][2]int {
	var spans [][2]int
	for index := 0; index < len(text); {
		// Escaped backslashes form pairs; only an unpaired backslash
		// escapes the following backtick.
		if text[index] == '\\' && index+1 < len(text) &&
			(text[index+1] == '\\' || text[index+1] == '`') {
			index += 2
			continue
		}
		if text[index] != '`' {
			index++
			continue
		}
		run := len(text[index:]) - len(strings.TrimLeft(text[index:], "`"))
		if closing := closingBacktickRun(text, index+run, run); closing >= 0 {
			spans = append(spans, [2]int{index, closing + run})
			index = closing + run
			continue
		}
		index += run
	}
	return spans
}

// closingBacktickRun returns the start of the first backtick run of exactly
// length at or after from, or -1.
func closingBacktickRun(text string, from, length int) int {
	for index := from; index < len(text); {
		if text[index] != '`' {
			index++
			continue
		}
		run := len(text[index:]) - len(strings.TrimLeft(text[index:], "`"))
		if run == length {
			return index
		}
		index += run
	}
	return -1
}

// normalizeHTML collapses whitespace in rendered prose and keeps the text of
// every pre element exactly, where browsers render all whitespace. Markup
// inside pre, such as highlighting spans, renders no text and is removed;
// the one line feed that HTML ignores right after the pre start tag is
// dropped.
func normalizeHTML(text string) string {
	var output []string
	collapse := func(fragment string) {
		if words := strings.Fields(html.UnescapeString(htmlTag.ReplaceAllString(fragment, " "))); len(words) > 0 {
			output = append(output, strings.Join(words, " "))
		}
	}
	last := 0
	for _, match := range preElement.FindAllStringSubmatchIndex(text, -1) {
		collapse(text[last:match[0]])
		code := htmlLineBreak.ReplaceAllString(strings.TrimPrefix(text[match[2]:match[3]], "\n"), "\n")
		if code = html.UnescapeString(htmlTag.ReplaceAllString(code, "")); code != "" {
			output = append(output, code)
		}
		last = match[1]
	}
	collapse(text[last:])
	return strings.Join(output, "\n")
}

func sourceClient() *http.Client {
	return &http.Client{
		Timeout: 15 * time.Second,
		CheckRedirect: func(request *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return errors.New("source redirect limit exceeded")
			}
			return validateSourceURL(request.URL.String())
		},
	}
}

func validateSourceURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Port() != "" {
		return errors.New("source requires an official HTTPS URL without credentials, query, fragment or port")
	}
	switch u.Host {
	case "raw.githubusercontent.com", "learn.chatgpt.com", "developers.openai.com",
		"docs.devin.ai", "code.claude.com", "antigravity.google",
		"moonshotai.github.io", "docs.grok.com", "zcode.z.ai", "git-scm.com", "docs.github.com":
		return nil
	default:
		return fmt.Errorf("unrecognized source origin %q", u.Host)
	}
}

// fetchSource loads one source and repeats once after a transient failure.
func fetchSource(ctx context.Context, client *http.Client, source sourceProbe) ([]byte, error) {
	body, transient, err := fetchSourceOnce(ctx, client, source)
	if err != nil && transient && ctx.Err() == nil {
		body, _, err = fetchSourceOnce(ctx, client, source)
	}
	return body, err
}

func fetchSourceOnce(ctx context.Context, client *http.Client, source sourceProbe) ([]byte, bool, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, source.URL, nil)
	if err != nil {
		return nil, false, err
	}
	request.Header.Set("Accept", "text/markdown,text/plain,text/html")
	request.Header.Set("User-Agent", "Reconc-host-contract-review/1")
	response, err := client.Do(request)
	if err != nil {
		return nil, true, fmt.Errorf("fetch source: %w", err)
	}
	body, readErr := io.ReadAll(io.LimitReader(response.Body, maxSourceBytes+1))
	closeErr := response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, response.StatusCode >= 500, fmt.Errorf("source HTTP status %d", response.StatusCode)
	}
	if readErr != nil {
		return nil, true, fmt.Errorf("read source: %w", readErr)
	}
	if closeErr != nil {
		return nil, true, fmt.Errorf("close source: %w", closeErr)
	}
	if len(body) > maxSourceBytes {
		return nil, false, errors.New("source exceeds 2 MiB byte limit")
	}
	text, err := normalizeSource(body, source.Normalization)
	return text, false, err
}

func normalizeSource(body []byte, mode string) ([]byte, error) {
	if len(body) == 0 || !utf8.Valid(body) || bytes.IndexByte(body, 0) >= 0 {
		return nil, errors.New("source is empty or not valid UTF-8 text")
	}
	text := strings.ReplaceAll(string(body), "\r\n", "\n")
	if mode == "html" {
		text = scriptElement.ReplaceAllString(text, "")
		text = styleElement.ReplaceAllString(text, "")
		text = htmlComment.ReplaceAllString(text, "")
		if match := mainElement.FindStringSubmatch(text); len(match) == 2 {
			text = match[1]
		}
	} else if strings.Contains(strings.ToLower(text), "<!doctype html") || strings.Contains(strings.ToLower(text), "<html") {
		return nil, errors.New("source returned HTML instead of the expected text contract")
	}
	switch mode {
	case "source":
		// Source code stays exact apart from CRLF line endings.
	case "markdown":
		text = normalizeMarkdown(text)
	case "html":
		text = normalizeHTML(text)
	default:
		text = strings.Join(strings.Fields(text), " ")
	}
	if len(text) < 80 {
		return nil, errors.New("source has insufficient contract content")
	}
	return []byte(text), nil
}

func compareSource(ctx context.Context, client *http.Client, root, host string, source sourceProbe) comparison {
	row := comparison{Host: host, Surface: source.ID, Kind: "upstream", URL: source.URL,
		BaselineURL: source.BaselineURL, ExpectedSHA256: source.SHA256}
	body, err := fetchSource(ctx, client, source)
	if err != nil {
		completeComparison(&row, nil, err, digest)
		return row
	}
	contract, missing := contractSections(body, source.Sections)
	if missing = append(missing, missingMarkers(contract, source)...); len(missing) > 0 {
		// An incomplete extract has no digest a baseline could be compared to.
		row.Status, row.MissingMarkers = "marker_missing", missing
		return row
	}
	completeComparison(&row, contract, nil, func(contract []byte) string {
		return contractDigest(contract, source.Normalization)
	})
	if row.Status == "changed" {
		row.Changes, err = reviewChanges(ctx, client, root, host, source, contract)
		if err != nil {
			row.Changes = []string{"The changed text could not be listed: " + err.Error()}
		}
	}
	return row
}

func missingMarkers(contract []byte, source sourceProbe) []string {
	var missing []string
	for _, marker := range source.RequiredMarkers {
		if !bytes.Contains(contract, []byte(marker)) {
			missing = append(missing, marker)
		}
	}
	return missing
}

// contractSections extracts the configured sections in order, separated by
// one line feed, and names every start or end marker it could not find.
func contractSections(body []byte, sections []sourceSection) ([]byte, []string) {
	var contract bytes.Buffer
	missing := []string{}
	for index, section := range sections {
		start := bytes.Index(body, []byte(section.Start))
		if start < 0 {
			missing = append(missing, section.Start)
			continue
		}
		text := body[start:]
		if section.End != "" {
			end := bytes.Index(text[len(section.Start):], []byte(section.End))
			if end < 0 {
				missing = append(missing, section.End)
				continue
			}
			text = text[:len(section.Start)+end]
		}
		if index > 0 {
			contract.WriteByte('\n')
		}
		contract.Write(text)
	}
	return contract.Bytes(), missing
}
