package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"
)

// A text that no observation, reason or error may hold: it stands for a
// prompt of a session that is not asked for, and for damaged file content.
const swarmPromptPrivate = "PRIVATE_PROMPT_MARKER"

const (
	swarmPromptClaudeNative = "f927312d-7aea-48c0-b691-2626839e5714"
	swarmPromptOtherNative  = "0b0e8a3e-4d0c-4a57-9d49-6a0b0f9f3c11"
	swarmPromptBase         = int64(1795990000000) // milliseconds
)

func fixtureSwarmPromptClaude(t *testing.T) (bindings, stateDir, proc, home string) {
	t.Helper()
	root := t.TempDir()
	bindings, stateDir, proc = makeSwarmHerdrDirectories(t, root)
	home = filepath.Join(root, "claude")
	writeSwarmHerdrJSON(t, bindings, "claude", map[string]any{"harness": "claude", "config_home": home, "state_dir": stateDir})
	fixtureSwarmWindowSession(t, stateDir, proc, "claude", "agent-claude", swarmPromptClaudeNative, root)
	return bindings, stateDir, proc, home
}

func claudePromptRecord(t *testing.T, session, display string, millis int64) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"display": display, "pastedContents": map[string]any{}, "project": "/fixture", "sessionId": session, "timestamp": millis})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func swarmPromptMillis(millis int64) time.Time { return time.UnixMilli(millis).UTC() }

// Antigravity rewrites its history in place, so a reading of it counts only
// when the file has been at rest. A fixture file is written a minute ago.
func writeSwarmPromptHistoryAtRest(t *testing.T, path, contents string) {
	t.Helper()
	writeSwarmWindowFixture(t, path, contents)
	rested := time.Now().Add(-time.Minute)
	if err := os.Chtimes(path, rested, rested); err != nil {
		t.Fatal(err)
	}
}

func countingSwarmPromptAccess(opens, reads *int) swarmTranscriptAccess {
	return swarmTranscriptAccess{
		open: func(root *os.Root, name string) (*os.File, error) {
			(*opens)++
			return openSwarmTranscript(root, name)
		},
		stat:   (*os.File).Stat,
		reader: func(file *os.File) io.ReaderAt { return swarmWindowCountingReader{file, reads} },
	}
}

func TestSwarmPromptClaudeNewestLineAndCache(t *testing.T) {
	bindings, stateDir, proc, home := fixtureSwarmPromptClaude(t)
	history := filepath.Join(home, swarmPromptHistory)
	long := "Rework the landing page so that live rows come first"
	writeSwarmWindowFixture(t, history, strings.Join([]string{
		claudePromptRecord(t, swarmPromptClaudeNative, long+"\nand fold what is idle", swarmPromptBase),
		claudePromptRecord(t, swarmPromptOtherNative, swarmPromptPrivate+" of a session that is not live", swarmPromptBase+1000),
		claudePromptRecord(t, swarmPromptClaudeNative, "fix it", swarmPromptBase+2000),
		// Older than both, but later in the file: the time decides.
		claudePromptRecord(t, swarmPromptClaudeNative, "An older long prompt that must not be shown", swarmPromptBase-5000),
		`{"display":"` + swarmPromptPrivate + ` of a record that is still being written`,
	}, "\n"))
	opens, reads := 0, 0
	read := promptHistoryReader(bindings, proc, countingSwarmPromptAccess(&opens, &reads))

	observed := read(t.Context())
	got := observed.Prompts["agent-claude"]
	if observed.Status != "ok" || observed.Sessions != 1 || len(observed.Unknown) != 0 ||
		got.Text != "fix it" || got.More || !got.At.Equal(swarmPromptMillis(swarmPromptBase+2000)) ||
		got.Kind != "typed" || got.Source != "claude prompt history" ||
		got.Earlier == nil || got.Earlier.Text != long || !got.Earlier.More || !got.Earlier.At.Equal(swarmPromptMillis(swarmPromptBase)) {
		t.Fatalf("unexpected observation: %+v, earlier %+v", observed, got.Earlier)
	}
	data, err := json.Marshal(observed)
	if err != nil || strings.Contains(string(data), swarmPromptPrivate) {
		t.Fatal("observation holds text of another session or of a damaged record, or failed to marshal")
	}

	// An unchanged file is opened and compared, and not decoded again.
	cold := reads
	warm := read(t.Context())
	if cold == 0 || opens != 2 || reads != cold || warm.Prompts["agent-claude"].Text != "fix it" {
		t.Fatalf("warm observation = %+v, opens = %d, reads = %d, cold reads = %d", warm, opens, reads, cold)
	}

	// A second session of the same file was not looked for before: the cached
	// reading does not answer for it.
	fixtureSwarmWindowSession(t, stateDir, proc, "claude", "agent-second", swarmPromptOtherNative, home)
	both := read(t.Context())
	if reads <= cold || both.Prompts["agent-claude"].Text != "fix it" ||
		both.Prompts["agent-second"].Text != swarmPromptPrivate+" of a session that is not live" {
		t.Fatalf("a newly live session was answered from a reading that did not look for it: %+v, reads %d", both, reads)
	}
	if err := os.Remove(filepath.Join(stateDir, "agent-second.json")); err != nil {
		t.Fatal(err)
	}

	// A new record replaces the line, and a long one needs no earlier line.
	f, err := os.OpenFile(history, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	next := "Now make the campaign page shorter than three screens"
	if _, err := f.WriteString("\n" + claudePromptRecord(t, swarmPromptClaudeNative, next, swarmPromptBase+9000) + "\n"); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	before := reads
	changed := read(t.Context())
	if got := changed.Prompts["agent-claude"]; reads <= before || got.Text != next || got.More || got.Earlier != nil {
		t.Fatalf("changed history: %+v, earlier %+v", got, got.Earlier)
	}
	if data, _ := json.Marshal(changed); strings.Contains(string(data), swarmPromptPrivate) {
		t.Fatal("a session that is no longer live is still answered")
	}
}

// When two records carry the same time, the later one in the file is the
// newer one, for the newest line and for the earlier one.
func TestSwarmPromptSameTimeTakesTheLaterRecord(t *testing.T) {
	bindings, _, proc, home := fixtureSwarmPromptClaude(t)
	writeSwarmWindowFixture(t, filepath.Join(home, swarmPromptHistory), strings.Join([]string{
		claudePromptRecord(t, swarmPromptClaudeNative, "The first long line of the same second", swarmPromptBase),
		claudePromptRecord(t, swarmPromptClaudeNative, "The second long line of the same second", swarmPromptBase),
		claudePromptRecord(t, swarmPromptClaudeNative, "no", swarmPromptBase+1),
		claudePromptRecord(t, swarmPromptClaudeNative, "yes", swarmPromptBase+1),
	}, "\n")+"\n")
	got := newPromptHistoryReader(bindings, proc)(t.Context()).Prompts["agent-claude"]
	if got.Text != "yes" || got.Earlier == nil || got.Earlier.Text != "The second long line of the same second" {
		t.Fatalf("got %+v, earlier %+v", got, got.Earlier)
	}

	// The same for two older long lines that follow the newest line in the file.
	bindings, _, proc, home = fixtureSwarmPromptClaude(t)
	writeSwarmWindowFixture(t, filepath.Join(home, swarmPromptHistory), strings.Join([]string{
		claudePromptRecord(t, swarmPromptClaudeNative, "yes", swarmPromptBase+5),
		claudePromptRecord(t, swarmPromptClaudeNative, "The first older long line of one second", swarmPromptBase),
		claudePromptRecord(t, swarmPromptClaudeNative, "The second older long line of one second", swarmPromptBase),
	}, "\n")+"\n")
	got = newPromptHistoryReader(bindings, proc)(t.Context()).Prompts["agent-claude"]
	if got.Text != "yes" || got.Earlier == nil || got.Earlier.Text != "The second older long line of one second" {
		t.Fatalf("older lines of one time: got %+v, earlier %+v", got, got.Earlier)
	}
}

// The earlier line is the newest long one before the newest line, wherever
// the records are in the file.
func TestSwarmPromptEarlierLineInAnyFileOrder(t *testing.T) {
	bindings, _, proc, home := fixtureSwarmPromptClaude(t)
	writeSwarmWindowFixture(t, filepath.Join(home, swarmPromptHistory), strings.Join([]string{
		claudePromptRecord(t, swarmPromptClaudeNative, "ok", swarmPromptBase+9000),
		claudePromptRecord(t, swarmPromptClaudeNative, "The long line of the middle is the one to show", swarmPromptBase+5000),
		claudePromptRecord(t, swarmPromptClaudeNative, "The oldest long line is not the one to show at all", swarmPromptBase+1000),
		claudePromptRecord(t, swarmPromptClaudeNative, "short", swarmPromptBase+7000),
		claudePromptRecord(t, swarmPromptClaudeNative, "A long line that is older than the middle one, late in the file", swarmPromptBase+3000),
	}, "\n")+"\n")
	got := newPromptHistoryReader(bindings, proc)(t.Context()).Prompts["agent-claude"]
	if got.Text != "ok" || got.Earlier == nil || got.Earlier.Text != "The long line of the middle is the one to show" ||
		!got.Earlier.At.Equal(swarmPromptMillis(swarmPromptBase+5000)) {
		t.Fatalf("got %+v, earlier %+v", got, got.Earlier)
	}
}

func TestSwarmPromptCodexAgyAndOtherHarness(t *testing.T) {
	root := t.TempDir()
	bindings, _, proc := makeSwarmHerdrDirectories(t, root)
	// One state directory for each binding: a state directory takes its
	// client's directory from the first binding that names it.
	state := func(name string) string {
		dir := filepath.Join(root, "state-"+name)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	codexHome, agyHome := filepath.Join(root, "codex"), filepath.Join(root, "agy")
	writeSwarmHerdrJSON(t, bindings, "codex", map[string]any{"harness": "codex", "config_home": codexHome, "state_dir": state("codex")})
	writeSwarmHerdrJSON(t, bindings, "agy", map[string]any{"harness": "agy", "agy_home": agyHome, "state_dir": state("agy")})
	writeSwarmHerdrJSON(t, bindings, "hermes", map[string]any{"harness": "hermes", "config_home": filepath.Join(root, "hermes"), "state_dir": state("hermes")})
	codexNative, agyNative := "33652c68-2f28-41b4-9335-3eb1bb311a91", "7c1f4f0e-9d3a-4b52-8a55-0d2f8c7b6e10"
	fixtureSwarmWindowSession(t, state("codex"), proc, "codex", "agent-codex", codexNative, root)
	// Two registrations of one client session both get its line.
	fixtureSwarmWindowSession(t, state("codex"), proc, "codex", "agent-codex-again", codexNative, root)
	fixtureSwarmWindowSession(t, state("agy"), proc, "agy", "agent-agy", agyNative, root)
	fixtureSwarmWindowSession(t, state("hermes"), proc, "hermes", "agent-hermes", "fixture-hermes", root)
	// Codex counts seconds and names the text "text".
	writeSwarmWindowFixture(t, filepath.Join(codexHome, swarmPromptHistory),
		`{"session_id":"`+codexNative+`","ts":1795990000,"text":"Port the watcher to Go and keep the Python tests green"}`+"\n"+
			// The keys of the other clients do not count for Codex.
			`{"sessionId":"`+codexNative+`","timestamp":1795999999000,"display":"`+swarmPromptPrivate+`"}`+"\n")
	// Antigravity counts milliseconds and marks a slash command.
	writeSwarmPromptHistoryAtRest(t, filepath.Join(agyHome, swarmPromptHistory),
		`{"conversationId":"`+agyNative+`","display":"Route the power stage of the board again","timestamp":1795990000500,"workspace":"w"}`+"\n"+
			`{"conversationId":"`+agyNative+`","display":"/model","timestamp":1795990009000,"type":"slash_command","workspace":"w"}`+"\n"+
			`{"display":"`+swarmPromptPrivate+` typed before a conversation existed","timestamp":1795990009500,"workspace":"w"}`+"\n")

	observed := newPromptHistoryReader(bindings, proc)(t.Context())
	codex, agy := observed.Prompts["agent-codex"], observed.Prompts["agent-agy"]
	if observed.Status != "ok" || observed.Sessions != 4 || len(observed.Prompts) != 3 || observed.Prompts["agent-codex-again"] != codex ||
		codex.Text != "Port the watcher to Go and keep the Python tests green" || !codex.At.Equal(time.Unix(1795990000, 0)) || codex.Source != "codex prompt history" ||
		agy.Text != "Route the power stage of the board again" || !agy.At.Equal(swarmPromptMillis(1795990000500)) || agy.Source != "agy prompt history" ||
		observed.Unknown["agent-hermes"] != swarmPromptNoHarness || len(observed.Unknown) != 1 {
		t.Fatalf("unexpected observation: %+v", observed)
	}
	if data, _ := json.Marshal(observed); strings.Contains(string(data), swarmPromptPrivate) {
		t.Fatal("a record of another client's shape, or one with no conversation, was taken")
	}
}

func TestSwarmPromptFirstLine(t *testing.T) {
	long := strings.Repeat("é", swarmPromptRunes)
	for _, test := range []struct {
		name, text, want string
		more             bool
	}{
		{"one line", "Fix the flaky test", "Fix the flaky test", false},
		{"further lines", "Fix the flaky test\nand say why it was flaky", "Fix the flaky test", true},
		{"blank lines first", "\n \r\n\t\nFix it\n", "Fix it", false},
		{"only blank lines after", "Fix it\n\n  \n", "Fix it", false},
		{"carriage returns", "Fix it\r\nnow", "Fix it", true},
		{"a carriage return ends a line", "Fix\rit", "Fix", true},
		{"a line separator ends a line", "first line\u2028SECOND LINE", "first line", true},
		{"a paragraph separator ends a line", "first line\u2029SECOND LINE", "first line", true},
		{"a next-line character ends a line", "first line\u0085SECOND LINE", "first line", true},
		{"a vertical tab ends a line", "first line\vSECOND LINE", "first line", true},
		{"a form feed ends a line", "first line\fSECOND LINE", "first line", true},
		{"private-use characters go", "ab\ue000cd\uf8ff", "abcd", false},
		{"a line of filler letters is blank", "\u3164\u3164\u3164\nThe visible line", "The visible line", false},
		{"a line of choseong fillers is blank", "\u115f\u115f\nThe visible line", "The visible line", false},
		{"a line of jungseong fillers is blank", "\u1160\nThe visible line", "The visible line", false},
		{"a line of halfwidth fillers is blank", "\uffa0 \uffa0\nThe visible line", "The visible line", false},
		{"a line of object marks is blank", "\ufffc\nThe visible line", "The visible line", false},
		{"a line of braille blanks is blank", "\u2800 \u2800\nThe visible line", "The visible line", false},
		{"marks with nothing to stand on are blank", "\u0301\ufe0f\nThe visible line", "The visible line", false},
		{"blank-looking lines after it are not more", "Fix it\n\u3164 \u200b\n\u2800", "Fix it", false},
		{"a mark on a letter stays", "cafe\u0301", "cafe\u0301", false},
		{"white space runs", "  Fix \t  the\u00a0\u2003test  ", "Fix the test", false},
		{"escape sequence", "\x1b[31mred\x1b[0m alert\x07", "[31mred[0m alert", false},
		{"direction override", "abc\u202edef\u2066ghi\u200b\ufeff", "abcdefghi", false},
		{"bytes that are not text", "caf\xff\xfe latte", "caf latte", false},
		{"only control characters", "\x00\x01\x1b\n\u200b", "", false},
		{"empty", "", "", false},
		{"exactly the limit", long, long, false},
		{"one over the limit", long + "x", long, true},
		{"a space at the limit", long[:len(long)-2] + " yz", long[:len(long)-2], true},
		{"emoji stay", "ship it 🚀", "ship it 🚀", false},
	} {
		line, more := swarmPromptFirstLine(test.text)
		if line != test.want || more != test.more {
			t.Errorf("%s: got %q more=%v, want %q more=%v", test.name, line, more, test.want, test.more)
		}
		if !utf8.ValidString(line) || utf8.RuneCountInString(line) > swarmPromptRunes {
			t.Errorf("%s: line is not valid text within the limit: %d characters", test.name, utf8.RuneCountInString(line))
		}
	}
}

func TestSwarmPromptSkipsBareCommandsAndBlankRecords(t *testing.T) {
	for _, test := range []struct {
		name, newest, want string
	}{
		{"bare command", "/compact", "The prompt before it"},
		{"bare namespaced command", "/pdf-viewer:open", "The prompt before it"},
		{"blank record", " \n\t", "The prompt before it"},
		{"command with an argument", "/loop 5m check the deploy", "/loop 5m check the deploy"},
		{"a path is not a command", "/home/fixture/board.kicad_pcb", "/home/fixture/board.kicad_pcb"},
		{"a slash and a digit", "/2 is the ratio", "/2 is the ratio"},
	} {
		bindings, _, proc, home := fixtureSwarmPromptClaude(t)
		writeSwarmWindowFixture(t, filepath.Join(home, swarmPromptHistory),
			claudePromptRecord(t, swarmPromptClaudeNative, "The prompt before it", swarmPromptBase)+"\n"+
				claudePromptRecord(t, swarmPromptClaudeNative, test.newest, swarmPromptBase+1000)+"\n")
		if got := newPromptHistoryReader(bindings, proc)(t.Context()).Prompts["agent-claude"]; got.Text != test.want {
			t.Errorf("%s: got %q, want %q", test.name, got.Text, test.want)
		}
	}
}

// Records that are not what the client writes are passed over one by one.
func TestSwarmPromptPassesOverDamagedRecords(t *testing.T) {
	bindings, _, proc, home := fixtureSwarmPromptClaude(t)
	id := `"sessionId":"` + swarmPromptClaudeNative + `"`
	late := "9999999999999"
	writeSwarmWindowFixture(t, filepath.Join(home, swarmPromptHistory), strings.Join([]string{
		claudePromptRecord(t, swarmPromptClaudeNative, "ok then", swarmPromptBase),
		`{` + id + `,"display":"` + swarmPromptPrivate + ` text time","timestamp":"` + late + `"}`,
		`{` + id + `,"display":["` + swarmPromptPrivate + `"],"timestamp":` + late + `}`,
		`{` + id + `,"display":"` + swarmPromptPrivate + ` no time"}`,
		`{` + id + `,"timestamp":` + late + `}`,
		`{` + id + `,"display":"` + swarmPromptPrivate + ` negative","timestamp":-5}`,
		`{` + id + `,"display":"` + swarmPromptPrivate + ` year 9999","timestamp":253402300800000000}`,
		`{"sessionId":7,"display":"` + swarmPromptPrivate + ` id type","timestamp":` + late + `}`,
		`[` + id + `]`,
		`"` + swarmPromptPrivate + `"`,
		`{` + id + `,"display":"` + swarmPromptPrivate + ` cut off`,
		``,
	}, "\n"))
	observed := newPromptHistoryReader(bindings, proc)(t.Context())
	if got := observed.Prompts["agent-claude"]; got.Text != "ok then" || got.Earlier != nil || len(observed.Unknown) != 0 {
		t.Fatalf("unexpected observation: %+v", observed)
	}
	if data, _ := json.Marshal(observed); strings.Contains(string(data), swarmPromptPrivate) {
		t.Fatal("a damaged record was taken")
	}
}

type swarmPromptByteCounter struct {
	io.ReaderAt
	bytes *int64
}

func (reader swarmPromptByteCounter) ReadAt(p []byte, offset int64) (int, error) {
	n, err := reader.ReaderAt.ReadAt(p, offset)
	*reader.bytes += int64(n)
	return n, err
}

func TestSwarmPromptTailLimit(t *testing.T) {
	bindings, _, proc, home := fixtureSwarmPromptClaude(t)
	history := filepath.Join(home, swarmPromptHistory)
	filler := claudePromptRecord(t, swarmPromptOtherNative, strings.Repeat("x", 4000), swarmPromptBase+1) + "\n"
	old := claudePromptRecord(t, swarmPromptClaudeNative, "A prompt that lies before the tail", swarmPromptBase) + "\n"
	var contents strings.Builder
	contents.WriteString(old)
	for contents.Len() < swarmPromptMaxTail+len(old)+len(filler) {
		contents.WriteString(filler)
	}
	writeSwarmWindowFixture(t, history, contents.String())
	var fetched int64
	access := swarmTranscriptAccess{open: openSwarmTranscript, stat: (*os.File).Stat,
		reader: func(file *os.File) io.ReaderAt { return swarmPromptByteCounter{file, &fetched} }}
	observed := promptHistoryReader(bindings, proc, access)(t.Context())
	if len(observed.Prompts) != 0 || observed.Unknown["agent-claude"] != swarmPromptNone || fetched != swarmPromptMaxTail {
		t.Fatalf("a record before the tail was read, or more than the tail: %+v, %d bytes", observed, fetched)
	}

	// The same record at the end of the file is inside the tail.
	writeSwarmWindowFixture(t, history, contents.String()+old)
	fetched = 0
	observed = promptHistoryReader(bindings, proc, access)(t.Context())
	if observed.Prompts["agent-claude"].Text != "A prompt that lies before the tail" || fetched != swarmPromptMaxTail {
		t.Fatalf("the newest record was not read from the tail: %+v, %d bytes", observed, fetched)
	}
}

func TestSwarmPromptRefusesWhatIsNotTheClientsOwnFile(t *testing.T) {
	record := func(t *testing.T) string {
		return claudePromptRecord(t, swarmPromptClaudeNative, swarmPromptPrivate, swarmPromptBase) + "\n"
	}
	expect := func(t *testing.T, observed swarmPromptObservation, reason string) {
		t.Helper()
		data, _ := json.Marshal(observed)
		if observed.Status != "ok" || len(observed.Prompts) != 0 || observed.Unknown["agent-claude"] != reason || strings.Contains(string(data), swarmPromptPrivate) {
			t.Fatalf("want reason %q, got %+v", reason, observed)
		}
	}
	t.Run("no history file", func(t *testing.T) {
		bindings, _, proc, home := fixtureSwarmPromptClaude(t)
		if err := os.MkdirAll(home, 0700); err != nil {
			t.Fatal(err)
		}
		expect(t, newPromptHistoryReader(bindings, proc)(t.Context()), swarmPromptNoHistory)
	})
	t.Run("no client directory", func(t *testing.T) {
		bindings, _, proc, _ := fixtureSwarmPromptClaude(t)
		expect(t, newPromptHistoryReader(bindings, proc)(t.Context()), swarmPromptUnopened)
	})
	t.Run("link to a file outside", func(t *testing.T) {
		bindings, _, proc, home := fixtureSwarmPromptClaude(t)
		outside := filepath.Join(t.TempDir(), "elsewhere.jsonl")
		writeSwarmWindowFixture(t, outside, record(t))
		if err := os.MkdirAll(home, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(home, swarmPromptHistory)); err != nil {
			t.Fatal(err)
		}
		expect(t, newPromptHistoryReader(bindings, proc)(t.Context()), swarmPromptUnopened)
	})
	t.Run("link to a file inside", func(t *testing.T) {
		bindings, _, proc, home := fixtureSwarmPromptClaude(t)
		writeSwarmWindowFixture(t, filepath.Join(home, "other.jsonl"), record(t))
		if err := os.Symlink("other.jsonl", filepath.Join(home, swarmPromptHistory)); err != nil {
			t.Fatal(err)
		}
		expect(t, newPromptHistoryReader(bindings, proc)(t.Context()), swarmPromptUnopened)
	})
	t.Run("a directory", func(t *testing.T) {
		bindings, _, proc, home := fixtureSwarmPromptClaude(t)
		if err := os.MkdirAll(filepath.Join(home, swarmPromptHistory), 0700); err != nil {
			t.Fatal(err)
		}
		expect(t, newPromptHistoryReader(bindings, proc)(t.Context()), swarmPromptUnopened)
	})
	t.Run("a file of another user", func(t *testing.T) {
		bindings, _, proc, home := fixtureSwarmPromptClaude(t)
		writeSwarmWindowFixture(t, filepath.Join(home, swarmPromptHistory), record(t))
		reads := 0
		access := swarmTranscriptAccess{open: openSwarmTranscript,
			stat: func(file *os.File) (os.FileInfo, error) {
				info, err := file.Stat()
				if err != nil {
					return nil, err
				}
				altered := *info.Sys().(*syscall.Stat_t)
				altered.Uid++
				return swarmFileInfoWithOwner{info, altered}, nil
			},
			reader: func(file *os.File) io.ReaderAt { return swarmWindowCountingReader{file, &reads} }}
		expect(t, promptHistoryReader(bindings, proc, access)(t.Context()), swarmPromptNotOwned)
		if reads != 0 {
			t.Fatalf("a file of another user was read %d times before it was refused", reads)
		}
	})
	t.Run("a client directory that is not absolute", func(t *testing.T) {
		root := t.TempDir()
		bindings, stateDir, proc := makeSwarmHerdrDirectories(t, root)
		writeSwarmHerdrJSON(t, bindings, "claude", map[string]any{"harness": "claude", "config_home": "claude", "state_dir": stateDir})
		fixtureSwarmWindowSession(t, stateDir, proc, "claude", "agent-claude", swarmPromptClaudeNative, root)
		expect(t, newPromptHistoryReader(bindings, proc)(t.Context()), swarmPromptNoHome)
	})
}

type swarmFileInfoWithTime struct {
	os.FileInfo
	modified time.Time
}

func (f swarmFileInfoWithTime) ModTime() time.Time { return f.modified }

// A client writes to its history while the server reads it. A reading that
// the file changed under is taken again. One that never comes to rest is not
// used: what the last reading at rest gave still stands, and a session that
// it did not look for is told why it has no line.
func TestSwarmPromptFileThatChangesDuringTheRead(t *testing.T) {
	bindings, stateDir, proc, home := fixtureSwarmPromptClaude(t)
	writeSwarmWindowFixture(t, filepath.Join(home, swarmPromptHistory), strings.Join([]string{
		claudePromptRecord(t, swarmPromptClaudeNative, "A prompt in a file that keeps changing", swarmPromptBase),
		claudePromptRecord(t, swarmPromptOtherNative, swarmPromptPrivate+" in a reading that the file changed under", swarmPromptBase),
	}, "\n")+"\n")
	stats, reads := 0, 0
	moving := func(int) bool { return false }
	access := swarmTranscriptAccess{open: openSwarmTranscript,
		stat: func(file *os.File) (os.FileInfo, error) {
			stats++
			info, err := file.Stat()
			if err != nil || !moving(stats) {
				return info, err
			}
			return swarmFileInfoWithTime{info, info.ModTime().Add(time.Duration(stats) * time.Second)}, nil
		},
		reader: func(file *os.File) io.ReaderAt { return swarmWindowCountingReader{file, &reads} }}

	// A file that changes during every read, with no earlier reading: no
	// line, and the file is read again at the next observation.
	moving = func(int) bool { return true }
	read := promptHistoryReader(bindings, proc, access)
	observed := read(t.Context())
	if len(observed.Prompts) != 0 || observed.Unknown["agent-claude"] != swarmPromptUnsettled || reads != swarmPromptAttempts {
		t.Fatalf("a reading of a file that never comes to rest: %+v, reads %d", observed, reads)
	}
	if read(t.Context()); reads != 2*swarmPromptAttempts {
		t.Fatalf("the file was not read again: reads %d", reads)
	}

	// The first two looks see different times; the reading is taken again
	// and then holds.
	stats, reads = 0, 0
	moving = func(look int) bool { return look <= 2 }
	read = promptHistoryReader(bindings, proc, access)
	observed = read(t.Context())
	if observed.Prompts["agent-claude"].Text != "A prompt in a file that keeps changing" || len(observed.Unknown) != 0 || reads != 2 {
		t.Fatalf("a reading that the file changed under was not taken again: %+v, reads %d", observed, reads)
	}
	if read(t.Context()); reads != 2 {
		t.Fatalf("a reading at rest was not kept: reads %d", reads)
	}

	// From now on the file changes during every read. The line of the last
	// reading at rest stands. A session that became live meanwhile was not
	// looked for then: it gets the reason, not a line from a reading that
	// the file changed under. Every observation tries again.
	moving = func(int) bool { return true }
	fixtureSwarmWindowSession(t, stateDir, proc, "claude", "agent-second", swarmPromptOtherNative, home)
	for round := 1; round <= 2; round++ {
		observed = read(t.Context())
		data, _ := json.Marshal(observed)
		if observed.Prompts["agent-claude"].Text != "A prompt in a file that keeps changing" || len(observed.Prompts) != 1 ||
			observed.Unknown["agent-second"] != swarmPromptUnsettled || strings.Contains(string(data), swarmPromptPrivate) ||
			reads != 2+round*swarmPromptAttempts {
			t.Fatalf("round %d on a file that stopped coming to rest: %+v, reads %d", round, observed, reads)
		}
	}
}

// Antigravity rewrites its history in place. For a moment the file is empty
// or holds a part, and looks unchanged across a read. Its reading counts
// only when the file has been at rest for two seconds.
func TestSwarmPromptAgyHistoryMustBeAtRest(t *testing.T) {
	root := t.TempDir()
	bindings, stateDir, proc := makeSwarmHerdrDirectories(t, root)
	home := filepath.Join(root, "agy")
	writeSwarmHerdrJSON(t, bindings, "agy", map[string]any{"harness": "agy", "agy_home": home, "state_dir": stateDir})
	fixtureSwarmWindowSession(t, stateDir, proc, "agy", "agent-agy", agyFixtureNative, root)
	history := filepath.Join(home, swarmPromptHistory)
	writeSwarmWindowFixture(t, history, `{"conversationId":"`+agyFixtureNative+`","display":"Route the power stage of the board again","timestamp":1795990000500}`+"\n")
	info, err := os.Stat(history)
	if err != nil {
		t.Fatal(err)
	}
	clock, reads := info.ModTime().Add(swarmPromptRest-time.Millisecond), 0
	read := promptHistoryReader(bindings, proc, swarmTranscriptAccess{open: openSwarmTranscript, stat: (*os.File).Stat,
		now:    func() time.Time { return clock },
		reader: func(file *os.File) io.ReaderAt { return swarmWindowCountingReader{file, &reads} }})
	if observed := read(t.Context()); len(observed.Prompts) != 0 || observed.Unknown["agent-agy"] != swarmPromptUnsettled || reads != 0 {
		t.Fatalf("a history that was written a moment ago was read: %+v, reads %d", observed, reads)
	}
	clock = info.ModTime().Add(swarmPromptRest)
	if observed := read(t.Context()); observed.Prompts["agent-agy"].Text != "Route the power stage of the board again" || reads == 0 {
		t.Fatalf("a history at rest was not read: %+v, reads %d", observed, reads)
	}
}

type swarmPromptShortReader struct{ reads *int }

func (reader swarmPromptShortReader) ReadAt(p []byte, offset int64) (int, error) {
	(*reader.reads)++
	return 0, io.EOF
}

func TestSwarmPromptFileThatBecameShorter(t *testing.T) {
	bindings, _, proc, home := fixtureSwarmPromptClaude(t)
	writeSwarmWindowFixture(t, filepath.Join(home, swarmPromptHistory),
		claudePromptRecord(t, swarmPromptClaudeNative, swarmPromptPrivate, swarmPromptBase)+"\n")
	reads := 0
	access := swarmTranscriptAccess{open: openSwarmTranscript, stat: (*os.File).Stat,
		reader: func(file *os.File) io.ReaderAt { return swarmPromptShortReader{&reads} }}
	observed := promptHistoryReader(bindings, proc, access)(t.Context())
	if len(observed.Prompts) != 0 || observed.Unknown["agent-claude"] != swarmPromptUnread || reads != swarmPromptAttempts {
		t.Fatalf("unexpected observation: %+v, reads %d", observed, reads)
	}
}

type swarmPromptPanickingReader struct{ value any }

func (reader swarmPromptPanickingReader) ReadAt(p []byte, offset int64) (int, error) {
	if reader.value == nil {
		var none []byte
		_ = none[len(p)]
	}
	panic(reader.value)
}

// A defect in the reader is the reason of the sessions of that one file, and
// nothing of the file is in the reason.
func TestSwarmPromptContainsAReaderDefect(t *testing.T) {
	root := t.TempDir()
	bindings, stateDir, proc := makeSwarmHerdrDirectories(t, root)
	claudeHome, codexHome := filepath.Join(root, "claude"), filepath.Join(root, "codex")
	codexState := filepath.Join(root, "state-codex")
	if err := os.MkdirAll(codexState, 0700); err != nil {
		t.Fatal(err)
	}
	writeSwarmHerdrJSON(t, bindings, "claude", map[string]any{"harness": "claude", "config_home": claudeHome, "state_dir": stateDir})
	writeSwarmHerdrJSON(t, bindings, "codex", map[string]any{"harness": "codex", "config_home": codexHome, "state_dir": codexState})
	codexNative := "33652c68-2f28-41b4-9335-3eb1bb311a91"
	fixtureSwarmWindowSession(t, stateDir, proc, "claude", "agent-claude", swarmPromptClaudeNative, root)
	fixtureSwarmWindowSession(t, codexState, proc, "codex", "agent-codex", codexNative, root)
	writeSwarmWindowFixture(t, filepath.Join(claudeHome, swarmPromptHistory), claudePromptRecord(t, swarmPromptClaudeNative, swarmPromptPrivate, swarmPromptBase)+"\n")
	writeSwarmWindowFixture(t, filepath.Join(codexHome, swarmPromptHistory), `{"session_id":"`+codexNative+`","ts":1795990000,"text":"The other file is still read"}`+"\n")
	claudeHistory, err := os.Stat(filepath.Join(claudeHome, swarmPromptHistory))
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name   string
		value  any
		reason func(string) bool
	}{
		{"a panic with file content", errors.New(swarmPromptPrivate), func(reason string) bool { return reason == swarmPromptReadFailed }},
		{"a runtime fault", nil, func(reason string) bool {
			return strings.HasPrefix(reason, swarmPromptReadFailed+" (runtime error: index out of range")
		}},
	} {
		access := swarmTranscriptAccess{open: openSwarmTranscript, stat: (*os.File).Stat,
			reader: func(file *os.File) io.ReaderAt {
				if info, err := file.Stat(); err == nil && os.SameFile(info, claudeHistory) {
					return swarmPromptPanickingReader{test.value}
				}
				return file
			}}
		read := promptHistoryReader(bindings, proc, access)
		observed := read(t.Context())
		data, _ := json.Marshal(observed)
		if observed.Status != "ok" || !test.reason(observed.Unknown["agent-claude"]) || strings.Contains(string(data), swarmPromptPrivate) ||
			observed.Prompts["agent-codex"].Text != "The other file is still read" {
			t.Fatalf("%s: %+v", test.name, observed)
		}
	}
}

func TestSwarmPromptCanceledAndUnavailable(t *testing.T) {
	bindings, _, proc, home := fixtureSwarmPromptClaude(t)
	writeSwarmWindowFixture(t, filepath.Join(home, swarmPromptHistory), claudePromptRecord(t, swarmPromptClaudeNative, swarmPromptPrivate, swarmPromptBase)+"\n")
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if observed := newPromptHistoryReader(bindings, proc)(canceled); observed.Status != "unavailable" || observed.Error == "" || len(observed.Prompts) != 0 {
		t.Fatalf("a canceled read gave %+v", observed)
	}
	if observed := newPromptHistoryReader(filepath.Join(bindings, "missing"), proc)(t.Context()); observed.Status != "unavailable" || observed.Error == "" {
		t.Fatalf("a missing bindings directory gave %+v", observed)
	}
	if observed := swarmNoPromptReader(t.Context()); observed.Status != "unavailable" || observed.Prompts == nil || observed.Unknown == nil {
		t.Fatalf("the stand-in reader gave %+v", observed)
	}
}

// The decoder gives nothing for a session that was not asked for.
func TestSwarmPromptTailDecodesOnlyWantedSessions(t *testing.T) {
	contents := claudePromptRecord(t, swarmPromptClaudeNative, "The line of the session that was asked for", swarmPromptBase) + "\n" +
		claudePromptRecord(t, swarmPromptOtherNative, swarmPromptPrivate, swarmPromptBase+1) + "\n"
	file := swarmPromptHistoryFile{home: "/fixture", harness: "claude"}
	found, err := readSwarmPromptTail(strings.NewReader(contents), int64(len(contents)), file, map[string]bool{swarmPromptClaudeNative: true})
	if err != nil || len(found) != 1 || found[swarmPromptClaudeNative].Text != "The line of the session that was asked for" {
		t.Fatalf("found %d sessions, error %v", len(found), err)
	}
	if empty, err := readSwarmPromptTail(strings.NewReader(""), 0, file, map[string]bool{swarmPromptClaudeNative: true}); err != nil || len(empty) != 0 {
		t.Fatalf("an empty history gave %d sessions, error %v", len(empty), err)
	}
}

type swarmPromptCancelingReader struct {
	io.ReaderAt
	cancel context.CancelFunc
}

func (reader swarmPromptCancelingReader) ReadAt(p []byte, offset int64) (int, error) {
	reader.cancel()
	return reader.ReaderAt.ReadAt(p, offset)
}

func TestSwarmPromptReadCanceledOnTheWay(t *testing.T) {
	bindings, _, proc, home := fixtureSwarmPromptClaude(t)
	writeSwarmWindowFixture(t, filepath.Join(home, swarmPromptHistory), claudePromptRecord(t, swarmPromptClaudeNative, swarmPromptPrivate, swarmPromptBase)+"\n")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	access := swarmTranscriptAccess{open: openSwarmTranscript, stat: (*os.File).Stat,
		reader: func(file *os.File) io.ReaderAt { return swarmPromptCancelingReader{file, cancel} }}
	observed := promptHistoryReader(bindings, proc, access)(ctx)
	if len(observed.Prompts) != 0 || observed.Unknown["agent-claude"] != swarmPromptCanceled {
		t.Fatalf("a read that was canceled on the way gave %+v", observed)
	}
}

// An Antigravity conversation that another agent started has no typed prompt.
// Its line is the first line of the agent message that started it, read from
// its conversation store, with the sender when that conversation is live.
func TestSwarmPromptAgyConversationStartedByAnAgent(t *testing.T) {
	root := t.TempDir()
	bindings, stateDir, proc := makeSwarmHerdrDirectories(t, root)
	home := filepath.Join(root, "agy")
	writeSwarmHerdrJSON(t, bindings, "agy", map[string]any{"harness": "agy", "agy_home": home, "state_dir": stateDir})
	const (
		lead    = agyStartSender   // a user typed into it, after an agent had started it
		helper  = agyFixtureNative // the lead started it
		orphan  = agyStartOther    // a conversation that is not live started it
		bare    = "8a2b6c1d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"
		absent  = "9b3c7d2e-5f6a-4b7c-9d8e-0f1a2b3c4d5e"
		unknown = "ac4d8e3f-6a7b-4c8d-ae9f-1a2b3c4d5e6f"
	)
	for agent, native := range map[string]string{"agent-lead": lead, "agent-helper": helper, "agent-orphan": orphan, "agent-bare": bare, "agent-absent": absent} {
		fixtureSwarmWindowSession(t, stateDir, proc, "agy", agent, native, root)
	}
	// A session of another client with the ID of the orphan's sender: a
	// sender is a conversation of Antigravity, so this one is not named.
	fixtureSwarmWindowSession(t, stateDir, proc, "hermes", "agent-other-client", unknown, root)
	store := func(native string, steps ...agyStep) {
		writeSwarmWindowFixture(t, filepath.Join(home, "conversations", native+".db"), string(agyStore{pageSize: 4096, steps: steps}.build(t)))
	}
	store(lead, agyPrefaceStep(1), agyMessageStep(2, 300, unknown, swarmPromptPrivate+" of a message that a typed prompt replaces"), agyTypedStep(3))
	store(helper, agyPrefaceStep(1), agyMessageStep(2, 300, lead, "Count the \x1b[1mtokens\x1b[0m   of each session\nand keep "+swarmPromptPrivate+" off the page"))
	store(orphan, agyPrefaceStep(1), agyMessageStep(2, 300, unknown, "Review the parser"))
	store(bare, agyTypedStep(1))
	writeSwarmPromptHistoryAtRest(t, filepath.Join(home, swarmPromptHistory),
		`{"conversationId":"`+lead+`","display":"Split the work between two helpers","timestamp":1795990000500,"workspace":"w"}`+"\n")
	opened, reads := map[string]int{}, 0
	histories := newSwarmPromptHistories(bindings, proc, swarmTranscriptAccess{
		open: func(root *os.Root, name string) (*os.File, error) {
			opened[name]++
			return openSwarmTranscript(root, name)
		},
		stat:   (*os.File).Stat,
		reader: func(file *os.File) io.ReaderAt { return swarmWindowCountingReader{file, &reads} },
	})
	read := histories.observe

	observed := read(t.Context())
	typed, started, alone := observed.Prompts["agent-lead"], observed.Prompts["agent-helper"], observed.Prompts["agent-orphan"]
	if observed.Status != "ok" || observed.Sessions != 6 || len(observed.Prompts) != 3 || len(observed.Unknown) != 3 ||
		observed.Unknown["agent-other-client"] != swarmPromptNoHarness ||
		typed.Kind != "typed" || typed.Text != "Split the work between two helpers" || typed.From != "" || typed.Source != "agy prompt history" ||
		started.Kind != "agent message" || started.Text != "Count the [1mtokens[0m of each session" || !started.More || started.From != "agent-lead" ||
		started.Source != "agy conversation store" || !started.At.Equal(agyTime(2)) || started.Earlier != nil ||
		alone.Kind != "agent message" || alone.Text != "Review the parser" || alone.More || alone.From != "" ||
		observed.Unknown["agent-bare"] != swarmPromptNone ||
		observed.Unknown["agent-absent"] != "Antigravity has no conversation store for this session" {
		t.Fatalf("unexpected observation: %+v", observed)
	}
	data, err := json.Marshal(observed)
	if err != nil || strings.Contains(string(data), swarmPromptPrivate) {
		t.Fatal("the observation holds more than the first line, or the start of a conversation that has a typed prompt")
	}
	// The store of a session with a typed prompt is not opened for this.
	if opened[lead+".db"] != 0 || opened[helper+".db"] == 0 {
		t.Fatalf("stores opened: %v", opened)
	}
	// A start does not change: the next observation fetches nothing from a store.
	cold := reads
	if again := read(t.Context()); cold == 0 || reads != cold || again.Prompts["agent-helper"] != started || again.Unknown["agent-bare"] != swarmPromptNone {
		t.Fatalf("second observation: reads %d after %d, %+v", reads, cold, again)
	}
	// Told to forget, the reader keeps no start and reads the stores again.
	if len(histories.starts) == 0 {
		t.Fatal("no start was kept between observations")
	}
	histories.forget()
	if len(histories.starts) != 0 || len(histories.cache) != 0 {
		t.Fatalf("after forget %d starts and %d history readings are kept", len(histories.starts), len(histories.cache))
	}
	if again := read(t.Context()); reads <= cold || again.Prompts["agent-helper"] != started {
		t.Fatalf("after forget: reads %d after %d, %+v", reads, cold, again)
	}
}

// The reason why a history file gave nothing stays when the store says
// nothing either.
func TestSwarmPromptAgyKeepsTheHistoryReason(t *testing.T) {
	root := t.TempDir()
	bindings, stateDir, proc := makeSwarmHerdrDirectories(t, root)
	home := filepath.Join(root, "agy")
	writeSwarmHerdrJSON(t, bindings, "agy", map[string]any{"harness": "agy", "agy_home": home, "state_dir": stateDir})
	fixtureSwarmWindowSession(t, stateDir, proc, "agy", "agent-helper", agyFixtureNative, root)
	fixtureSwarmWindowSession(t, stateDir, proc, "agy", "agent-absent", agyStartOther, root)
	writeSwarmWindowFixture(t, filepath.Join(home, "conversations", agyFixtureNative+".db"),
		string(agyStore{pageSize: 4096, steps: []agyStep{agyPrefaceStep(1), agyMessageStep(2, 300, agyStartSender, "Review the parser")}}.build(t)))
	// A directory in the place of the history file.
	if err := os.MkdirAll(filepath.Join(home, swarmPromptHistory), 0700); err != nil {
		t.Fatal(err)
	}
	observed := newPromptHistoryReader(bindings, proc)(t.Context())
	if got := observed.Prompts["agent-helper"]; got.Kind != "agent message" || got.Text != "Review the parser" ||
		observed.Unknown["agent-absent"] != swarmPromptUnopened || len(observed.Unknown) != 1 {
		t.Fatalf("unexpected observation: %+v", observed)
	}
}

// What looks like a credential does not reach the page, also when the line
// is cut inside it. The test builds each example from parts, so that this
// file holds nothing that a secret scanner takes for a credential.
func TestSwarmPromptHidesWhatLooksLikeACredential(t *testing.T) {
	join := func(parts ...string) string { return strings.Join(parts, "") }
	letters, mixed := strings.Repeat("a", 36), strings.Repeat("a1", 12)
	for _, test := range []struct {
		name, text, want string
	}{
		{"a service key", join("use sk", "-", mixed, " for the test"), "use [hidden] for the test"},
		{"a GitHub token after a name", join("export GITHUB_TOKEN=gh", "p_", letters, " now"), "export GITHUB_TOKEN=[hidden] now"},
		{"a fine-grained GitHub token", join("github", "_pat_", letters), "[hidden]"},
		{"a Slack token", join("post with xox", "b-", strings.Repeat("1", 12), "-abcdefghij"), "post with [hidden]"},
		{"an AWS key ID", join("AK", "IA", strings.Repeat("A", 16), " is the key"), "[hidden] is the key"},
		{"a Google key", join("AI", "za", strings.Repeat("b", 30)), "[hidden]"},
		{"a signed web token", join("ey", "J", strings.Repeat("a", 12), ".", strings.Repeat("b", 12), ".", strings.Repeat("c", 12)), "[hidden]"},
		{"a private key", join("-----BEGIN ", "OPENSSH PRIVATE KEY----- b3BlbnNzaC1rZXk and more"), "[hidden]"},
		{"a password after a colon", "password: hunter2, then restart", "password: [hidden], then restart"},
		{"a quoted value after a name", `api_key = "abc def" and more`, "api_key = [hidden] and more"},
		{"a value after a secret name", "secret=x; token = 'a b'; pwd:z", "secret=[hidden]; token = [hidden]; pwd:[hidden]"},
		{"a bearer token after its header", "curl -H 'Authorization: Bearer abcdef123456' x", "curl -H 'Authorization: Bearer [hidden] x"},
		{"a bearer token of eight characters", "send Bearer abcd1234 along", "send Bearer [hidden] along"},
		{"a bearer word of seven characters stays", "the bearer pattern is old", "the bearer pattern is old"},
		{"basic authorization", "header Authorization: Basic dXNlcjpwYXNz ok", "header Authorization: Basic [hidden] ok"},
		{"a name with a prefix", "export DB_PASSWORD=hunter22 and PGPASSWORD=hunter33", "export DB_PASSWORD=[hidden] and PGPASSWORD=[hidden]"},
		{"a name with a prefix and a suffix", "set AWS_SECRET_ACCESS_KEY=abc/def+ghi and client_secret: xyz", "set AWS_SECRET_ACCESS_KEY=[hidden] and client_secret: [hidden]"},
		{"a name in a query", "get /cb?access_token=abc123&next=1", "get /cb?access_token=[hidden]"},
		{"a quoted name", `{"password": "hunter2", 'api_key': 'k'}`, `{"password": [hidden], 'api_key': [hidden]}`},
		{"names in capitals", "PASSWORD: a TOKEN=b Secret = c", "PASSWORD: [hidden] TOKEN=[hidden] Secret = [hidden]"},
		{"a key by name", "OPENAI_KEY=abc private_key: def key=ghi pw=jkl", "OPENAI_KEY=[hidden] private_key: [hidden] key=[hidden] pw=[hidden]"},
		{"an access key and credentials", "access-key: abc credentials=def credential: ghi apikey=jkl", "access-key: [hidden] credentials=[hidden] credential: [hidden] apikey=[hidden]"},
		{"words that only hold a name stay", "monkey=1 compass: north bypass=true keyboard: us passed: 3 of 5 tokens: 500", "monkey=1 compass: north bypass=true keyboard: us passed: 3 of 5 tokens: 500"},
		{"a dash inside a word begins no flag", "the two-pass plan, the public-key file and the hot-key twice", "the two-pass plan, the public-key file and the hot-key twice"},
		{"a flag at the start of the line", "--token abc for the run", "--token [hidden] for the run"},
		{"a passphrase flag", "gpg --passphrase hunter2 file", "gpg --passphrase [hidden] file"},
		{"authorization with no scheme stays", "authorization: required for all routes", "authorization: required for all routes"},
		{"a digest scheme", "Authorization: Digest abc123 x", "Authorization: Digest [hidden] x"},
		{"a group number after -u stays", "docker run -u 1000:1000 image", "docker run -u 1000:1000 image"},
		{"the password after --user", "curl --user bot:hunter2 x", "curl --user bot:[hidden] x"},
		{"a name with a suffix of its own", "password_old=abc and passphrase: correct horse", "password_old=[hidden] and passphrase: [hidden] horse"},
		{"a base64 run of 32 characters with a plus sign", "key " + strings.Repeat("aB1+", 8) + " leaked", "key [hidden] leaked"},
		{"a base64 run of 31 characters stays", "key " + strings.Repeat("aB1+", 7) + "aB1 kept", "key " + strings.Repeat("aB1+", 7) + "aB1 kept"},
		{"a base64 run with one digit stays", "key " + strings.Repeat("aBc+", 7) + "aB1+ kept", "key " + strings.Repeat("aBc+", 7) + "aB1+ kept"},
		{"a base64 run with one capital stays", "key " + strings.Repeat("ab1+", 7) + "aB1+ kept", "key " + strings.Repeat("ab1+", 7) + "aB1+ kept"},
		{"a base64 run with one small letter stays", "key " + strings.Repeat("AB1+", 7) + "aB1+ kept", "key " + strings.Repeat("AB1+", 7) + "aB1+ kept"},
		{"a run with slashes and no plus sign stays", "open Home/Halbritt2/Git/Cairn3/Docs/Plans/Swarm now", "open Home/Halbritt2/Git/Cairn3/Docs/Plans/Swarm now"},
		{"a name of 16 characters in the user's place", "clone https://" + strings.Repeat("ab", 8) + "@host/x", "clone https://[hidden]@host/x"},
		{"a name of 15 characters in the user's place stays", "clone https://" + strings.Repeat("ab", 7) + "c@host/x", "clone https://" + strings.Repeat("ab", 7) + "c@host/x"},
		{"a flag in capitals and with one dash", "run --PASSWORD a -token b --pw c --auth d --key e", "run --PASSWORD [hidden] -token [hidden] --pw [hidden] --auth [hidden] --key [hidden]"},
		{"the password after -u", "curl -u bot:hunter2 https://host/", "curl -u bot:[hidden] https://host/"},
		{"a user alone after -u stays", "mysql -u root -h db", "mysql -u root -h db"},
		{"a password with an at sign in an address", "clone https://bot:s3@cr@host/repo.git", "clone https://bot:[hidden]@host/repo.git"},
		{"a token in the place of the user", join("clone https://", strings.Repeat("ab", 10), "@host/repo.git"), "clone https://[hidden]@host/repo.git"},
		{"a short user in an address stays", "push ssh://git@host/repo.git", "push ssh://git@host/repo.git"},
		{"a GitLab token", join("gl", "pat-", strings.Repeat("a", 20)), "[hidden]"},
		{"a Google sign-in token", join("ya", "29.", strings.Repeat("a", 20)), "[hidden]"},
		{"a bot token of digits and a colon", join(strings.Repeat("1", 9), ":", strings.Repeat("a", 35)), "[hidden]"},
		{"a key in the base64 alphabet", join("key ", strings.Repeat("aB3/", 4), strings.Repeat("xY+9", 6), " leaked"), "key [hidden] leaked"},
		{"a path with capitals and digits but no such mix stays", "open docs/plans/swarm-view-design.md and cmd/cairn/swarm_window_agy_test.go", "open docs/plans/swarm-view-design.md and cmd/cairn/swarm_window_agy_test.go"},
		{"a name and a number stay", "set swarmPromptRunes=240 and limit=2048", "set swarmPromptRunes=240 and limit=2048"},
		{"exactly two digits are enough", "part abcdefghijklmnopqr01 is out", "part [hidden] is out"},
		{"a flag with a value", "mysql --password hunter2 -u root", "mysql --password [hidden] -u root"},
		{"a flag with an equals sign", "run --api-key=abc --token xyz", "run --api-key=[hidden] --token [hidden]"},
		{"the password of an address", "clone https://bot:s3cret@host/repo.git", "clone https://bot:[hidden]@host/repo.git"},
		{"a commit hash", "commit 3dc918fe0a1b2c3d4e5f60718293a4b5c6d7e8f9 broke it", "commit [hidden] broke it"},
		{"a digest of 64 hex digits", "digest " + strings.Repeat("0a1b", 16) + " differs", "digest [hidden] differs"},
		{"a run inside an identifier in parts", "key prod_" + strings.Repeat("Zq9", 8) + "_v2 leaked", "key prod_[hidden]_v2 leaked"},
		{"an identifier in parts stays", "resume 0da69563-b26a-4c87-8f3d-4eff755992c8 please", "resume 0da69563-b26a-4c87-8f3d-4eff755992c8 please"},
		{"a short hash stays", "commit 3dc918fe broke it", "commit 3dc918fe broke it"},
		{"a branch name with a date stays", "branch agy-start-int-2026-11-29x is ready", "branch agy-start-int-2026-11-29x is ready"},
		{"a run of 19 characters stays", "see abcdefghijklmnop012 there", "see abcdefghijklmnop012 there"},
		{"a run of 20 characters is hidden", "see abcdefghijklmnop0123 there", "see [hidden] there"},
		{"a long name with one digit stays", "TestSwarmWindowReadsStoreWrittenBySQLite3 fails", "TestSwarmWindowReadsStoreWrittenBySQLite3 fails"},
		{"a long number with one letter stays", "part 0123456789012345678a is out", "part 0123456789012345678a is out"},
		{"two letters and two digits are enough", "part 012345678901234567ab is out", "part [hidden] is out"},
		{"a plus sign ends a run", "part 0123456789ab+0123456789cd is out", "part 0123456789ab+0123456789cd is out"},
		{"a long name with no digit stays", "averylongnamewithoutanydigitinit stays", "averylongnamewithoutanydigitinit stays"},
		{"a long number stays", "0123456789012345678901234567890123 stays", "0123456789012345678901234567890123 stays"},
		{"the words alone stay", "the token count and the password rules of each secret store", "the token count and the password rules of each secret store"},
		{"a file flag stays", "serve --token-file /run/x/token", "serve --token-file /run/x/token"},
		{"an address with no password stays", "open https://host:8087/ and http://user@host/", "open https://host:8087/ and http://user@host/"},
		{"a path with digits stays", "read scripts/check_r05_selection.py and docs/plans/swarm-view-design.md", "read scripts/check_r05_selection.py and docs/plans/swarm-view-design.md"},
	} {
		if line, _ := swarmPromptFirstLine(test.text); line != test.want {
			t.Errorf("%s: got %q, want %q", test.name, line, test.want)
		}
	}
	// A credential that the cut would divide is hidden as a whole first: the
	// line then ends inside the word that stands for it.
	secret := join("sk", "-", strings.Repeat("Zq9", 20))
	line, more := swarmPromptFirstLine(strings.Repeat("word ", 47) + secret + " and what follows")
	last := line[strings.LastIndex(line, " ")+1:]
	if !more || strings.Contains(line, "Zq9") || last == "" || !strings.HasPrefix(swarmPromptHidden, last) || last == swarmPromptHidden ||
		utf8.RuneCountInString(line) != swarmPromptRunes {
		t.Errorf("a credential at the cut: %q more=%v", line, more)
	}
	// A line is cleaned up to a limit. What stands after it does not count:
	// a line that puts nothing on the page before the limit is blank.
	filler := string(rune(0x3164))
	if line, _ := swarmPromptFirstLine(strings.Repeat(filler, swarmPromptScan) + "late text\nThe second line"); line != "The second line" {
		t.Errorf("text after the cleaned part of a line was looked at: %d characters", utf8.RuneCountInString(line))
	}
	// A credential that the cleaning limit divides: its first piece is too
	// short to be known as one. The unfinished word is dropped, so that it
	// cannot move into the shown part when runs before it are hidden.
	// The long run before it becomes eight characters, so without the drop
	// the piece would stand inside the 240 that are shown.
	run, token := strings.Repeat("a1", 950), join("gh", "p_", strings.Repeat("Q", 36))
	for _, between := range []string{" " + strings.Repeat("w ", 67), "," + strings.Repeat("w,", 67), `,"k":"` + strings.Repeat("w", 126) + `":"`} {
		line, _ = swarmPromptFirstLine(run + between + token)
		if len(run)+len(between) != swarmPromptScan-13 || strings.Contains(line, "QQ") || strings.Contains(line, "gh"+"p_") || !strings.HasPrefix(line, swarmPromptHidden) {
			t.Errorf("a piece of a credential at the cleaning limit is given after %q: %d characters", between[:2], utf8.RuneCountInString(line))
		}
	}
	// So is one that begins after the part that is cleaned: nothing of it is
	// given, because nothing after that part is.
	line, _ = swarmPromptFirstLine(strings.Repeat("w ", swarmPromptScan) + secret)
	if strings.Contains(line, "Zq9") || utf8.RuneCountInString(line) > swarmPromptRunes {
		t.Errorf("a credential after the cleaned part: %d characters", utf8.RuneCountInString(line))
	}
}

// A line of 24 characters is not short. A shorter one also gets the newest
// earlier line of 24 characters or more.
func TestSwarmPromptShortMeansUnderTwentyFourCharacters(t *testing.T) {
	under, exact := strings.Repeat("a", 23), strings.Repeat("b", 24)
	for _, test := range []struct {
		name, older, newest, earlier string
	}{
		{"23 characters are short", exact, under, exact},
		{"24 characters are not short", exact + " and more", exact, ""},
		{"an earlier line of 23 characters does not count", under, "ok", ""},
		{"an earlier line of 24 characters counts", exact, "ok", exact},
	} {
		bindings, _, proc, home := fixtureSwarmPromptClaude(t)
		writeSwarmWindowFixture(t, filepath.Join(home, swarmPromptHistory),
			claudePromptRecord(t, swarmPromptClaudeNative, test.older, swarmPromptBase)+"\n"+
				claudePromptRecord(t, swarmPromptClaudeNative, test.newest, swarmPromptBase+1000)+"\n")
		got := newPromptHistoryReader(bindings, proc)(t.Context()).Prompts["agent-claude"]
		earlier := ""
		if got.Earlier != nil {
			earlier = got.Earlier.Text
		}
		if got.Text != test.newest || earlier != test.earlier {
			t.Errorf("%s: got %q with earlier %q, want earlier %q", test.name, got.Text, earlier, test.earlier)
		}
	}
}

// The time of a line is the time of its record, to the millisecond that
// Claude Code and Antigravity write and to the second that Codex writes.
func TestSwarmPromptTimeIsTheRecordsOwn(t *testing.T) {
	const session = swarmPromptClaudeNative
	wanted := map[string]bool{session: true}
	for step := int64(0); step < 300; step++ {
		millis := swarmPromptBase + step*7 + 1
		for _, harness := range []string{"claude", "agy"} {
			record := `{"sessionId":"` + session + `","conversationId":"` + session + `","display":"A line with a time","timestamp":` + fmt.Sprint(millis) + "}\n"
			found, err := readSwarmPromptTail(strings.NewReader(record), int64(len(record)), swarmPromptHistoryFile{home: "/fixture", harness: harness}, wanted)
			if at := found[session].At; err != nil || !at.Equal(time.UnixMilli(millis)) || at.Nanosecond()%1_000_000 != 0 {
				t.Fatalf("%s: record time %d ms gave %s", harness, millis, at.Format(time.RFC3339Nano))
			}
		}
		seconds := swarmPromptBase/1000 + step
		record := `{"session_id":"` + session + `","text":"A line with a time","ts":` + fmt.Sprint(seconds) + "}\n"
		found, err := readSwarmPromptTail(strings.NewReader(record), int64(len(record)), swarmPromptHistoryFile{home: "/fixture", harness: "codex"}, wanted)
		if at := found[session].At; err != nil || !at.Equal(time.Unix(seconds, 0)) {
			t.Fatalf("codex: record time %d s gave %s", seconds, at.Format(time.RFC3339Nano))
		}
	}
	// A Codex record with a time that is no time, or with none, is passed over.
	for _, ts := range []string{`"ts":-5,`, `"ts":253402300800,`, ``} {
		record := `{"session_id":"` + session + `",` + ts + `"text":"A line with no time"}` + "\n"
		found, err := readSwarmPromptTail(strings.NewReader(record), int64(len(record)), swarmPromptHistoryFile{home: "/fixture", harness: "codex"}, wanted)
		if err != nil || len(found) != 0 {
			t.Fatalf("codex: a record with %q was taken", ts)
		}
	}
}

// The reader keeps no line of a session that is no longer live, and none at
// all once it is told to forget.
func TestSwarmPromptKeepsOnlyTheLinesOfLiveSessions(t *testing.T) {
	bindings, stateDir, proc, home := fixtureSwarmPromptClaude(t)
	fixtureSwarmWindowSession(t, stateDir, proc, "claude", "agent-second", swarmPromptOtherNative, home)
	writeSwarmWindowFixture(t, filepath.Join(home, swarmPromptHistory), strings.Join([]string{
		claudePromptRecord(t, swarmPromptClaudeNative, "The line of the session that stays", swarmPromptBase),
		claudePromptRecord(t, swarmPromptOtherNative, swarmPromptPrivate+" of the session that ends", swarmPromptBase),
	}, "\n")+"\n")
	reads := 0
	histories := newSwarmPromptHistories(bindings, proc, swarmTranscriptAccess{open: openSwarmTranscript, stat: (*os.File).Stat,
		reader: func(file *os.File) io.ReaderAt { return swarmWindowCountingReader{file, &reads} }})
	kept := func() string {
		data, err := json.Marshal(struct {
			Found    []map[string]swarmPrompt
			Searched []map[string]bool
		}{})
		if err != nil {
			t.Fatal(err)
		}
		all := string(data)
		for _, reading := range histories.cache {
			found, _ := json.Marshal(reading.found)
			searched, _ := json.Marshal(reading.searched)
			all += string(found) + string(searched)
		}
		return all
	}
	if observed := histories.observe(t.Context()); len(observed.Prompts) != 2 || !strings.Contains(kept(), swarmPromptPrivate) {
		t.Fatalf("both sessions are live: %+v", observed)
	}
	// One session ends. The file did not change, so it is not read again,
	// and what is kept has only the session that stays.
	if err := os.Remove(filepath.Join(stateDir, "agent-second.json")); err != nil {
		t.Fatal(err)
	}
	cold := reads
	observed := histories.observe(t.Context())
	if len(observed.Prompts) != 1 || reads != cold || strings.Contains(kept(), swarmPromptPrivate) || strings.Contains(kept(), swarmPromptOtherNative) ||
		!strings.Contains(kept(), "The line of the session that stays") {
		t.Fatalf("after one session ended: %+v, reads %d after %d", observed, reads, cold)
	}
	// The same holds for a reading that is kept because the file does not
	// come to rest: it is cut down to the sessions that are still live.
	settled := newSwarmPromptHistories(bindings, proc, swarmTranscriptAccess{open: openSwarmTranscript, stat: (*os.File).Stat})
	fixtureSwarmWindowSession(t, stateDir, proc, "claude", "agent-second", swarmPromptOtherNative, home)
	if both := settled.observe(t.Context()); len(both.Prompts) != 2 {
		t.Fatalf("both sessions are live again: %+v", both)
	}
	if err := os.Remove(filepath.Join(stateDir, "agent-second.json")); err != nil {
		t.Fatal(err)
	}
	looks := 0
	settled.access.stat = func(file *os.File) (os.FileInfo, error) {
		looks++
		info, err := file.Stat()
		if err != nil {
			return nil, err
		}
		return swarmFileInfoWithTime{info, info.ModTime().Add(time.Duration(looks) * time.Second)}, nil
	}
	moved := settled.observe(t.Context())
	for _, reading := range settled.cache {
		if kept, _ := json.Marshal(reading.found); len(moved.Prompts) != 1 || strings.Contains(string(kept), swarmPromptPrivate) {
			t.Fatalf("a reading kept through an unsettled read holds a session that ended: %+v", moved)
		}
	}
	// Told to forget, it keeps nothing and decodes the file again when asked.
	histories.forget()
	if len(histories.cache) != 0 || len(histories.starts) != 0 || kept() != "{\"Found\":null,\"Searched\":null}" {
		t.Fatalf("something was kept after forget: %d files, %d stores", len(histories.cache), len(histories.starts))
	}
	if observed := histories.observe(t.Context()); observed.Prompts["agent-claude"].Text != "The line of the session that stays" || reads <= cold {
		t.Fatalf("after forget: %+v, reads %d", observed, reads)
	}
}

// The prompt observation does not outlive the pages that asked for it: when
// the last one has gone the loop holds nothing and tells the reader to forget.
// A later page gets nothing that an earlier page left.
func TestSwarmPromptLoopKeepsNothingWhenTheLastPageHasGone(t *testing.T) {
	line := swarmPrompt{swarmPromptLine: swarmPromptLine{Text: "A line of a prompt", At: time.Now()}, Kind: swarmPromptTyped, Source: "claude prompt history"}
	entered, leave := make(chan struct{}, 8), make(chan struct{})
	held := false
	loop := newSwarmPromptLoop(func(ctx context.Context) swarmPromptObservation {
		if held {
			entered <- struct{}{}
			<-leave
		}
		return swarmPromptObservation{ObservedAt: time.Now(), Status: "ok", Prompts: map[string]swarmPrompt{"agent": line}}
	}, time.Hour, time.Hour)
	forgot := make(chan struct{}, 8)
	loop.idle = func() { forgot <- struct{}{} }
	has := func() bool {
		_, _, ok := loop.get(time.Now())
		return ok
	}
	loop.acquire()
	loop.first(t.Context(), 10*time.Second)
	loop.acquire()
	loop.release()
	select {
	case <-forgot:
		t.Fatal("the reader was told to forget while a page was still open")
	case <-time.After(50 * time.Millisecond):
	}
	if !has() {
		t.Fatal("the observation was dropped while a page was still open")
	}
	loop.release()
	if has() {
		t.Fatal("the observation outlived the last page")
	}
	select {
	case <-forgot:
	case <-time.After(10 * time.Second):
		t.Fatal("the reader was not told to forget")
	}
	// A read that is still on its way when the last page goes is not kept.
	held = true
	loop.acquire()
	<-entered
	loop.release()
	close(leave)
	time.Sleep(100 * time.Millisecond)
	if has() {
		t.Fatal("a read that ended after the last page had gone was kept")
	}
	// The other observations hold no prompt text and stay as they were.
	windows := newSwarmWindowLoop(func(ctx context.Context) swarmWindowObservation {
		return swarmWindowObservation{ObservedAt: time.Now(), Status: "ok"}
	}, time.Hour, time.Hour)
	windows.acquire()
	windows.first(t.Context(), 10*time.Second)
	windows.release()
	if _, _, ok := windows.get(time.Now()); !ok {
		t.Fatal("the window observation was dropped with its last user")
	}
}

// --prompt-lines chooses between the reader of the clients' files and a
// stand-in that reads nothing.
func TestSwarmPromptLoopForTheFlag(t *testing.T) {
	bindings, _, _, _ := fixtureSwarmPromptClaude(t)
	off := swarmPromptLoopFor(false, bindings)
	if observed := off.read(t.Context()); observed.Status != "unavailable" || observed.Error != "no prompt reader is configured" || off.idle != nil || !off.forgets {
		t.Fatalf("prompt lines turned off: %+v", observed)
	}
	on := swarmPromptLoopFor(true, bindings)
	if observed := on.read(t.Context()); observed.Status != "ok" || observed.Error != "" || on.idle == nil || !on.forgets {
		t.Fatalf("prompt lines turned on: %+v", observed)
	}
	if observed := swarmPromptLoopFor(true, filepath.Join(bindings, "missing")).read(t.Context()); observed.Status != "unavailable" || observed.Error != "could not list Cairn bindings" {
		t.Fatalf("prompt lines turned on with no bindings: %+v", observed)
	}
}

// docs/swarm-view.md ("What a session was asked") states these numbers.
func TestSwarmPromptLimitsAreTheDocumentedOnes(t *testing.T) {
	if swarmPromptRunes != 240 || swarmPromptMaxTail != 4<<20 || swarmPromptAttempts != 3 || swarmPromptShort != 24 ||
		swarmPromptRest != 2*time.Second || swarmPromptScan != 2048 || swarmPromptHidden != "[hidden]" {
		t.Fatal("a documented limit of the prompt reader changed; change docs/swarm-view.md with it")
	}
}

// The lines that the history reader gives are searched for credentials and
// cut, the newest one and the earlier one. "Short" is measured on the line
// as it was typed, before anything is hidden.
func TestSwarmPromptHistoryLinesAreHiddenAndCut(t *testing.T) {
	join := func(parts ...string) string { return strings.Join(parts, "") }
	secret := join("sk", "-", strings.Repeat("Zq9", 12))
	long := "Rotate the key " + secret + " " + strings.Repeat("and check every service that holds a copy ", 8)
	for _, test := range []struct {
		name, newest, text string
		earlier            bool
	}{
		{"a short newest line", "pw=hunter22", "pw=[hidden]", true},
		{"a newest line that is short only after hiding", "use " + strings.Repeat("0a1b", 10), "use [hidden]", false},
	} {
		bindings, _, proc, home := fixtureSwarmPromptClaude(t)
		writeSwarmWindowFixture(t, filepath.Join(home, swarmPromptHistory),
			claudePromptRecord(t, swarmPromptClaudeNative, long, swarmPromptBase)+"\n"+
				claudePromptRecord(t, swarmPromptClaudeNative, test.newest, swarmPromptBase+1000)+"\n")
		observed := newPromptHistoryReader(bindings, proc)(t.Context())
		got := observed.Prompts["agent-claude"]
		data, _ := json.Marshal(observed)
		if got.Text != test.text || (got.Earlier != nil) != test.earlier || strings.Contains(string(data), "Zq9") || strings.Contains(string(data), "hunter") {
			t.Fatalf("%s: got %q, earlier %v", test.name, got.Text, got.Earlier != nil)
		}
		if earlier := got.Earlier; earlier != nil && (!strings.HasPrefix(earlier.Text, "Rotate the key [hidden] and check") || !earlier.More ||
			utf8.RuneCountInString(earlier.Text) > swarmPromptRunes || utf8.RuneCountInString(earlier.Text) < swarmPromptRunes-1) {
			t.Fatalf("%s: the earlier line is not hidden and cut: %d characters, more %v", test.name, utf8.RuneCountInString(earlier.Text), earlier.More)
		}
	}
	// A newest line that is longer than what is shown says so.
	bindings, _, proc, home := fixtureSwarmPromptClaude(t)
	writeSwarmWindowFixture(t, filepath.Join(home, swarmPromptHistory), claudePromptRecord(t, swarmPromptClaudeNative, long, swarmPromptBase)+"\n")
	if got := newPromptHistoryReader(bindings, proc)(t.Context()).Prompts["agent-claude"]; !got.More || utf8.RuneCountInString(got.Text) > swarmPromptRunes || strings.Contains(got.Text, "Zq9") {
		t.Fatalf("a long newest line: %d characters, more %v", utf8.RuneCountInString(got.Text), got.More)
	}
}
