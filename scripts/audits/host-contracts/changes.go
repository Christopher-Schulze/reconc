package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"reconc.dev/reconc/internal/boundedio"
)

const (
	baselineDirectory = "scripts/audits/host-contracts/baselines"
	baselineHeader    = "contract "
	passageDigestSize = 12
	maxChangeLines    = 60
	maxChangeLength   = 400
)

var emptyDigest = digest(nil)

// passageEnd splits documentation prose after a sentence and between table
// cells. Code lines and headings already are lines of their own.
var passageEnd = regexp.MustCompile(`[.!?:] | \| `)

// passages splits a contract into the units a reviewer reads.
func passages(contract []byte, normalization string) []string {
	var result []string
	add := func(text string) {
		if text = strings.TrimSpace(text); len(text) > 2 {
			result = append(result, text)
		}
	}
	for _, line := range strings.Split(string(contract), "\n") {
		if normalization == "source" {
			add(line)
			continue
		}
		start := 0
		for _, end := range passageEnd.FindAllStringIndex(line, -1) {
			add(line[start : end[1]-1])
			start = end[1]
		}
		add(line[start:])
	}
	return result
}

func passageDigest(passage string) string {
	return digest([]byte(passage))[:passageDigestSize]
}

// documentationBaseline records the digest of every reviewed passage. A later
// comparison names the new passages without republishing vendor text.
func documentationBaseline(contract []byte, source sourceProbe) []byte {
	var body bytes.Buffer
	fmt.Fprintf(&body, "%s%s\n", baselineHeader, contractDigest(contract, source.Normalization))
	seen := map[string]bool{}
	for _, passage := range passages(contract, source.Normalization) {
		if sum := passageDigest(passage); !seen[sum] {
			seen[sum] = true
			fmt.Fprintln(&body, sum)
		}
	}
	return body.Bytes()
}

func baselinePath(root, host string, source sourceProbe) string {
	return filepath.Join(root, filepath.FromSlash(baselineDirectory), host+"-"+source.ID+".txt")
}

// readDocumentationBaseline returns the reviewed passage digests. The file
// belongs to exactly the contract digest the catalog pins.
func readDocumentationBaseline(root, host string, source sourceProbe) ([]string, error) {
	body, err := boundedio.ReadRegularFile(baselinePath(root, host, source), maxSourceBytes)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(strings.TrimSuffix(string(body), "\n"), "\n")
	if lines[0] != baselineHeader+source.SHA256 {
		return nil, fmt.Errorf("baseline of %s/%s does not belong to the pinned contract digest", host, source.ID)
	}
	for _, sum := range lines[1:] {
		if len(sum) != passageDigestSize || strings.Trim(sum, "0123456789abcdef") != "" {
			return nil, fmt.Errorf("baseline of %s/%s has an invalid passage digest", host, source.ID)
		}
	}
	return lines[1:], nil
}

// validateBaselines requires the reviewed passages of every documentation page.
func validateBaselines(root string, catalog sourceCatalog) error {
	for _, host := range catalog.Hosts {
		for _, source := range host.Sources {
			if source.BaselineURL != source.URL {
				continue
			}
			if _, err := readDocumentationBaseline(root, host.Host, source); err != nil {
				return err
			}
		}
	}
	return nil
}

// reviewChanges lists what a reviewer has to read. Source code is compared
// with its immutable reviewed revision, documentation with its passages.
func reviewChanges(ctx context.Context, client *http.Client, root, host string, source sourceProbe, contract []byte) ([]string, error) {
	current := passages(contract, source.Normalization)
	if source.BaselineURL != source.URL {
		reviewed := source
		reviewed.URL = source.BaselineURL
		body, err := fetchSource(ctx, client, reviewed)
		if err != nil {
			return nil, fmt.Errorf("reviewed revision: %w", err)
		}
		before, _ := contractSections(body, source.Sections)
		old := passages(before, source.Normalization)
		return boundedChanges(append(missingFrom("- ", old, current), missingFrom("+ ", current, old)...)), nil
	}
	known, err := readDocumentationBaseline(root, host, source)
	if err != nil {
		return nil, err
	}
	reviewed := make(map[string]bool, len(known))
	for _, sum := range known {
		reviewed[sum] = true
	}
	var changes []string
	present := map[string]bool{}
	for _, passage := range current {
		sum := passageDigest(passage)
		if !reviewed[sum] && !present[sum] {
			changes = append(changes, "+ "+passage)
		}
		present[sum] = true
	}
	removed := 0
	for _, sum := range known {
		if !present[sum] {
			removed++
		}
	}
	changes = boundedChanges(changes)
	if removed > 0 {
		changes = append(changes, fmt.Sprintf("- %d reviewed passages are gone or reworded", removed))
	}
	return changes, nil
}

func missingFrom(prefix string, passages, other []string) []string {
	present := make(map[string]bool, len(other))
	for _, passage := range other {
		present[passage] = true
	}
	var missing []string
	for _, passage := range passages {
		if !present[passage] {
			missing = append(missing, prefix+passage)
		}
	}
	return missing
}

func boundedChanges(changes []string) []string {
	total := len(changes)
	if total > maxChangeLines {
		changes = append(changes[:maxChangeLines:maxChangeLines], fmt.Sprintf("  %d more lines", total-maxChangeLines))
	}
	for index, change := range changes {
		if len(change) > maxChangeLength {
			changes[index] = strings.ToValidUTF8(change[:maxChangeLength], "") + " ..."
		}
	}
	return changes
}

// acceptContract pins the current text of one reviewed source. A GitHub source
// is pinned at the named immutable revision.
func acceptContract(ctx context.Context, root string, catalog sourceCatalog, name, revision string, stdout, stderr io.Writer) int {
	host, source, found := findSource(catalog, name)
	if !found {
		fmt.Fprintf(stderr, "unknown source %q\n", name)
		return 1
	}
	if err := pinContract(ctx, root, host, source, revision); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	fmt.Fprintf(stdout, "Accepted %s.\n", name)
	return 0
}

func pinContract(ctx context.Context, root, host string, source sourceProbe, revision string) error {
	reviewed := source
	if source.BaselineURL != source.URL {
		if !revisionPattern.MatchString(revision) {
			return fmt.Errorf("%s/%s needs --revision with the full commit that was reviewed", host, source.ID)
		}
		parts := strings.SplitN(source.BaselineURL, "/", 7)
		if len(parts) != 7 {
			return fmt.Errorf("%s/%s has an unexpected revision URL", host, source.ID)
		}
		parts[5] = revision
		reviewed.BaselineURL = strings.Join(parts, "/")
		reviewed.URL = reviewed.BaselineURL
	} else if revision != "" {
		return fmt.Errorf("%s/%s is a documentation page and takes no --revision", host, source.ID)
	}
	body, err := fetchSource(ctx, sourceClient(), reviewed)
	if err != nil {
		return err
	}
	contract, missing := contractSections(body, source.Sections)
	if missing = append(missing, missingMarkers(contract, source)...); len(missing) > 0 {
		return fmt.Errorf("missing contract markers: %q", missing)
	}
	catalogPath := filepath.Join(root, "scripts/audits/host-contracts/sources.json")
	text, err := boundedio.ReadRegularFile(catalogPath, maxSourceBytes)
	if err != nil {
		return err
	}
	sum := contractDigest(contract, source.Normalization)
	for _, change := range [][2]string{{source.SHA256, sum}, {source.BaselineURL, reviewed.BaselineURL}} {
		if change[0] == change[1] {
			continue
		}
		if bytes.Count(text, []byte(change[0])) != 1 {
			return fmt.Errorf("sources.json must contain %s exactly once", change[0])
		}
		text = bytes.Replace(text, []byte(change[0]), []byte(change[1]), 1)
	}
	if source.BaselineURL == source.URL {
		if err := os.WriteFile(baselinePath(root, host, source), documentationBaseline(contract, source), 0o644); err != nil {
			return err
		}
	}
	return os.WriteFile(catalogPath, text, 0o644)
}

func findSource(catalog sourceCatalog, name string) (string, sourceProbe, bool) {
	for _, host := range catalog.Hosts {
		for _, source := range host.Sources {
			if host.Host+"/"+source.ID == name {
				return host.Host, source, true
			}
		}
	}
	return "", sourceProbe{}, false
}
