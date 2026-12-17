//go:build linux

package plugininstall

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"

	"github.com/halbritt/cairn/internal/configedit"
)

// entry records only owned bytes. The digest and offset preserve exact layout
// on a clean reversal. Structural lookup handles independent client rewrites.
type entry struct {
	Path          string
	Key           []string
	Before, After []byte
	Offset        int
	Splice        []byte
	AfterDigest   string
	Added         bool
	AbsentFile    bool
	Default       []byte
}

func (e entry) label() string { return fmt.Sprintf("%s %v", e.Path, e.Key) }

func jsonLookup(raw []byte, keys []string) (int, int, error) {
	start, end := 0, len(raw)
	for _, key := range keys {
		for start < end && configedit.IsJSONSpace(raw[start]) {
			start++
		}
		if start < end && raw[start] == '[' {
			i, err := strconv.Atoi(key)
			items, parseErr := configedit.JSONArrayValues(raw, start, end)
			if err != nil || parseErr != nil || i < 0 || i >= len(items) {
				return 0, 0, errors.New("hook position is unavailable")
			}
			start, end = items[i][0], items[i][1]
			continue
		}
		members, _, err := configedit.JSONObjectMembers(raw, start, end)
		if err != nil {
			return 0, 0, err
		}
		i := slices.IndexFunc(members, func(m configedit.JSONMember) bool { return m.Key == key })
		if i < 0 {
			return -1, -1, nil
		}
		start, end = members[i].ValueStart, members[i].ValueEnd
	}
	return start, end, nil
}

func jsonEqual(a, b []byte) bool {
	var av, bv any
	da, db := json.NewDecoder(bytes.NewReader(a)), json.NewDecoder(bytes.NewReader(b))
	da.UseNumber()
	db.UseNumber()
	return da.Decode(&av) == nil && db.Decode(&bv) == nil && reflect.DeepEqual(av, bv)
}

func splice(raw []byte, start, end int, next []byte) []byte {
	out := make([]byte, 0, len(raw)+len(next)-(end-start))
	out = append(out, raw[:start]...)
	out = append(out, next...)
	return append(out, raw[end:]...)
}

func (e *entry) apply(raw []byte, forward, replay bool) ([]byte, error) {
	if e.Added {
		return e.applyAddition(raw, forward, replay)
	}
	if len(e.Key) == 0 {
		return e.applyTOML(raw, forward, replay)
	}
	var object map[string]json.RawMessage
	if err := jsonObject(raw, &object); err != nil {
		return nil, err
	}
	if e.After != nil {
		return e.applyHook(raw, forward, replay)
	}
	parent, end, err := jsonLookup(raw, e.Key[:len(e.Key)-1])
	if err != nil {
		return nil, err
	}
	if parent < 0 {
		if forward {
			return nil, errors.New("the containing configuration entry was removed")
		}
		// A native rewrite may omit an empty mcpServers object.
		container := entry{Key: e.Key[:len(e.Key)-1], Before: []byte(`{}`), Splice: []byte(`"mcpServers":{}`)}
		withParent, err := container.apply(raw, false, true)
		if err != nil {
			return nil, err
		}
		return e.apply(withParent, false, replay)
	}
	members, open, err := configedit.JSONObjectMembers(raw, parent, end)
	if err != nil {
		return nil, err
	}
	key := e.Key[len(e.Key)-1]
	i := slices.IndexFunc(members, func(m configedit.JSONMember) bool { return m.Key == key })
	if forward {
		if i < 0 && replay {
			return raw, nil
		}
		if i < 0 || !jsonEqual(raw[members[i].ValueStart:members[i].ValueEnd], e.Before) {
			return nil, errors.New("selected entry was edited")
		}
		m := members[i]
		left, right := m.KeyStart, m.ValueEnd
		if i > 0 {
			left = members[i-1].ValueEnd
		} else if len(members) > 1 {
			right = members[1].KeyStart
		}
		next := splice(raw, left, right, nil)
		if !replay {
			e.Offset, e.Splice, e.AfterDigest = left, bytes.Clone(raw[left:right]), digest(next)
		}
		return next, nil
	}
	if i >= 0 {
		if replay && jsonEqual(raw[members[i].ValueStart:members[i].ValueEnd], e.Before) {
			return raw, nil
		}
		return nil, errors.New("the removed entry has been recreated or edited")
	}
	if e.AfterDigest == digest(raw) {
		return splice(raw, e.Offset, e.Offset, e.Splice), nil
	}
	quoted, _ := json.Marshal(key)
	add := append(append(quoted, ':'), e.Before...)
	at := open + 1
	if len(members) != 0 {
		at = members[len(members)-1].ValueEnd
		add = append([]byte{','}, add...)
	}
	return splice(raw, at, at, add), nil
}

func (e entry) applyHook(raw []byte, forward, replay bool) ([]byte, error) {
	from, to := e.Before, e.After
	if !forward {
		from, to = to, from
	}
	start, end, err := jsonLookup(raw, e.Key)
	if err == nil && start >= 0 && jsonEqual(raw[start:end], from) {
		return splice(raw, start, end, to), nil
	}
	if replay && err == nil && start >= 0 && jsonEqual(raw[start:end], to) {
		return raw, nil
	}
	if !forward {
		var data struct {
			Hooks map[string][]struct{ Hooks []json.RawMessage }
		}
		if json.Unmarshal(raw, &data) == nil {
			var found []string
			for g, group := range data.Hooks[e.Key[1]] {
				for i, value := range group.Hooks {
					if jsonEqual(value, from) {
						if found != nil {
							return nil, errors.New("ambiguous Cairn hook marker")
						}
						found = []string{"hooks", e.Key[1], strconv.Itoa(g), "hooks", strconv.Itoa(i)}
					}
				}
			}
			if found != nil {
				start, end, err = jsonLookup(raw, found)
				if err == nil && start >= 0 {
					return splice(raw, start, end, to), nil
				}
			}
		}
	}
	return nil, errors.New("selected hook was edited")
}

type fileChange struct {
	Path          string
	Before, After snapshot
}

func planEntries(entries []entry, forward, replay bool) ([]fileChange, error) {
	var changes []fileChange
	indices := map[string]int{}
	for i := range entries {
		if !forward {
			i = len(entries) - 1 - i
		}
		e := &entries[i]
		index, ok := indices[e.Path]
		if !ok {
			f, err := readFile(e.Path)
			if err != nil {
				return nil, err
			}
			index = len(changes)
			indices[e.Path] = index
			changes = append(changes, fileChange{e.Path, f, f})
		}
		f := &changes[index]
		body, err := e.apply(f.After.Bytes, forward, replay)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", e.label(), err)
		}
		f.After.Bytes = body
		if f.After.Mode == 0 && body != nil {
			f.After.Mode = 0600
		}
	}
	return changes, nil
}

func publishEntries(id string, changes []fileChange) error {
	for _, f := range changes {
		if err := writeFile(id, f.Path, f.Before, f.After); err != nil {
			return err
		}
	}
	return nil
}

// Owned additions can be a TOML table or a JSON member. When client formatting
// changes, remove only the registered member, leaving any new siblings.
func (e *entry) applyAddition(raw []byte, forward, replay bool) ([]byte, error) {
	if len(e.Key) == 0 {
		return e.applyAddedTable(raw, forward, replay)
	}
	original := raw
	if raw == nil {
		raw = e.Default
		if raw == nil {
			raw = []byte("{}\n")
		}
	}
	var object map[string]json.RawMessage
	if err := jsonObject(raw, &object); err != nil {
		return nil, err
	}
	start, end, err := jsonLookup(raw, e.Key)
	if err != nil {
		return nil, err
	}
	if forward {
		if start >= 0 {
			if replay && jsonEqual(raw[start:end], e.After) {
				return original, nil
			}
			return nil, errors.New("plugin registration already exists")
		}
		depth := len(e.Key) - 1
		parent, pEnd := 0, len(raw)
		for depth > 0 {
			parent, pEnd, err = jsonLookup(raw, e.Key[:depth])
			if err != nil {
				return nil, err
			}
			if parent >= 0 {
				break
			}
			depth--
		}
		if depth == 0 {
			parent, pEnd = 0, len(raw)
		}
		members, open, err := configedit.JSONObjectMembers(raw, parent, pEnd)
		if err != nil {
			return nil, err
		}
		at := open + 1
		body := bytes.Clone(e.After)
		for i := len(e.Key) - 1; i >= depth; i-- {
			key, _ := json.Marshal(e.Key[i])
			body = append(append(key, ':'), body...)
			if i > depth {
				body = append(append([]byte{'{'}, body...), '}')
			}
		}
		if len(members) > 0 {
			at = members[len(members)-1].ValueEnd
			body = append([]byte{','}, body...)
		}
		next := splice(raw, at, at, body)
		if !replay {
			e.AbsentFile, e.Offset, e.Splice, e.AfterDigest = original == nil, at, body, digest(next)
		}
		return next, nil
	}
	if start < 0 && replay {
		return original, nil
	}
	if start < 0 || !jsonEqual(raw[start:end], e.After) {
		return nil, errors.New("installed plugin entry was edited")
	}
	if digest(raw) == e.AfterDigest {
		if e.AbsentFile {
			return nil, nil
		}
		return splice(raw, e.Offset, e.Offset+len(e.Splice), nil), nil
	}
	remove := entry{Key: e.Key, Before: e.After}
	return remove.apply(raw, true, true)
}
