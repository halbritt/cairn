package harnesshook

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"unicode/utf8"
)

// installedJSON appends the installation route's encoding of v: compact
// JSON with each character as it is, escaping only what JSON requires.
//
// A launcher's reply, decoded with UseNumber from valid UTF-8, never comes
// out longer than the launcher wrote it, so a reply the checked coordination
// launcher kept within Codex's 12,000 bytes stays within them:
//
//   - Characters other than '"', '\\' and controls below U+0020 are written
//     as they are, including '<', '>', '&', U+2028 and U+2029, which
//     encoding/json escapes to six bytes. Any escape in the input is at least
//     as long as the character it stands for.
//   - '"' and '\\' take two bytes, the shortest form JSON allows. Controls
//     take \b, \f, \n, \r or \t, as the launchers write them, or six bytes,
//     the only other form JSON allows.
//   - Numbers are written as the launcher wrote them, never reformatted
//     (encoding/json writes 1e20 as 100000000000000000000).
//   - Whitespace goes, and a repeated key keeps one value.
//
// Text this route composes itself (joined recall, a withheld-recall notice)
// is measured on these same bytes. Decoding invalid UTF-8 would replace each
// bad byte with three, so runHook refuses such a reply on this route.
func installedJSON(buf []byte, v any) ([]byte, error) {
	switch v := v.(type) {
	case nil:
		return append(buf, "null"...), nil
	case bool:
		if v {
			return append(buf, "true"...), nil
		}
		return append(buf, "false"...), nil
	case string:
		return appendJSONString(buf, v), nil
	case json.Number:
		if !json.Valid([]byte(v)) {
			return nil, fmt.Errorf("invalid number %q", string(v))
		}
		return append(buf, v...), nil
	case map[string]any:
		keys := make([]string, 0, len(v))
		for key := range v {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		buf = append(buf, '{')
		for i, key := range keys {
			if i > 0 {
				buf = append(buf, ',')
			}
			buf = appendJSONString(buf, key)
			buf = append(buf, ':')
			var err error
			if buf, err = installedJSON(buf, v[key]); err != nil {
				return nil, err
			}
		}
		return append(buf, '}'), nil
	case []any:
		buf = append(buf, '[')
		for i, item := range v {
			if i > 0 {
				buf = append(buf, ',')
			}
			var err error
			if buf, err = installedJSON(buf, item); err != nil {
				return nil, err
			}
		}
		return append(buf, ']'), nil
	default:
		// Anything else (numbers this route builds, typed maps or slices)
		// is first reduced to the generic form above.
		raw, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		var generic any
		if err := decoder.Decode(&generic); err != nil {
			return nil, err
		}
		return installedJSON(buf, generic)
	}
}

// appendJSONString appends s as a JSON string in installedJSON's form. An
// invalid UTF-8 byte becomes U+FFFD, as encoding/json writes it.
func appendJSONString(buf []byte, s string) []byte {
	const hex = "0123456789abcdef"
	buf = append(buf, '"')
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && size == 1:
			buf = utf8.AppendRune(buf, utf8.RuneError)
		case r == '"' || r == '\\':
			buf = append(buf, '\\', byte(r))
		case r == '\b':
			buf = append(buf, '\\', 'b')
		case r == '\f':
			buf = append(buf, '\\', 'f')
		case r == '\n':
			buf = append(buf, '\\', 'n')
		case r == '\r':
			buf = append(buf, '\\', 'r')
		case r == '\t':
			buf = append(buf, '\\', 't')
		case r < 0x20:
			buf = append(buf, '\\', 'u', '0', '0', hex[r>>4], hex[r&0xf])
		default:
			buf = append(buf, s[i:i+size]...)
		}
		i += size
	}
	return append(buf, '"')
}
