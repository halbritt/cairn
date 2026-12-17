// Package configedit locates exact entries in harness configuration.
package configedit

import (
	"bytes"
	"encoding/json"
	"errors"
	"path/filepath"
	"regexp"
	"strings"
)

type JSONMember struct {
	Key        string
	KeyStart   int
	ValueStart int
	ValueEnd   int
}

// JSONObjectMembers lists the members of the object occupying data[start:end]
// with absolute byte offsets.
func JSONObjectMembers(data []byte, start, end int) ([]JSONMember, int, error) {
	decoder := json.NewDecoder(bytes.NewReader(data[start:end]))
	decoder.UseNumber()
	token, err := decoder.Token()
	if err != nil {
		return nil, 0, err
	}
	if delim, ok := token.(json.Delim); !ok || delim != '{' {
		return nil, 0, errors.New("expected a JSON object")
	}
	open := start + int(decoder.InputOffset()) - 1
	members := []JSONMember{}
	for decoder.More() {
		before := int(decoder.InputOffset())
		token, err := decoder.Token()
		if err != nil {
			return nil, 0, err
		}
		key, ok := token.(string)
		if !ok {
			return nil, 0, errors.New("expected an object key")
		}
		afterKey := int(decoder.InputOffset())
		keyStart := before
		for keyStart < afterKey && data[start+keyStart] != '"' {
			keyStart++
		}
		valueStart := afterKey
		for valueStart < end-start && (data[start+valueStart] == ':' || IsJSONSpace(data[start+valueStart])) {
			valueStart++
		}
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			return nil, 0, err
		}
		members = append(members, JSONMember{Key: key, KeyStart: start + keyStart, ValueStart: start + valueStart, ValueEnd: start + int(decoder.InputOffset())})
	}
	if _, err := decoder.Token(); err != nil {
		return nil, 0, err
	}
	return members, open, nil
}

func IsJSONSpace(b byte) bool { return b == ' ' || b == '\t' || b == '\n' || b == '\r' }

func StringList(value any) ([]string, bool) {
	if items, ok := value.([]string); ok {
		return items, true
	}
	items, ok := value.([]any)
	if !ok {
		return nil, false
	}
	values := make([]string, len(items))
	for i, item := range items {
		text, ok := item.(string)
		if !ok {
			return nil, false
		}
		values[i] = text
	}
	return values, true
}

// IsCairnServer recognizes a server entry that runs Cairn's MCP facade, either
// directly or through the Windows SSH forced-command alias.
func IsCairnServer(command string, args []string) bool {
	base := strings.ToLower(filepath.Base(command))
	if strings.HasPrefix(base, "cairn") {
		for _, arg := range args {
			if arg == "mcp" {
				return true
			}
		}
	}
	if base == "ssh" || base == "ssh.exe" {
		for _, arg := range args {
			if arg == "cairn-mcp" {
				return true
			}
		}
	}
	return false
}

// JSONArrayValues returns the exact byte ranges occupied by array elements.
func JSONArrayValues(data []byte, start, end int) ([][2]int, error) {
	d := json.NewDecoder(bytes.NewReader(data[start:end]))
	token, err := d.Token()
	if err != nil || token != json.Delim('[') {
		return nil, errors.New("expected JSON array")
	}
	var spans [][2]int
	for d.More() {
		left := start + int(d.InputOffset())
		for IsJSONSpace(data[left]) || data[left] == ',' {
			left++
		}
		var raw json.RawMessage
		if err := d.Decode(&raw); err != nil {
			return nil, err
		}
		spans = append(spans, [2]int{left, start + int(d.InputOffset())})
	}
	_, err = d.Token()
	return spans, err
}

// TOMLTable locates a standalone section, leaving trailing comments outside.
func TOMLTable(raw []byte, keys ...string) (int, int, error) {
	spans := tomlTableSpans(raw, false, keys)
	if len(spans) == 0 {
		return 0, 0, errors.New("expected a standalone plugin table")
	}
	if len(spans) > 1 {
		return 0, 0, errors.New("ambiguous plugin table")
	}
	return spans[0][0], spans[0][1], nil
}

// TOMLSubtree lists the standalone sections belonging to a table, even if
// the client has interleaved its subtables with unrelated sections.
func TOMLSubtree(raw []byte, keys ...string) [][2]int {
	return tomlTableSpans(raw, true, keys)
}

func tomlTableSpans(raw []byte, nested bool, keys []string) [][2]int {
	lines := strings.SplitAfter(string(raw), "\n")
	parts := make([]string, len(keys))
	for i, key := range keys {
		bare := regexp.QuoteMeta(key)
		quoted, _ := json.Marshal(key)
		parts[i] = `(?:` + bare + `|` + regexp.QuoteMeta(string(quoted)) + `|'` + bare + `')`
	}
	body := strings.Join(parts, `\s*\.\s*`)
	if nested {
		body += `(?:\s*\..+)?`
	}
	selected := regexp.MustCompile(`^\s*\[\s*` + body + `\s*\]\s*(?:#.*)?$`)
	var spans [][2]int
	offsets := make([]int, len(lines)+1)
	for i, line := range lines {
		offsets[i+1] = offsets[i] + len(line)
	}
	start := -1
	finish := func(end int) {
		if start < 0 {
			return
		}
		for end > start+1 && (strings.TrimSpace(lines[end-1]) == "" || strings.HasPrefix(strings.TrimSpace(lines[end-1]), "#")) {
			end--
		}
		spans = append(spans, [2]int{offsets[start], offsets[end]})
		start = -1
	}
	for i, line := range lines {
		if !strings.HasPrefix(strings.TrimSpace(line), "[") {
			continue
		}
		finish(i)
		if selected.MatchString(strings.TrimSuffix(line, "\n")) {
			start = i
		}
	}
	finish(len(lines))
	return spans
}
