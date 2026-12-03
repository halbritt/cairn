package mcpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// hostStateBudget bounds the scan of the coordination state by time, not by
// the number of sessions the host has seen. The state grows with every
// session; a count limit would one day refuse every process-bound facade.
// Reading several thousand state files takes a few tens of milliseconds.
const hostStateBudget = 3 * time.Second

// hostStatePage is the number of directory entries read per step.
const hostStatePage = 256

// hostConversation names the native conversation of this host process from
// the coordination state alone. The session lookup for the inbox tools accepts
// only an online session; an ordinary memory write must still name its
// conversation when that session has left or its presence has lapsed, so that
// the store, not this facade, decides what an ended identity may do.
//
// It returns the conversation of the nearest matching process. An empty
// answer without an error is a completed scan that found no state for this
// host process, or a state root that was never provisioned: a confirmed
// ad-hoc caller. Every way in which the scan cannot complete is an error, and
// so is a host with two conversations at the nearest process: neither
// establishes that nobody is there.
func (t messagingTools) hostConversation(ctx context.Context) (string, error) {
	unreadable := func(what string) (string, error) {
		return "", messagingError("IDENTITY_UNKNOWN", "cannot establish whether this host process has a conversation ("+what+"); this memory write cannot name its writer")
	}
	root := t.config.CoordinationStateRoot
	if root == "" {
		return "", nil
	}
	info, err := os.Lstat(root)
	if errors.Is(err, os.ErrNotExist) {
		// Never provisioned: no managed session can exist on this host.
		return "", nil
	}
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return unreadable("the coordination state root is not a readable directory")
	}
	readAncestors := t.config.HostAncestors
	if readAncestors == nil {
		readAncestors = defaultHostAncestors
	}
	ancestors, err := readAncestors()
	if err != nil {
		return unreadable("the process ancestry is unavailable")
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
	if len(depths) == 0 {
		return unreadable("the process ancestry is unavailable")
	}
	ctx, cancel := context.WithTimeout(ctx, hostStateBudget)
	defer cancel()
	bindings, err := os.ReadDir(root)
	if err != nil {
		return unreadable("the coordination state root cannot be listed")
	}
	best, native, ambiguous := len(ancestors)+1, "", false
	for _, binding := range bindings {
		if !binding.IsDir() || binding.Type()&os.ModeSymlink != 0 {
			continue
		}
		directory, err := os.Open(filepath.Join(root, binding.Name()))
		if err != nil {
			return unreadable("a binding's state cannot be listed")
		}
		for {
			files, err := directory.ReadDir(hostStatePage)
			for _, file := range files {
				if !file.Type().IsRegular() || !strings.HasSuffix(file.Name(), ".json") {
					continue
				}
				if ctx.Err() != nil {
					directory.Close()
					return unreadable("reading the coordination state took too long")
				}
				state, ok, err := readHostState(filepath.Join(root, binding.Name(), file.Name()))
				if err != nil {
					directory.Close()
					return unreadable("a session state cannot be read")
				}
				if !ok {
					continue
				}
				depth, matches := depths[HostProcess{PID: state.Process.PID, Start: state.Process.Start, Boot: state.Process.Boot}]
				switch {
				case !matches || depth > best:
				case depth < best:
					best, native, ambiguous = depth, state.Agent.NativeSessionID, false
				case native != state.Agent.NativeSessionID:
					ambiguous = true
				}
			}
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				directory.Close()
				return unreadable("a binding's state cannot be listed")
			}
		}
		directory.Close()
	}
	if ambiguous {
		return "", messagingError("IDENTITY_AMBIGUOUS", "several conversations share this host process and none has an online session; this memory write cannot name its writer")
	}
	return native, nil
}

// readHostState reads one session state. ok is false for a file that is not a
// session state or names no conversation: it was removed since it was listed,
// it is empty or oversized, or it does not parse. Those cannot name this
// host's conversation. A file that exists and cannot be read is an error.
func readHostState(path string) (coordinationSessionState, bool, error) {
	var state coordinationSessionState
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return state, false, nil
	}
	if err != nil {
		return state, false, err
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxCoordinationStateSize {
		return state, false, nil
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return state, false, nil
	}
	if err != nil {
		return state, false, err
	}
	if json.Unmarshal(raw, &state) != nil || state.Schema != "cairn.native-session/1" || state.Agent.NativeSessionID == "" {
		return state, false, nil
	}
	return state, true, nil
}
