package mcpapi

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

const maxHostStateFiles = 4096

// hostConversation names the native conversation of this host process from
// the coordination state alone. The session lookup for the inbox tools accepts
// only an online session; an ordinary memory write must still name its
// conversation when that session has left or its presence has lapsed, so that
// the store, not this facade, decides what an ended identity may do. It
// returns "" when the state names no conversation, or more than one at the
// nearest matching process.
func (t messagingTools) hostConversation() string {
	root := t.config.CoordinationStateRoot
	if root == "" {
		return ""
	}
	if info, err := os.Lstat(root); err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return ""
	}
	readAncestors := t.config.HostAncestors
	if readAncestors == nil {
		readAncestors = defaultHostAncestors
	}
	ancestors, err := readAncestors()
	if err != nil {
		return ""
	}
	depths := make(map[HostProcess]int, len(ancestors))
	for depth, proc := range ancestors {
		if proc.PID <= 1 || proc.Boot == "" {
			continue
		}
		if _, exists := depths[proc]; !exists {
			depths[proc] = depth
		}
	}
	bindings, err := os.ReadDir(root)
	if err != nil || len(depths) == 0 {
		return ""
	}
	best, native, read, ambiguous := len(ancestors)+1, "", 0, false
	for _, binding := range bindings {
		if !binding.IsDir() || binding.Type()&os.ModeSymlink != 0 {
			continue
		}
		files, err := os.ReadDir(filepath.Join(root, binding.Name()))
		if err != nil {
			continue
		}
		for _, file := range files {
			if !file.Type().IsRegular() || !strings.HasSuffix(file.Name(), ".json") {
				continue
			}
			if read++; read > maxHostStateFiles {
				return ""
			}
			path := filepath.Join(root, binding.Name(), file.Name())
			info, err := os.Lstat(path)
			if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxCoordinationStateSize {
				continue
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				continue
			}
			var state coordinationSessionState
			if json.Unmarshal(raw, &state) != nil || state.Schema != "cairn.native-session/1" || state.Agent.NativeSessionID == "" {
				continue
			}
			depth, ok := depths[HostProcess{PID: state.Process.PID, Start: state.Process.Start, Boot: state.Process.Boot}]
			switch {
			case !ok || depth > best:
			case depth < best:
				best, native, ambiguous = depth, state.Agent.NativeSessionID, false
			case native != state.Agent.NativeSessionID:
				ambiguous = true
			}
		}
	}
	// Two conversations at the nearest process: name neither.
	if ambiguous {
		return ""
	}
	return native
}
