package hooks

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"slices"
	"strings"
)

// marshalHostJSON renders a host configuration document indented and without
// HTML escaping, so shell operators in hook commands (`2>/dev/null`, `&&`)
// stay readable. Earlier releases wrote the same JSON with Go's default
// `\u003e`-style escapes; matchesGeneratedContent accepts that form.
func marshalHostJSON(value any) ([]byte, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buffer.Bytes(), []byte("\n")), nil
}

// decodeHostJSON reads a host configuration. Numbers keep their spelling, so a
// value that Reconc does not own cannot lose digits.
func decodeHostJSON(data []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return errors.New("text follows the JSON document")
	}
	return nil
}

// renderHostJSON writes a changed configuration back. Every value that is still
// the one in before keeps its bytes, and members keep their order, so only what
// Reconc changed looks different. An empty before gives a new document.
func renderHostJSON(document any, before []byte) ([]byte, error) {
	fresh := func() ([]byte, error) {
		body, err := marshalHostJSON(document)
		return append(body, '\n'), err
	}
	if len(bytes.TrimSpace(before)) == 0 {
		return fresh()
	}
	reader := hostJSONReader{source: before, decoder: json.NewDecoder(bytes.NewReader(before))}
	reader.decoder.UseNumber()
	root, err := reader.value()
	if err != nil || len(bytes.TrimSpace(before[root.end:])) > 0 {
		// The caller replaces a document that is no JSON.
		return fresh()
	}
	writer := hostJSONWriter{indent: hostJSONIndent(before), newline: "\n"}
	if bytes.Contains(before, []byte("\r\n")) {
		writer.newline = "\r\n"
	}
	writer.WriteString(string(before[:root.start]))
	if err := writer.value(document, root, 0); err != nil {
		return nil, err
	}
	writer.Write(before[root.end:])
	if writer.Bytes()[writer.Len()-1] != '\n' {
		writer.WriteString(writer.newline)
	}
	return writer.Bytes(), nil
}

// hostJSONIndent returns the white space before the first indented member.
func hostJSONIndent(document []byte) string {
	for line := range bytes.Lines(document) {
		text := bytes.TrimLeft(line, " \t")
		if indent := line[:len(line)-len(text)]; len(indent) > 0 && len(bytes.TrimSpace(text)) > 0 {
			return string(indent)
		}
	}
	return "  "
}

// hostJSONNode is one value of the document as it was, with its bytes.
type hostJSONNode struct {
	raw        []byte
	start, end int
	decoded    any
	keys       []string
	members    map[string]*hostJSONNode
	items      []*hostJSONNode
}

type hostJSONReader struct {
	source  []byte
	decoder *json.Decoder
}

func (reader *hostJSONReader) value() (*hostJSONNode, error) {
	token, err := reader.decoder.Token()
	if err != nil {
		return nil, err
	}
	node := &hostJSONNode{end: int(reader.decoder.InputOffset())}
	delimiter, nested := token.(json.Delim)
	if !nested {
		// A plain value ends at the offset; it starts after the separator.
		node.decoded = token
		node.start = node.end - reader.lastTokenSize(node.end)
		node.raw = reader.source[node.start:node.end]
		return node, nil
	}
	node.start = node.end - 1
	if delimiter == '{' {
		decoded := map[string]any{}
		node.members = map[string]*hostJSONNode{}
		for reader.decoder.More() {
			key, err := reader.decoder.Token()
			if err != nil {
				return nil, err
			}
			member, err := reader.value()
			if err != nil {
				return nil, err
			}
			name, _ := key.(string)
			if node.members[name] == nil {
				node.keys = append(node.keys, name)
			}
			node.members[name], decoded[name] = member, member.decoded
		}
		node.decoded = decoded
	} else {
		decoded := []any{}
		for reader.decoder.More() {
			item, err := reader.value()
			if err != nil {
				return nil, err
			}
			node.items, decoded = append(node.items, item), append(decoded, item.decoded)
		}
		node.decoded = decoded
	}
	if _, err := reader.decoder.Token(); err != nil {
		return nil, err
	}
	node.end = int(reader.decoder.InputOffset())
	node.raw = reader.source[node.start:node.end]
	return node, nil
}

// lastTokenSize measures the plain value that ends at end.
func (reader *hostJSONReader) lastTokenSize(end int) int {
	start := end - 1
	if reader.source[start] != '"' {
		for start > 0 && !bytes.ContainsRune([]byte(" \t\r\n:,["), rune(reader.source[start-1])) {
			start--
		}
		return end - start
	}
	for start--; ; start-- {
		if reader.source[start] != '"' {
			continue
		}
		slashes := 0
		for start-slashes > 0 && reader.source[start-slashes-1] == '\\' {
			slashes++
		}
		if slashes%2 == 0 {
			return end - start
		}
	}
}

type hostJSONWriter struct {
	bytes.Buffer
	indent, newline string
}

func (writer *hostJSONWriter) line(depth int) {
	writer.WriteString(writer.newline)
	writer.WriteString(strings.Repeat(writer.indent, depth))
}

func (writer *hostJSONWriter) value(value any, was *hostJSONNode, depth int) error {
	if was != nil && reflect.DeepEqual(value, was.decoded) {
		writer.Write(was.raw)
		return nil
	}
	switch value := value.(type) {
	case map[string]any:
		return writer.object(value, was, depth)
	case []any:
		return writer.array(value, was, depth)
	}
	body, err := marshalHostJSON(value)
	writer.Write(body)
	return err
}

func (writer *hostJSONWriter) object(object map[string]any, was *hostJSONNode, depth int) error {
	if len(object) == 0 {
		writer.WriteString("{}")
		return nil
	}
	var keys []string
	if was != nil {
		for _, key := range was.keys {
			if _, present := object[key]; present {
				keys = append(keys, key)
			}
		}
	}
	kept := len(keys)
	for key := range object {
		if was == nil || was.members[key] == nil {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys[kept:])
	writer.WriteByte('{')
	for index, key := range keys {
		if index > 0 {
			writer.WriteByte(',')
		}
		writer.line(depth + 1)
		name, err := marshalHostJSON(key)
		if err != nil {
			return err
		}
		writer.Write(name)
		writer.WriteString(": ")
		var member *hostJSONNode
		if was != nil {
			member = was.members[key]
		}
		if err := writer.value(object[key], member, depth+1); err != nil {
			return err
		}
	}
	writer.line(depth)
	writer.WriteByte('}')
	return nil
}

func (writer *hostJSONWriter) array(array []any, was *hostJSONNode, depth int) error {
	if len(array) == 0 {
		writer.WriteString("[]")
		return nil
	}
	var items []*hostJSONNode
	if was != nil {
		items = slices.Clone(was.items)
	}
	writer.WriteByte('[')
	for index, value := range array {
		if index > 0 {
			writer.WriteByte(',')
		}
		writer.line(depth + 1)
		// Entries move when others are added or removed before them.
		var item *hostJSONNode
		if found := slices.IndexFunc(items, func(item *hostJSONNode) bool { return reflect.DeepEqual(value, item.decoded) }); found >= 0 {
			item = items[found]
			items = slices.Delete(items, found, found+1)
		}
		if err := writer.value(value, item, depth+1); err != nil {
			return err
		}
	}
	writer.line(depth)
	writer.WriteByte(']')
	return nil
}

// matchesGeneratedContent reports whether installed bytes equal the current
// generator output or, for JSON artifacts, the HTML-escaped encoding of the
// same document that earlier releases installed.
func matchesGeneratedContent(installed []byte, generated string, isJSON bool) bool {
	if string(installed) == generated {
		return true
	}
	if !isJSON {
		return false
	}
	var legacy bytes.Buffer
	json.HTMLEscape(&legacy, []byte(generated))
	return bytes.Equal(installed, legacy.Bytes())
}
