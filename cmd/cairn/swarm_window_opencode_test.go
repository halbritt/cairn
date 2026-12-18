package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Every session in these tests is invented. The marker stands where a real
// message holds conversation text.
const opencodeFixtureMarker = "PRIVATE_OPENCODE_MARKER"

// The message table and its indexes as OpenCode 2.6.1 creates them.
const opencodeFixtureSchema = "CREATE TABLE IF NOT EXISTS \"session_message\" (\n" +
	"  `id` text PRIMARY KEY,\n  `session_id` text NOT NULL,\n  `type` text NOT NULL,\n  `seq` integer NOT NULL,\n" +
	"  `time_created` integer NOT NULL,\n  `time_updated` integer NOT NULL,\n  `data` text NOT NULL,\n" +
	"  CONSTRAINT `fk_session_message_session_id_session_v2_id_fk` FOREIGN KEY (`session_id`) REFERENCES `session_v2`(`id`) ON DELETE CASCADE\n);\n" +
	"CREATE UNIQUE INDEX `session_message_session_seq_idx` ON `session_message` (`session_id`,`seq`);\n" +
	"CREATE INDEX `session_message_session_type_seq_idx` ON `session_message` (`session_id`,`type`,`seq`);\n" +
	"CREATE INDEX `session_message_session_time_created_id_idx` ON `session_message` (`session_id`,`time_created`,`id`);\n" +
	"CREATE INDEX `session_message_time_created_idx` ON `session_message` (`time_created`);\n"

var opencodeFixtureAt = time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC).UnixMilli()

func opencodeAssistant(input, read, write any, completed any) string {
	data := map[string]any{"agent": "build", "model": map[string]any{"id": "invented-model-1", "providerID": "invented"},
		"content": []any{map[string]any{"type": "text", "text": opencodeFixtureMarker}},
		"time":    map[string]any{"created": opencodeFixtureAt - 5000}}
	if input != nil {
		data["tokens"] = map[string]any{"input": input, "output": 40, "reasoning": 0, "cache": map[string]any{"read": read, "write": write}}
	}
	if completed != nil {
		data["time"].(map[string]any)["completed"] = completed
	}
	text, _ := json.Marshal(data)
	return string(text)
}

func opencodeCompaction(status string) string {
	text, _ := json.Marshal(map[string]any{"status": status, "reason": "auto", "summary": opencodeFixtureMarker,
		"time": map[string]any{"created": opencodeFixtureAt}})
	return string(text)
}

type opencodeRow struct {
	session, kind string
	seq           int
	data          string
}

// The sessions of the large store, one scenario each.
var opencodeFixtureRows = []opencodeRow{
	// The newest finished reading counts; a streaming message after it does not.
	{"ses_reading", "user", 0, `{"text":"` + opencodeFixtureMarker + `"}`},
	{"ses_reading", "assistant", 1, opencodeAssistant(1000, 2000, 300, opencodeFixtureAt-60000)},
	{"ses_reading", "compaction", 2, opencodeCompaction("completed")},
	{"ses_reading", "assistant", 3, opencodeAssistant(1200, 150_000, 500, opencodeFixtureAt)},
	{"ses_reading", "assistant", 4, opencodeAssistant(nil, nil, nil, nil)},
	{"ses_reading", "assistant", 5, opencodeAssistant(9, 9, 9, nil)},
	// A completed compaction after the reading replaced its context.
	{"ses_compacted", "assistant", 1, opencodeAssistant(1000, 2000, 300, opencodeFixtureAt)},
	{"ses_compacted", "compaction", 2, opencodeCompaction("completed")},
	// A running compaction has not replaced it.
	{"ses_running", "assistant", 1, opencodeAssistant(1000, 2000, 300, opencodeFixtureAt)},
	{"ses_running", "compaction", 2, opencodeCompaction("running")},
	// Nor has a failed one, but the completed one under it has.
	{"ses_failed_over_completed", "assistant", 1, opencodeAssistant(1000, 2000, 300, opencodeFixtureAt)},
	{"ses_failed_over_completed", "compaction", 2, opencodeCompaction("completed")},
	{"ses_failed_over_completed", "compaction", 3, opencodeCompaction("failed")},
	{"ses_user_only", "user", 0, `{"text":"` + opencodeFixtureMarker + `"}`},
	{"ses_bad_count", "assistant", 1, opencodeAssistant(1.5, 2000, 300, opencodeFixtureAt)},
	{"ses_zero", "assistant", 1, opencodeAssistant(0, 0, 0, opencodeFixtureAt)},
}

// opencodeLargeStore makes a store in write-ahead mode with sqlite3, and keeps
// its log and the log's index beside it: the client keeps both while it has
// the store open. Rows of a filler session make the log longer than the 4,096
// frames that the Antigravity reader indexes.
func opencodeLargeStore(t *testing.T, dir string) string {
	t.Helper()
	if _, err := exec.LookPath("sqlite3"); err != nil {
		t.Skip("sqlite3 is not installed")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	var script strings.Builder
	script.WriteString(".dbconfig no_ckpt_on_close on\nPRAGMA page_size=4096;\nPRAGMA journal_mode=WAL;\nPRAGMA wal_autocheckpoint=0;\n")
	script.WriteString(opencodeFixtureSchema)
	for batch := range 3 {
		fmt.Fprintf(&script, "WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM c WHERE x<2000) "+
			"INSERT INTO session_message SELECT 'msg_filler_%d_'||x,'ses_filler','assistant',%d*2000+x,0,0,'{\"pad\":\"'||hex(randomblob(1500))||'\"}' FROM c;\n", batch, batch)
	}
	for number, row := range opencodeFixtureRows {
		fmt.Fprintf(&script, "INSERT INTO session_message VALUES('msg_%d','%s','%s',%d,%d,%d,'%s');\n",
			number, row.session, row.kind, row.seq, opencodeFixtureAt, opencodeFixtureAt, strings.ReplaceAll(row.data, "'", "''"))
	}
	path := filepath.Join(dir, "opencode.db")
	command := exec.Command("sqlite3", "-batch", "-bail", path)
	command.Stdin = strings.NewReader(script.String())
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("sqlite3: %v: %s", err, output)
	}
	shm, err := os.ReadFile(path + "-shm")
	if err != nil {
		t.Fatal(err)
	}
	if frames := binary.NativeEndian.Uint32(shm[16:]); frames <= 4096 {
		t.Fatalf("the fixture's log has %d committed frames, not more than 4,096", frames)
	}
	return path
}

// fixtureOpenCodeSessions registers live OpenCode sessions under one binding
// whose opencode_data is dir.
func fixtureOpenCodeSessions(t *testing.T, root, dir string, natives ...string) (bindings, proc string) {
	t.Helper()
	bindings, stateDir, proc := makeSwarmHerdrDirectories(t, root)
	writeSwarmHerdrJSON(t, bindings, "opencode", map[string]any{"harness": "opencode", "opencode_data": dir, "state_dir": stateDir})
	for number, native := range natives {
		fixtureSwarmWindowSession(t, stateDir, proc, "opencode", fmt.Sprintf("agent-opencode-%d", number), native, root)
	}
	return bindings, proc
}

func readOpenCodeStore(t *testing.T, ctx context.Context, bindings, proc string) swarmWindowObservation {
	t.Helper()
	observed := newTranscriptWindowReader(bindings, proc)(ctx)
	if observed.Status != "ok" {
		t.Fatalf("unexpected observation: %+v", observed)
	}
	if data, err := json.Marshal(observed); err != nil || bytes.Contains(data, []byte(opencodeFixtureMarker)) {
		t.Fatal("observation leaked message text or failed to marshal")
	}
	return observed
}

// The reader goes through the index of a log of more than 4,096 frames that
// SQLite wrote, and finds what SQLite finds.
func TestSwarmWindowOpenCodeLargeLog(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "opencode")
	path := opencodeLargeStore(t, dir)
	natives := []string{"ses_reading", "ses_compacted", "ses_running", "ses_failed_over_completed", "ses_user_only", "ses_absent", "ses_bad_count", "ses_zero"}
	bindings, proc := fixtureOpenCodeSessions(t, root, dir, natives...)
	before, err := os.ReadFile(path + "-shm")
	if err != nil {
		t.Fatal(err)
	}
	observed := readOpenCodeStore(t, t.Context(), bindings, proc)
	if after, err := os.ReadFile(path + "-shm"); err != nil || !bytes.Equal(before, after) {
		t.Fatal("the reader changed the log's index")
	}
	got := observed.Windows["agent-opencode-0"]
	want := agySQLiteProgram(t, path, "SELECT json_extract(data,'$.tokens.input')+json_extract(data,'$.tokens.cache.read')+json_extract(data,'$.tokens.cache.write'),"+
		"json_extract(data,'$.time.completed') FROM session_message WHERE session_id='ses_reading' AND type='assistant' AND json_extract(data,'$.time.completed') IS NOT NULL ORDER BY seq DESC LIMIT 1;\n")
	if fmt.Sprintf("%d|%d\n", got.UsedTokens, got.MeasuredAt.UnixMilli()) != want || got.UsedTokens != 151_700 ||
		got.Model != "invented-model-1" || got.Source != "opencode message store" || got.WindowTokens != 0 || got.WindowSource != "" ||
		got.WindowRule != swarmOpenCodeRuleNone ||
		!got.CompactionsUnknown || got.NearLimit {
		t.Fatalf("window = %+v, sqlite3 reads %q", got, want)
	}
	if running := observed.Windows["agent-opencode-2"]; running.UsedTokens != 3300 {
		t.Fatalf("running compaction: %+v, reason %q", running, observed.Unknown["agent-opencode-2"])
	}
	for at, reason := range map[int]swarmAgyRefusal{
		1: swarmOpenCodeCompacted, 3: swarmOpenCodeCompacted, 4: swarmOpenCodeNoReading, 5: swarmOpenCodeNoReading,
		6: swarmOpenCodeBadMessage, 7: swarmOpenCodeNoReading,
	} {
		if got := observed.Unknown[fmt.Sprintf("agent-opencode-%d", at)]; got != string(reason) {
			t.Fatalf("session %s: reason %q, want %q", natives[at], got, reason)
		}
	}
}

// opencodeShmHeader rewrites both copies of the index header with fields
// changed by change, and a checksum over them.
func opencodeShmHeader(t *testing.T, path string, change func([]byte), sum bool) {
	t.Helper()
	shm, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	first := shm[:swarmWalIndexCopy]
	change(first)
	if sum {
		one, two := swarmAgyLogChecksum(first[:40], binary.NativeEndian.Uint16([]byte{0, 1}) == 1)
		binary.NativeEndian.PutUint32(first[40:], one)
		binary.NativeEndian.PutUint32(first[44:], two)
	}
	copy(shm[swarmWalIndexCopy:], first)
	if err := os.WriteFile(path, shm, 0600); err != nil {
		t.Fatal(err)
	}
}

// An index that is absent, damaged, of another log, too long, or not a
// regular file gives no reading, with its reason.
func TestSwarmWindowOpenCodeIndexRefusals(t *testing.T) {
	template := filepath.Join(t.TempDir(), "template")
	templatePath := opencodeLargeStore(t, template)
	for _, scenario := range []struct {
		name   string
		change func(t *testing.T, path string)
		reason string
	}{
		{"no index", func(t *testing.T, path string) { os.Remove(path + "-shm") }, "OpenCode write-ahead log has no index beside it"},
		{"an index that is a link", func(t *testing.T, path string) {
			os.Rename(path+"-shm", path+"-shm.real")
			os.Symlink(path+"-shm.real", path+"-shm")
		}, "OpenCode write-ahead log index could not be opened read-only"},
		{"copies that differ", func(t *testing.T, path string) {
			shm, _ := os.ReadFile(path + "-shm")
			shm[swarmWalIndexCopy+8]++
			os.WriteFile(path+"-shm", shm, 0600)
		}, "OpenCode store changed while it was read"},
		{"a bad checksum", func(t *testing.T, path string) {
			opencodeShmHeader(t, path+"-shm", func(header []byte) { header[40]++ }, false)
		}, string(swarmWalIndexInvalid)},
		{"another version", func(t *testing.T, path string) {
			opencodeShmHeader(t, path+"-shm", func(header []byte) { binary.NativeEndian.PutUint32(header, 3007001) }, true)
		}, string(swarmWalIndexInvalid)},
		{"not built", func(t *testing.T, path string) {
			opencodeShmHeader(t, path+"-shm", func(header []byte) { header[12] = 0 }, true)
		}, string(swarmWalIndexInvalid)},
		{"salts of another log", func(t *testing.T, path string) {
			opencodeShmHeader(t, path+"-shm", func(header []byte) { header[32]++ }, true)
		}, string(swarmWalIndexInvalid)},
		{"another page size", func(t *testing.T, path string) {
			opencodeShmHeader(t, path+"-shm", func(header []byte) { binary.NativeEndian.PutUint16(header[14:], 8192) }, true)
		}, string(swarmWalIndexInvalid)},
		{"more frames than the log holds", func(t *testing.T, path string) {
			// The index also names a page for the frame past the log.
			var last uint32
			opencodeShmHeader(t, path+"-shm", func(header []byte) {
				last = binary.NativeEndian.Uint32(header[16:])
				binary.NativeEndian.PutUint32(header[16:], last+1)
			}, true)
			shm, _ := os.ReadFile(path + "-shm")
			rest := int(last) - swarmWalIndexFirst
			binary.NativeEndian.PutUint32(shm[swarmWalIndexBlock*(rest/swarmWalIndexFrames+1)+4*(rest%swarmWalIndexFrames):], 1)
			os.WriteFile(path+"-shm", shm, 0600)
		}, string(swarmWalIndexInvalid)},
		{"a last frame that commits nothing", func(t *testing.T, path string) {
			opencodeShmHeader(t, path+"-shm", func(header []byte) {
				binary.NativeEndian.PutUint32(header[16:], binary.NativeEndian.Uint32(header[16:])-1)
			}, true)
		}, string(swarmWalIndexInvalid)},
		{"another database size", func(t *testing.T, path string) {
			opencodeShmHeader(t, path+"-shm", func(header []byte) {
				binary.NativeEndian.PutUint32(header[20:], binary.NativeEndian.Uint32(header[20:])+1)
			}, true)
		}, string(swarmWalIndexInvalid)},
		{"more committed frames than the reader indexes", func(t *testing.T, path string) {
			opencodeShmHeader(t, path+"-shm", func(header []byte) { binary.NativeEndian.PutUint32(header[16:], swarmWalIndexMaxFrames+1) }, true)
		}, string(swarmWalIndexLong)},
		{"a last frame with another running checksum", func(t *testing.T, path string) {
			opencodeShmHeader(t, path+"-shm", func(header []byte) { header[24]++ }, true)
		}, string(swarmWalIndexInvalid)},
		{"a short log", func(t *testing.T, path string) { os.Truncate(path+"-wal", 16) }, "OpenCode write-ahead log is shorter than its header"},
		{"a log header SQLite does not take, with nothing committed", func(t *testing.T, path string) {
			opencodeShmHeader(t, path+"-shm", func(header []byte) { binary.NativeEndian.PutUint32(header[16:], 0) }, true)
			log, _ := os.ReadFile(path + "-wal")
			log[0]++
			os.WriteFile(path+"-wal", log, 0600)
		}, string(swarmWalIndexInvalid)},
		{"a frame of another page", func(t *testing.T, path string) {
			// Each frame but the last committed one is given the page number
			// of the frame after it: the frames that the reading uses carry
			// other pages.
			shm, _ := os.ReadFile(path + "-shm")
			last := int(binary.NativeEndian.Uint32(shm[16:]))
			entry := func(frame int) []byte {
				at := swarmWalIndexHeader + 4*frame
				if frame >= swarmWalIndexFirst {
					rest := frame - swarmWalIndexFirst
					at = swarmWalIndexBlock*(rest/swarmWalIndexFrames+1) + 4*(rest%swarmWalIndexFrames)
				}
				return shm[at : at+4]
			}
			for frame := 0; frame+2 < last; frame++ {
				copy(entry(frame), entry(frame+1))
			}
			os.WriteFile(path+"-shm", shm, 0600)
		}, string(swarmWalIndexInvalid)},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, "opencode")
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			for _, suffix := range []string{"", "-wal", "-shm"} {
				data, err := os.ReadFile(templatePath + suffix)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "opencode.db"+suffix), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			scenario.change(t, filepath.Join(dir, "opencode.db"))
			bindings, proc := fixtureOpenCodeSessions(t, root, dir, "ses_reading")
			observed := readOpenCodeStore(t, t.Context(), bindings, proc)
			if reason := observed.Unknown["agent-opencode-0"]; reason != scenario.reason {
				t.Fatalf("window = %+v, reason = %q, want %q", observed.Windows["agent-opencode-0"], reason, scenario.reason)
			}
		})
	}
}

// A canceled observation ends while the index is built.
func TestSwarmWindowOpenCodeCanceled(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "opencode")
	opencodeLargeStore(t, dir)
	bindings, proc := fixtureOpenCodeSessions(t, root, dir, "ses_reading")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if observed := newTranscriptWindowReader(bindings, proc)(ctx); observed.Windows["agent-opencode-0"].UsedTokens != 0 {
		t.Fatalf("canceled observation read a window: %+v", observed)
	}
}

// The store lies below the binding's opencode_data, or below
// $HOME/.local/share/opencode when it names none.
func TestSwarmWindowOpenCodeDataDirectory(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", filepath.Join(root, "user"))
	opencodeLargeStore(t, filepath.Join(root, "user", ".local", "share", "opencode"))
	bindings, stateDir, proc := makeSwarmHerdrDirectories(t, root)
	writeSwarmHerdrJSON(t, bindings, "opencode", map[string]any{"harness": "opencode", "state_dir": stateDir})
	fixtureSwarmWindowSession(t, stateDir, proc, "opencode", "agent-opencode-0", "ses_reading", root)
	if got := readOpenCodeStore(t, t.Context(), bindings, proc).Windows["agent-opencode-0"]; got.UsedTokens != 151_700 {
		t.Fatalf("window = %+v", got)
	}
	writeSwarmHerdrJSON(t, bindings, "opencode", map[string]any{"harness": "opencode", "opencode_data": "relative", "state_dir": stateDir})
	if reason := readOpenCodeStore(t, t.Context(), bindings, proc).Unknown["agent-opencode-0"]; reason != "OpenCode data directory of the binding is not an absolute path" {
		t.Fatalf("reason = %q", reason)
	}
}

// A cached reading belongs to the index it was taken through: a commit that
// changes only the index, a replaced index and a removed one are each read
// again, though the store and its log keep their sizes and times.
func TestSwarmWindowOpenCodeIndexIsPartOfTheCacheKey(t *testing.T) {
	for _, scenario := range []struct {
		name   string
		change func(t *testing.T, path string)
		reason string
	}{
		{"a commit in the index only", func(t *testing.T, path string) {
			opencodeShmHeader(t, path, func(header []byte) {
				binary.NativeEndian.PutUint32(header[16:], binary.NativeEndian.Uint32(header[16:])-1)
			}, true)
		}, string(swarmWalIndexInvalid)},
		{"a replaced index", func(t *testing.T, path string) {
			data, _ := os.ReadFile(path)
			os.WriteFile(path+".new", data, 0600)
			opencodeShmHeader(t, path+".new", func(header []byte) { header[24]++ }, true)
			os.Rename(path+".new", path)
		}, string(swarmWalIndexInvalid)},
		{"a removed index", func(t *testing.T, path string) { os.Remove(path) }, "OpenCode write-ahead log has no index beside it"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, "opencode")
			path := opencodeLargeStore(t, dir)
			bindings, proc := fixtureOpenCodeSessions(t, root, dir, "ses_reading")
			read := newTranscriptWindowReader(bindings, proc)
			if got := read(t.Context()).Windows["agent-opencode-0"]; got.UsedTokens != 151_700 {
				t.Fatalf("first reading: %+v", got)
			}
			scenario.change(t, path+"-shm")
			observed := read(t.Context())
			if reason := observed.Unknown["agent-opencode-0"]; reason != scenario.reason {
				t.Fatalf("window = %+v, reason = %q, want %q", observed.Windows["agent-opencode-0"], reason, scenario.reason)
			}
		})
	}
}

// A log that appears beside the store while a reading without one is taken
// ends that reading; the next one finds it.
func TestSwarmWindowOpenCodeLogAppearsWhileRead(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "opencode")
	path := opencodeLargeStore(t, dir)
	// sqlite3 moves the log into the store and removes it when it closes.
	if output, err := exec.Command("sqlite3", path, "SELECT count(*) FROM session_message;").CombinedOutput(); err != nil {
		t.Fatalf("sqlite3: %v: %s", err, output)
	}
	if _, err := os.Stat(path + "-wal"); !os.IsNotExist(err) {
		t.Fatalf("the store still has a log: %v", err)
	}
	bindings, proc := fixtureOpenCodeSessions(t, root, dir, "ses_reading")
	appeared := false
	read := transcriptWindowReader(bindings, proc, swarmTranscriptAccess{open: openSwarmTranscript, stat: (*os.File).Stat,
		reader: func(file *os.File) io.ReaderAt {
			return agyChangingReader{file, func() {
				if !appeared {
					appeared = true
					if err := os.WriteFile(path+"-wal", make([]byte, 16), 0600); err != nil {
						t.Fatal(err)
					}
				}
			}}
		}})
	observed := read(t.Context())
	if reason := observed.Unknown["agent-opencode-0"]; !appeared || reason != "OpenCode write-ahead log is shorter than its header" {
		t.Fatalf("window = %+v, reason = %q", observed.Windows["agent-opencode-0"], reason)
	}
}
