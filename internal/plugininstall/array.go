//go:build linux

package plugininstall

import (
	"encoding/json"
	"errors"
	"slices"

	"github.com/halbritt/cairn/internal/configedit"
)

// Edit only the appended plugin paths. In particular, an undo after other
// plugins were added, reordered or removed preserves their current order.
func (e *entry) applyArray(raw []byte, forward, replay bool) ([]byte, error) {
	var added []json.RawMessage
	if err := json.Unmarshal(e.After, &added); err != nil {
		return nil, err
	}
	start, end, err := jsonLookup(raw, e.Key)
	if len(raw) == 0 {
		start, err = -1, nil
	}
	if err != nil {
		return nil, err
	}
	if start < 0 {
		if !forward {
			return raw, nil
		}
		if !replay {
			e.CreatedArray = true
		}
		return e.applyAddition(raw, true, replay)
	}
	items, err := configedit.JSONArrayValues(raw, start, end)
	if err != nil {
		return nil, errors.New("use a JSON list for plugins before switching")
	}
	isOurs := func(item [2]int) bool {
		return slices.ContainsFunc(added, func(value json.RawMessage) bool {
			return jsonEqual(raw[item[0]:item[1]], value)
		})
	}
	if forward {
		var missing []json.RawMessage
		for _, value := range added {
			found := slices.ContainsFunc(items, func(item [2]int) bool {
				return jsonEqual(raw[item[0]:item[1]], value)
			})
			if found && !replay {
				return nil, errors.New("Cairn plugin path already registered; remove the duplicate before switching")
			}
			if !found {
				missing = append(missing, value)
			}
		}
		if len(missing) == 0 {
			return raw, nil
		}
		body := jsonBytes(missing)
		body = body[1 : len(body)-1]
		at := end - 1
		if len(items) != 0 {
			at = items[len(items)-1][1]
			body = append([]byte{','}, body...)
		}
		next := splice(raw, at, at, body)
		if !replay {
			e.Offset, e.Splice, e.AfterDigest = at, body, digest(next)
		}
		return next, nil
	}
	if e.AfterDigest == digest(raw) {
		if e.AbsentFile {
			return nil, nil
		}
		return splice(raw, e.Offset, e.Offset+len(e.Splice), nil), nil
	}
	for i := len(items) - 1; i >= 0; i-- {
		if !isOurs(items[i]) {
			continue
		}
		raw = removeJSONValue(raw, items, i)
		items = slices.Delete(items, i, i+1)
	}
	if e.CreatedArray && len(items) == 0 {
		remove := entry{Key: e.Key, Before: []byte("[]")}
		return remove.apply(raw, true, true)
	}
	return raw, nil
}

func removeJSONValue(raw []byte, items [][2]int, i int) []byte {
	left, right := items[i][0], items[i][1]
	if i > 0 {
		left = items[i-1][1]
	} else if len(items) > 1 {
		right = items[1][0]
	}
	for j := i + 1; j < len(items); j++ {
		items[j][0] -= right - left
		items[j][1] -= right - left
	}
	return splice(raw, left, right, nil)
}
