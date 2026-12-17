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
	"strings"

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
	Array         bool
	CreatedArray  bool
	YAML          bool
	YAMLBlank     int
	AbsentFile    bool
	Default       []byte
	HookGroup     json.RawMessage `json:",omitempty"`
	HookPeers     []string        `json:",omitempty"`
}

func (e entry) label() string {
	if len(e.Key) == 0 {
		if e.Added {
			table, _, _ := addedTable(e)
			return fmt.Sprintf("%s %v", e.Path, table)
		}
		return e.Path + " [mcp_servers.cairn]"
	}
	return fmt.Sprintf("%s %v", e.Path, e.Key)
}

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
	if e.Array {
		return e.applyArray(raw, forward, replay)
	}
	if e.YAML {
		return e.applyYAML(raw, forward, replay)
	}
	if e.Added {
		return e.applyAddition(raw, forward, replay)
	}
	if len(e.Key) == 0 {
		return e.applyTOML(raw, forward, replay)
	}
	if raw == nil && !forward {
		raw = []byte("{}\n")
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
		container := entry{Key: e.Key[:len(e.Key)-1], Before: []byte(`{}`), Splice: append(quoted(e.Key[len(e.Key)-2]), []byte(":{}")...)}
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
		if jsonEqual(raw[members[i].ValueStart:members[i].ValueEnd], e.Before) {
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
	start, end, err := jsonLookup(raw, e.Key)
	found := err == nil && start >= 0
	if !forward {
		if found && jsonEqual(raw[start:end], e.After) {
			raw = splice(raw, start, end, e.Before)
		} else {
			raw, err = e.restoreHook(raw)
			if err != nil {
				return nil, err
			}
		}
		return e.removeMarkerCopies(raw)
	}
	if found && jsonEqual(raw[start:end], e.Before) {
		return splice(raw, start, end, e.After), nil
	}
	if replay && found && jsonEqual(raw[start:end], e.After) {
		return raw, nil
	}
	return nil, errors.New("selected hook was edited")
}

func (e entry) removeMarkerCopies(raw []byte) ([]byte, error) {
	var root struct {
		Hooks map[string][]hookGroup `json:"hooks"`
	}
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil, err
	}
	for event, groups := range root.Hooks {
		for g := range groups {
			key := []string{"hooks", event, strconv.Itoa(g), "hooks"}
			start, end, err := jsonLookup(raw, key)
			if err != nil {
				return nil, err
			}
			if start < 0 {
				continue
			}
			items, err := configedit.JSONArrayValues(raw, start, end)
			if err != nil {
				return nil, err
			}
			for i := len(items) - 1; i >= 0; i-- {
				if jsonEqual(raw[items[i][0]:items[i][1]], e.After) {
					raw = removeJSONValue(raw, items, i)
					items = slices.Delete(items, i, i+1)
				}
			}
		}
	}
	return raw, nil
}

// Restore a removed marker without shifting or overwriting another hook's slot.
func (e entry) restoreHook(raw []byte) ([]byte, error) {
	event := e.Key[1]
	groupIndex, _ := strconv.Atoi(e.Key[2])
	rowIndex, _ := strconv.Atoi(e.Key[4])
	var root struct {
		Hooks map[string][]hookGroup `json:"hooks"`
	}
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil, err
	}
	groups := root.Hooks[event]
	selected := -1
	alreadyRestored := false
	for g, group := range groups {
		var rows []json.RawMessage
		if err := json.Unmarshal(group["hooks"], &rows); err != nil {
			return nil, err
		}
		delete(group, "hooks")
		selector, _ := json.Marshal(group)
		matchesGroup := jsonEqual(selector, e.HookGroup) && slices.ContainsFunc(rows, func(row json.RawMessage) bool {
			return slices.Contains(e.HookPeers, hookIdentity(row))
		})
		if matchesGroup && (selected < 0 || g == groupIndex) {
			selected = g
		}
		for i, row := range rows {
			if jsonEqual(row, e.After) {
				left, right, err := jsonLookup(raw, []string{"hooks", event, strconv.Itoa(g), "hooks", strconv.Itoa(i)})
				if err != nil {
					return nil, err
				}
				return splice(raw, left, right, e.Before), nil
			}
			alreadyRestored = alreadyRestored || matchesGroup && jsonEqual(row, e.Before)
		}
	}
	if alreadyRestored {
		return raw, nil
	}
	if selected >= 0 {
		return insertJSONValue(raw, []string{"hooks", event, strconv.Itoa(selected), "hooks"}, rowIndex, e.Before)
	}
	var group hookGroup
	if err := json.Unmarshal(e.HookGroup, &group); err != nil {
		return nil, err
	}
	group["hooks"] = append(append([]byte{'['}, e.Before...), ']')
	newGroup, _ := json.Marshal(group)
	if groups != nil {
		return insertJSONValue(raw, []string{"hooks", event}, groupIndex, newGroup)
	}
	// Inserting the missing event (or its containing hooks object) keeps
	// all unrelated JSON members byte-for-byte.
	add := entry{Key: []string{"hooks", event}, After: append(append([]byte{'['}, newGroup...), ']')}
	return add.applyAddition(raw, true, true)
}

func insertJSONValue(raw []byte, key []string, index int, value []byte) ([]byte, error) {
	start, end, err := jsonLookup(raw, key)
	if err != nil {
		return nil, err
	}
	if start < 0 {
		return nil, errors.New("hook array is missing")
	}
	items, err := configedit.JSONArrayValues(raw, start, end)
	if err != nil {
		return nil, err
	}
	if index < len(items) {
		at := items[index][0]
		return splice(raw, at, at, append(bytes.Clone(value), ',')), nil
	}
	at := end - 1
	if len(items) != 0 {
		at = items[len(items)-1][1]
		value = append([]byte{','}, value...)
	}
	return splice(raw, at, at, value), nil
}

type fileChange struct {
	Path          string
	Before, After snapshot
}

func planEntries(entries []entry, forward, replay bool) ([]fileChange, error) {
	var changes []fileChange
	indices := map[string]int{}
	order := make([]int, 0, len(entries))
	if !forward {
		// Reinsert deleted rows in their original order before reversing
		// the native registrations in the same settings files.
		for i, e := range entries {
			if !e.Added && e.After != nil {
				order = append(order, i)
			}
		}
		for i := len(entries) - 1; i >= 0; i-- {
			if entries[i].Added || entries[i].After == nil {
				order = append(order, i)
			}
		}
	} else {
		for i := range entries {
			order = append(order, i)
		}
	}
	for _, i := range order {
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
	if !forward && len(e.Key) == 2 {
		left, _, err := jsonLookup(raw, e.Key[:1])
		if err != nil {
			return nil, err
		}
		if left >= 0 && raw[left] != '{' {
			// A client rewrite replaced the parent. There is no owned
			// member left in it to remove.
			return original, nil
		}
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
	if start >= 0 {
		if digest(raw) == e.AfterDigest {
			if e.AbsentFile {
				return nil, nil
			}
			return splice(raw, e.Offset, e.Offset+len(e.Splice), nil), nil
		}
		remove := entry{Key: e.Key, Before: raw[start:end]}
		raw, err = remove.apply(raw, true, true)
		if err != nil {
			return nil, err
		}
	}
	// Prune only an empty object that this addition created.
	if len(e.Key) == 2 && len(e.Splice) != 0 {
		inserted := []byte("{" + strings.TrimPrefix(string(e.Splice), ",") + "}")
		if parent, _, _ := jsonLookup(inserted, e.Key[:1]); parent >= 0 {
			left, right, err := jsonLookup(raw, e.Key[:1])
			if err != nil {
				return nil, err
			}
			if left >= 0 && jsonEqual(raw[left:right], []byte(`{}`)) {
				remove := entry{Key: e.Key[:1], Before: raw[left:right]}
				return remove.apply(raw, true, true)
			}
		}
	}
	if original == nil {
		return nil, nil
	}
	return raw, nil
}
