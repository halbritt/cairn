package coordination

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/halbritt/cairn/internal/lifecycle/value"
)

// Agy exposes checkpoint steps in its native transcript rather than a
// compaction callback. Read only the authenticated conversation's hook-selected
// log inside the configured Agy home. Persist offsets and step identity alone.
func (c *CLI) agyDocumentarianCheckpoint(config, state, event *value.Value) bool {
	agent := state.Get("agent")
	native := nativeText(agent.Get("native_session_id"))
	if nativeText(agent.Get("documentarian_campaign")) == "" || !isCanonicalUUID(native) || !value.SameText(event.Get("conversationId"), native) {
		return false
	}
	home, err := c.agyHome(config)
	if err != nil {
		return false
	}
	path := nativeText(event.Get("transcriptPath"))
	base := filepath.Base(path)
	if base != "transcript_full.jsonl" && base != "transcript.jsonl" {
		return false
	}
	rel := filepath.Join("brain", native, ".system_generated", "logs", base)
	if path != filepath.Join(home, rel) {
		return false
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		return false
	}
	defer root.Close()
	f, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return false
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return false
	}
	fileID := fmt.Sprintf("%d/%d", sys.Dev, sys.Ino)
	cursor := state.Get("documentarian_agy_log")
	pos := numberInt(cursor.Get("offset"))
	skip := value.Truth(cursor.Get("inside_record"))
	if cursor == nil {
		state.Set("documentarian_agy_log", nativeMap("file", fileID, "offset", st.Size()))
		return false // the initial wake already receives current records
	}
	if !value.SameText(cursor.Get("file"), fileID) || pos < 0 || pos > st.Size() {
		pos, skip = 0, false
	}
	if pos == st.Size() {
		return false
	}
	// Limit I/O at every model invocation. Large tool records can span multiple
	// passes. Their content is skipped; typed metadata precedes native content.
	const page = 256 * 1024
	data, err := io.ReadAll(io.NewSectionReader(f, pos, min(int64(page), st.Size()-pos)))
	if err != nil {
		return false
	}
	changed := false
	for len(data) > 0 {
		i := bytes.IndexByte(data, '\n')
		size := i + 1
		if i < 0 {
			size = len(data)
		}
		if !skip {
			// Wait for a complete header when an append or page ends mid-record.
			if i < 0 && size < 4096 {
				break
			}
			if marker := agyCheckpointHeader(data[:min(size, 4096)]); marker != "" && !value.SameText(state.Get("documentarian_agy_checkpoint"), marker) {
				state.Set("documentarian_agy_checkpoint", value.Text(marker))
				changed = true
			}
		}
		skip = i < 0
		pos += int64(size)
		data = data[size:]
	}
	state.Set("documentarian_agy_log", nativeMap("file", fileID, "offset", pos, "inside_record", skip))
	return changed
}

func agyCheckpointHeader(prefix []byte) string {
	dec := json.NewDecoder(bytes.NewReader(prefix))
	if start, err := dec.Token(); err != nil || start != json.Delim('{') {
		return ""
	}
	var kind, status, created string
	step := -1
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return ""
		}
		switch key {
		case "type":
			err = dec.Decode(&kind)
		case "status":
			err = dec.Decode(&status)
		case "step_index":
			err = dec.Decode(&step)
		case "created_at":
			err = dec.Decode(&created)
		case "content":
			return ""
		default:
			var ignored json.RawMessage
			err = dec.Decode(&ignored)
		}
		if err != nil {
			return ""
		}
		if kind == "CHECKPOINT" && status == "DONE" && step >= 0 && created != "" {
			if _, err := time.Parse(time.RFC3339Nano, created); err != nil {
				return ""
			}
			return fmt.Sprintf("%d/%s", step, created)
		}
		if kind != "" && kind != "CHECKPOINT" {
			return ""
		}
	}
	return ""
}
