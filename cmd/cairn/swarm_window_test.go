package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/halbritt/cairn/internal/lifecycle/transcript"
)

type swarmWindowCountingReader struct {
	io.ReaderAt
	reads *int
}

func (reader swarmWindowCountingReader) ReadAt(p []byte, offset int64) (int, error) {
	(*reader.reads)++
	return reader.ReaderAt.ReadAt(p, offset)
}

func TestSwarmWindowClaudeTailAndCache(t *testing.T) {
	root := t.TempDir()
	bindings, stateDir, proc := makeSwarmHerdrDirectories(t, root)
	home := filepath.Join(root, "claude")
	writeSwarmHerdrJSON(t, bindings, "claude", map[string]any{"harness": "claude", "config_home": home, "state_dir": stateDir})
	native := "f927312d-7aea-48c0-b691-2626839e5714"
	fixtureSwarmWindowSession(t, stateDir, proc, "claude", "agent-claude", native, root)
	path, err := transcript.ClaudeTranscriptPath(transcript.ClaudeConfig{ConfigHome: home},
		transcript.SessionState{NativeSessionID: native, Workspace: root})
	if err != nil {
		t.Fatal(err)
	}
	const marker = "PRIVATE_TRANSCRIPT_MARKER"
	compacted := `{"type":"system","subtype":"compact_boundary","timestamp":"2026-11-27T19:00:01Z"}`
	usage := fmt.Sprintf(`{"type":"assistant","timestamp":"2026-11-27T19:00:02Z","message":{"content":"%s%s","model":"claude-fable-5-2","usage":{"input_tokens":20000,"cache_read_input_tokens":870000,"cache_creation_input_tokens":10000}}}`, marker, strings.Repeat("x", swarmWindowBlock))
	truncated := `{"type":"assistant","message":{"content":"` + marker
	writeSwarmWindowFixture(t, path, strings.Join([]string{compacted, usage, truncated}, "\n"))
	opens, reads := 0, 0
	read := transcriptWindowReader(bindings, proc, swarmTranscriptAccess{
		open: func(root *os.Root, name string) (*os.File, error) {
			opens++
			return openSwarmTranscript(root, name)
		},
		stat: (*os.File).Stat,
		reader: func(file *os.File) io.ReaderAt {
			return swarmWindowCountingReader{file, &reads}
		},
	})

	observed := read(t.Context())
	got := observed.Windows["agent-claude"]
	if observed.Status != "ok" || observed.Sessions != 1 || len(observed.Unknown) != 0 ||
		got.UsedTokens != 900_000 || got.WindowTokens != 1_000_000 || !got.NearLimit ||
		got.WindowSource != swarmWindowSourceAssumed || got.WindowRule != swarmClaudeRuleNative ||
		got.Source != "claude transcript" || got.Model != "claude-fable-5-2" ||
		got.CompactionsPartial || got.Compactions != 1 || got.LastCompactionAt == nil || got.LastCompactionAt.Second() != 1 || got.MeasuredAt.Second() != 2 {
		t.Fatalf("unexpected observation: %+v", observed)
	}
	data, err := json.Marshal(observed)
	if err != nil || strings.Contains(string(data), marker) {
		t.Fatal("observation leaked transcript text or failed to marshal")
	}
	coldReads := reads
	warm := read(t.Context())
	if coldReads == 0 || opens != 2 || reads != coldReads || warm.Windows["agent-claude"].UsedTokens != got.UsedTokens {
		t.Fatalf("warm observation = %+v, opens = %d, reads = %d, cold reads = %d", warm, opens, reads, coldReads)
	}

	tail := `{"type":"assistant","timestamp":"2026-11-27T19:00:03Z","message":{"model":"new-unknown-model","usage":{"input_tokens":31}}}`
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("\n" + tail + "\n"); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	changed := read(t.Context()).Windows["agent-claude"]
	if opens != 3 || reads <= coldReads || changed.UsedTokens != 31 || changed.WindowTokens != 0 || changed.NearLimit || changed.Model != "new-unknown-model" ||
		changed.WindowSource != "" || changed.WindowRule != swarmClaudeRuleNone {
		t.Fatalf("changed read opens = %d and window = %+v", opens, changed)
	}
}

func TestSwarmWindowCodexAndUnknownHarness(t *testing.T) {
	root := t.TempDir()
	bindings, stateDir, proc := makeSwarmHerdrDirectories(t, root)
	home := filepath.Join(root, "codex")
	writeSwarmHerdrJSON(t, bindings, "codex", map[string]any{"harness": "codex", "config_home": home, "state_dir": stateDir})
	native := "33652c68-2f28-41b4-9335-3eb1bb311a91"
	ownerPID := fixtureSwarmWindowSession(t, stateDir, proc, "codex", "agent-codex", native, root)
	fixtureSwarmWindowSession(t, stateDir, proc, "hermes", "agent-hermes", "fixture-hermes", root)
	path := filepath.Join(home, "sessions", "2026", "11", "27", "rollout-fixture-"+native+".jsonl")
	writeSwarmWindowFixture(t, path, `{"type":"compacted","timestamp":"2026-11-27T19:00:00Z","payload":{"message":"PRIVATE_TRANSCRIPT_MARKER"}}
{"type":"turn_context","timestamp":"2026-11-27T19:00:01Z","payload":{"model":"gpt-test"}}
{"type":"event_msg","timestamp":"2026-11-27T19:00:02Z","payload":{"type":"token_count","info":{"model_context_window":1000,"last_token_usage":{"input_tokens":910,"cached_input_tokens":15,"output_tokens":10,"total_tokens":920},"total_token_usage":{"input_tokens":99999}}}}
{"type":"turn_context","timestamp":"2026-11-27T19:00:03Z","payload":{"model":"later-model"}}
`)
	fd := filepath.Join(proc, strconv.Itoa(ownerPID), "fd")
	if err := os.MkdirAll(fd, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path, filepath.Join(fd, "5")); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(root, "other-rollout")
	writeSwarmWindowFixture(t, other, "{}")
	replaceHeld := false
	read := transcriptWindowReader(bindings, proc, swarmTranscriptAccess{
		open: func(root *os.Root, name string) (*os.File, error) {
			if replaceHeld {
				// Simulate descriptor reuse after resolution and before the warm lookup.
				fdPath := filepath.Join(fd, "5")
				if err := os.Remove(fdPath); err != nil {
					return nil, err
				}
				if err := os.Symlink(other, fdPath); err != nil {
					return nil, err
				}
			}
			return openSwarmTranscript(root, name)
		},
		stat: (*os.File).Stat,
	})
	observation := read(t.Context())
	window := observation.Windows["agent-codex"]
	if observation.Status != "ok" || observation.Sessions != 2 || len(observation.Windows) != 1 ||
		observation.Unknown["agent-hermes"] == "" || window.UsedTokens != 910 || window.WindowTokens != 1000 || window.WindowSource != swarmWindowSourceSession ||
		window.Source != "codex rollout" || window.Model != "gpt-test" || !window.NearLimit ||
		window.Compactions != 1 || window.LastCompactionAt == nil || window.MeasuredAt.Second() != 2 {
		t.Fatalf("unexpected observation: %+v", observation)
	}
	data, err := json.Marshal(observation)
	if err != nil || strings.Contains(string(data), "PRIVATE_TRANSCRIPT_MARKER") {
		t.Fatal("observation leaked transcript text or failed to marshal")
	}
	replaceHeld = true
	warm := read(t.Context())
	if warm.Status != "ok" || len(warm.Windows) != 0 || warm.Unknown["agent-codex"] != "Codex process no longer holds the session rollout" {
		t.Fatalf("warm lookup accepted a different held descriptor: %+v", warm)
	}
}

func TestSwarmWindowWithNativeBridgeBinding(t *testing.T) {
	bindings, proc, path := fixtureClaudeWindowFile(t)
	writeSwarmWindowFixture(t, path, fixtureClaudeWindowUsage(321))
	root := t.TempDir()
	stateDir := filepath.Join(root, "state")
	if err := os.Mkdir(stateDir, 0700); err != nil {
		t.Fatal(err)
	}
	fixtureSwarmWindowSession(t, stateDir, proc, "hermes", "agent-hermes", hermesFixtureNative, root)
	writeSwarmHerdrJSON(t, bindings, "bridge", map[string]any{
		"harness": "hermes", "state_dir": stateDir, "hermes_home": root,
		"native_delivery": true, "idle_wakeup": true,
	})
	store := hermesStore(t, 4096, 0, hermesFixtureSQL, []hermesSession{hermesRow(hermesFixtureNative)})
	writeSwarmWindowFixture(t, filepath.Join(root, "state.db"), string(store))

	got := newTranscriptWindowReader(bindings, proc)(t.Context())
	if got.Status != "ok" || got.Sessions != 2 ||
		got.Windows["agent-claude"].UsedTokens != 321 || got.Windows["agent-hermes"].UsedTokens != 150_000 {
		t.Fatalf("expected both context windows, got %+v", got)
	}
}

func TestSwarmWindowRefusesReplacedCodexRollout(t *testing.T) {
	root := t.TempDir()
	bindings, stateDir, proc := makeSwarmHerdrDirectories(t, root)
	home := filepath.Join(root, "codex")
	writeSwarmHerdrJSON(t, bindings, "codex", map[string]any{"harness": "codex", "config_home": home, "state_dir": stateDir})
	native := "33652c68-2f28-41b4-9335-3eb1bb311a91"
	pid := fixtureSwarmWindowSession(t, stateDir, proc, "codex", "agent-codex", native, root)
	path := filepath.Join(home, "sessions", "rollout-fixture-"+native+".jsonl")
	const usage = `{"type":"event_msg","timestamp":"2026-11-27T19:00:02Z","payload":{"type":"token_count","info":{"model_context_window":1000,"last_token_usage":{"input_tokens":%d}}}}`
	writeSwarmWindowFixture(t, path, fmt.Sprintf(usage, 100))
	held := filepath.Join(root, "held-inode")
	if err := os.Link(path, held); err != nil {
		t.Fatal(err)
	}
	fd := filepath.Join(proc, strconv.Itoa(pid), "fd", "5")
	if err := os.MkdirAll(filepath.Dir(fd), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path, fd); err != nil {
		t.Fatal(err)
	}
	scan, err := swarmHerdrSessions(t.Context(), bindings, proc)
	if err != nil || len(scan.sessions) != 1 {
		t.Fatalf("scan = %+v, error = %v", scan, err)
	}
	resolver := transcript.NewReader(transcript.NewCoordinationProfile("/", os.Getenv, os.LookupEnv))
	resolver.ProcRoot, resolver.Alive = proc, scan.client.ProcessAlive
	file, reason := findSwarmWindowFile(resolver, scan.sessions[0])
	if reason != "" {
		t.Fatalf("rollout resolution failed: %s", reason)
	}

	replacement := filepath.Join(root, "replacement")
	writeSwarmWindowFixture(t, replacement, fmt.Sprintf(usage, 900))
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	// A real /proc fd still names the original inode after its path is replaced.
	if err := os.Remove(fd); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(held, fd); err != nil {
		t.Fatal(err)
	}
	opens := 0
	got := file.measure(t.Context(), swarmTranscriptAccess{
		open: func(root *os.Root, name string) (*os.File, error) {
			opens++
			return openSwarmTranscript(root, name)
		},
		stat: (*os.File).Stat,
	}, nil, make(map[swarmTranscriptStamp]cachedSwarmWindow))
	if got.reason != "Codex process no longer holds the session rollout" || !got.window.MeasuredAt.IsZero() || opens != 1 {
		t.Fatalf("replacement rollout was usable: %+v, opens = %d", got, opens)
	}
}

func TestSwarmWindowRefusesEscapedTranscript(t *testing.T) {
	root := t.TempDir()
	bindings, stateDir, proc := makeSwarmHerdrDirectories(t, root)
	home := filepath.Join(root, "claude")
	if err := os.Mkdir(home, 0700); err != nil {
		t.Fatal(err)
	}
	writeSwarmHerdrJSON(t, bindings, "claude", map[string]any{"harness": "claude", "config_home": home, "state_dir": stateDir})
	native := "f927312d-7aea-48c0-b691-2626839e5714"
	fixtureSwarmWindowSession(t, stateDir, proc, "claude", "agent-claude", native, root)
	outside := filepath.Join(home, "outside")
	slug, err := transcript.ClaudeProjectSlug(root)
	if err != nil {
		t.Fatal(err)
	}
	writeSwarmWindowFixture(t, filepath.Join(outside, slug, native+".jsonl"), `{"type":"assistant","timestamp":"2026-11-27T19:00:02Z","message":{"model":"model","usage":{"input_tokens":900}}}`)
	projects := filepath.Join(home, "projects")
	if err := os.Mkdir(projects, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..", "outside", slug), filepath.Join(projects, slug)); err != nil {
		t.Fatal(err)
	}
	opens := 0
	read := transcriptWindowReader(bindings, proc, swarmTranscriptAccess{
		open: func(root *os.Root, name string) (*os.File, error) {
			opens++
			return openSwarmTranscript(root, name)
		},
		stat: (*os.File).Stat,
	})
	observation := read(t.Context())
	if observation.Status != "ok" || observation.Unknown["agent-claude"] == "" || len(observation.Windows) != 0 || opens != 0 {
		t.Fatalf("out-of-root transcript was usable: %+v, opens=%d", observation, opens)
	}
}

func TestSwarmWindowRefusesClaudeTranscriptSymlink(t *testing.T) {
	bindings, proc, path := fixtureClaudeWindowFile(t)
	target := filepath.Join(t.TempDir(), "outside-transcript")
	writeSwarmWindowFixture(t, target, fixtureClaudeWindowUsage(321))
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	got := newTranscriptWindowReader(bindings, proc)(t.Context())
	if got.Status != "ok" || len(got.Windows) != 0 || got.Unknown["agent-claude"] != "Session transcript could not be opened read-only" {
		t.Fatalf("symlink transcript was usable: %+v", got)
	}
}

// os.Root follows a link whose target is inside the root.
func TestSwarmWindowRefusesClaudeTranscriptLinkInsideProjects(t *testing.T) {
	bindings, proc, path := fixtureClaudeWindowFile(t)
	writeSwarmWindowFixture(t, filepath.Join(filepath.Dir(path), "another.jsonl"), fixtureClaudeWindowUsage(321))
	if err := os.Symlink("another.jsonl", path); err != nil {
		t.Fatal(err)
	}
	got := newTranscriptWindowReader(bindings, proc)(t.Context())
	if got.Status != "ok" || len(got.Windows) != 0 || got.Unknown["agent-claude"] != "Session transcript could not be opened read-only" {
		t.Fatalf("transcript of another session was read through a link: %+v", got)
	}
}

type swarmFileInfoWithOwner struct {
	os.FileInfo
	stat syscall.Stat_t
}

func (f swarmFileInfoWithOwner) Sys() any { return &f.stat }

func TestSwarmWindowChecksClaudeOwnerOnOpenedDescriptor(t *testing.T) {
	bindings, proc, path := fixtureClaudeWindowFile(t)
	writeSwarmWindowFixture(t, path, fixtureClaudeWindowUsage(321))
	stats := 0
	read := transcriptWindowReader(bindings, proc, swarmTranscriptAccess{
		open: openSwarmTranscript,
		stat: func(file *os.File) (os.FileInfo, error) {
			stats++
			info, err := file.Stat()
			if err != nil {
				return nil, err
			}
			altered := *info.Sys().(*syscall.Stat_t)
			altered.Uid++
			return swarmFileInfoWithOwner{info, altered}, nil
		},
	})
	got := read(t.Context())
	if got.Status != "ok" || len(got.Windows) != 0 || got.Unknown["agent-claude"] != "Session transcript is not owned by this user" || stats != 1 {
		t.Fatalf("foreign-owned transcript was usable: %+v, stats = %d", got, stats)
	}
}

func TestSwarmWindowCacheMissOnInodeReplacement(t *testing.T) {
	bindings, proc, path := fixtureClaudeWindowFile(t)
	writeSwarmWindowFixture(t, path, fixtureClaudeWindowUsage(111))
	read := newTranscriptWindowReader(bindings, proc)
	first := read(t.Context())
	if first.Windows["agent-claude"].UsedTokens != 111 {
		t.Fatalf("initial reading: %+v", first)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	replacement := filepath.Join(filepath.Dir(path), "replacement")
	writeSwarmWindowFixture(t, replacement, fixtureClaudeWindowUsage(222))
	if err := os.Chtimes(replacement, before.ModTime(), before.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(path)
	if err != nil || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) || os.SameFile(before, after) {
		t.Fatalf("invalid replacement fixture: before = %v, after = %v, error = %v", before, after, err)
	}
	second := read(t.Context())
	if second.Status != "ok" || second.Windows["agent-claude"].UsedTokens != 222 {
		t.Fatalf("cache served the original inode: %+v", second)
	}
}

func TestSwarmWindowCacheRequiresSuccessfulOpen(t *testing.T) {
	bindings, proc, path := fixtureClaudeWindowFile(t)
	writeSwarmWindowFixture(t, path, fixtureClaudeWindowUsage(111))
	denyOpen := false
	read := transcriptWindowReader(bindings, proc, swarmTranscriptAccess{
		open: func(root *os.Root, name string) (*os.File, error) {
			if denyOpen {
				return nil, os.ErrPermission
			}
			return openSwarmTranscript(root, name)
		},
		stat: (*os.File).Stat,
	})
	if first := read(t.Context()); first.Windows["agent-claude"].UsedTokens != 111 {
		t.Fatalf("initial reading: %+v", first)
	}
	denyOpen = true
	got := read(t.Context())
	if got.Status != "ok" || len(got.Windows) != 0 || got.Unknown["agent-claude"] != "Session transcript could not be opened read-only" {
		t.Fatalf("cache served a transcript whose open failed: %+v", got)
	}
}

func TestSwarmWindowCacheDeniesUnreadableTranscript(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can open a mode 000 file")
	}
	bindings, proc, path := fixtureClaudeWindowFile(t)
	writeSwarmWindowFixture(t, path, fixtureClaudeWindowUsage(111))
	read := newTranscriptWindowReader(bindings, proc)
	if first := read(t.Context()); first.Windows["agent-claude"].UsedTokens != 111 {
		t.Fatalf("initial reading: %+v", first)
	}
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	got := read(t.Context())
	if got.Status != "ok" || len(got.Windows) != 0 || got.Unknown["agent-claude"] != "Session transcript could not be opened read-only" {
		t.Fatalf("mode 000 transcript was usable: %+v", got)
	}
}

func TestSwarmWindowCacheMissOnChangeTime(t *testing.T) {
	bindings, proc, path := fixtureClaudeWindowFile(t)
	writeSwarmWindowFixture(t, path, fixtureClaudeWindowUsage(111))
	read := newTranscriptWindowReader(bindings, proc)
	if first := read(t.Context()); first.Windows["agent-claude"].UsedTokens != 111 {
		t.Fatalf("initial reading: %+v", first)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	writeSwarmWindowFixture(t, path, fixtureClaudeWindowUsage(222))
	if err := os.Chtimes(path, before.ModTime(), before.ModTime()); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(path)
	if err != nil || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) || !os.SameFile(before, after) {
		t.Fatalf("invalid rewrite fixture: before = %v, after = %v, error = %v", before, after, err)
	}
	got := read(t.Context())
	if got.Status != "ok" || got.Windows["agent-claude"].UsedTokens != 222 {
		t.Fatalf("cache served the measurement from before the rewrite: %+v", got)
	}
}

func TestSwarmWindowTailReadLimit(t *testing.T) {
	ctx := context.Background()
	line := `{"type":"assistant","timestamp":"2026-11-27T19:00:02Z","message":{"model":"model","usage":{"input_tokens":61}}}` + "\n"
	padding := strings.Repeat("{\"content\":\""+strings.Repeat("x", swarmWindowBlock-1)+"\"}\n", swarmWindowMaxTail/swarmWindowBlock+1)
	parsed, err := readSwarmWindowTail(ctx, strings.NewReader(line+padding), int64(len(line)+len(padding)), "claude")
	if err != nil || !parsed.CompactionsPartial || !parsed.MeasuredAt.Equal(time.Time{}) {
		t.Fatalf("read beyond tail limit: %+v, %v", parsed, err)
	}
}

func TestSwarmWindowLastCompactionTimeUnknown(t *testing.T) {
	// A timestamp on the earlier of two markers cannot date the later one.
	lines := `{"type":"compacted","timestamp":"2026-11-27T19:00:00Z"}
{"type":"compacted"}
`
	window, err := readSwarmWindowTail(t.Context(), strings.NewReader(lines), int64(len(lines)), "codex")
	if err != nil || window.Compactions != 2 || window.LastCompactionAt != nil {
		t.Fatalf("compaction history = %+v, error = %v", window, err)
	}
}

// swarmWindowFailingReader stands for a reader with a defect: it panics while
// a transcript is read.
type swarmWindowFailingReader struct {
	file  io.ReaderAt
	value func() any // nil reads normally
}

func (reader swarmWindowFailingReader) ReadAt(p []byte, offset int64) (int, error) {
	if reader.value != nil {
		panic(reader.value())
	}
	return reader.file.ReadAt(p, offset)
}

func TestSwarmWindowContainsAReaderDefect(t *testing.T) {
	root := t.TempDir()
	bindings, stateDir, proc := makeSwarmHerdrDirectories(t, root)
	home := filepath.Join(root, "claude")
	writeSwarmHerdrJSON(t, bindings, "claude", map[string]any{"harness": "claude", "config_home": home, "state_dir": stateDir})
	writeSwarmHerdrJSON(t, bindings, "hermes", map[string]any{"harness": "hermes", "state_dir": stateDir})
	native := "f927312d-7aea-48c0-b691-2626839e5714"
	fixtureSwarmWindowSession(t, stateDir, proc, "claude", "agent-claude", native, root)
	fixtureSwarmWindowSession(t, stateDir, proc, "hermes", "agent-hermes", "hermes-session", root)
	path, err := transcript.ClaudeTranscriptPath(transcript.ClaudeConfig{ConfigHome: home},
		transcript.SessionState{NativeSessionID: native, Workspace: root})
	if err != nil {
		t.Fatal(err)
	}
	writeSwarmWindowFixture(t, path, fixtureClaudeWindowUsage(123456))
	const marker = "PRIVATE_TRANSCRIPT_MARKER"
	var value func() any
	read := transcriptWindowReader(bindings, proc, swarmTranscriptAccess{
		open: openSwarmTranscript, stat: (*os.File).Stat,
		reader: func(file *os.File) io.ReaderAt { return swarmWindowFailingReader{file, value} },
	})

	// A fault of the Go runtime is named: it holds numbers, not content.
	value = func() any {
		var short []byte
		index := 5
		defer func() { panic(recover()) }()
		return short[index]
	}
	observed := read(t.Context())
	reason := observed.Unknown["agent-claude"]
	if observed.Status != "ok" || observed.Sessions != 2 || len(observed.Windows) != 0 ||
		!strings.HasPrefix(reason, swarmWindowReaderFailed+" (") || !strings.Contains(reason, "index out of range [5] with length 0") {
		t.Fatalf("a runtime fault in one reader was not contained and named: %+v", observed)
	}
	// The session after the failed one is still read.
	if other := observed.Unknown["agent-hermes"]; other == "" || strings.HasPrefix(other, swarmWindowReaderFailed) {
		t.Fatalf("the other session was not read after the fault: %+v", observed.Unknown)
	}

	// Any other panic value stays unread: it could hold transcript text.
	value = func() any { return fmt.Errorf("failed near %s", marker) }
	observed = read(t.Context())
	if observed.Status != "ok" || observed.Unknown["agent-claude"] != swarmWindowReaderFailed {
		t.Fatalf("a panic value was not replaced by the fixed reason: %+v", observed)
	}
	if encoded, err := json.Marshal(observed); err != nil || strings.Contains(string(encoded), marker) {
		t.Fatalf("a panic value reached the observation: %s %v", encoded, err)
	}

	// The reader works again when the defect is gone.
	value = nil
	observed = read(t.Context())
	if got := observed.Windows["agent-claude"]; observed.Status != "ok" || got.UsedTokens != 123456 || observed.Unknown["agent-claude"] != "" {
		t.Fatalf("the reader did not recover after the defect: %+v", observed)
	}
}

func fixtureSwarmWindowSession(t *testing.T, stateDir, proc, harness, agent, native, workspace string) int {
	t.Helper()
	pid := 110
	if harness == "hermes" {
		pid++
	}
	process := writeSwarmPaneProcess(t, proc, pid, "")
	writeSwarmHerdrJSON(t, stateDir, agent, map[string]any{
		"workspace": workspace, "process": process,
		"agent": map[string]any{"agent_id": agent, "native_session_id": native, "metadata": map[string]string{"harness": harness}},
	})
	return pid
}

func fixtureClaudeWindowFile(t *testing.T) (bindings, proc, path string) {
	t.Helper()
	root := t.TempDir()
	bindings, stateDir, proc := makeSwarmHerdrDirectories(t, root)
	home := filepath.Join(root, "claude")
	writeSwarmHerdrJSON(t, bindings, "claude", map[string]any{"harness": "claude", "config_home": home, "state_dir": stateDir})
	native := "f927312d-7aea-48c0-b691-2626839e5714"
	fixtureSwarmWindowSession(t, stateDir, proc, "claude", "agent-claude", native, root)
	path, err := transcript.ClaudeTranscriptPath(transcript.ClaudeConfig{ConfigHome: home},
		transcript.SessionState{NativeSessionID: native, Workspace: root})
	if err != nil {
		t.Fatal(err)
	}
	return bindings, proc, path
}

func fixtureClaudeWindowUsage(input int) string {
	return fmt.Sprintf(`{"type":"assistant","timestamp":"2026-11-27T19:00:02Z","message":{"model":"model","usage":{"input_tokens":%d}}}`, input)
}

func writeSwarmWindowFixture(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
}

// TestSwarmWindowClaudeWindowSource covers the stated rules that give the
// window of a Claude session. The reader reads no process, environment or
// settings for it.
func TestSwarmWindowClaudeWindowSource(t *testing.T) {
	type want struct {
		window int64
		source string
		rule   string
		near   bool
	}
	for _, scenario := range []struct {
		name  string
		model string
		used  int64
		want  want
	}{
		// Models that the build names nowhere.
		{"an unnamed id has no window", "invented-model-7", 190_000, want{0, "", swarmClaudeRuleNone, false}},
		{"a new id of a documented family", "claude-opus-6-1", 950_000, want{1_000_000, swarmWindowSourceAssumed, swarmClaudeRuleNative, true}},
		{"a dated id of a documented family", "claude-sonnet-5-20270101", 100_000, want{1_000_000, swarmWindowSourceAssumed, swarmClaudeRuleNative, false}},
		{"Fable at any version", "claude-fable-7", 100_000, want{1_000_000, swarmWindowSourceAssumed, swarmClaudeRuleNative, false}},
		{"a family before its 1M version", "claude-haiku-5-4", 100_000, want{0, "", swarmClaudeRuleNone, false}},
		// A listed id with a smaller window than the API maximum.
		{"Opus 4.6 at 200K", "claude-opus-4-6", 185_000, want{200_000, swarmWindowSourceAssumed, swarmClaudeRuleSmall, true}},
		{"Sonnet 4.6 at 200K", "claude-sonnet-4-6", 100_000, want{200_000, swarmWindowSourceAssumed, swarmClaudeRuleSmall, false}},
		{"Opus 4.6 filled past 200K", "claude-opus-4-6", 300_000, want{1_000_000, swarmWindowSourceAssumed, swarmClaudeRuleFilled, false}},
		{"a fill above the window of a rule", "claude-opus-4-5-20251101", 250_000,
			want{0, "", "The fill is above the 200000-token window of this rule, so it does not hold: " + swarmClaudeRuleOlder, false}},
		// The cases that exist today.
		{"Opus 5.5", "claude-opus-5-5", 900_000, want{1_000_000, swarmWindowSourceAssumed, swarmClaudeRuleNative, true}},
		{"Fable 5.2", "claude-fable-5-2", 100_000, want{1_000_000, swarmWindowSourceAssumed, swarmClaudeRuleNative, false}},
		{"Haiku 5.5", "claude-haiku-5-5", 100_000, want{1_000_000, swarmWindowSourceAssumed, swarmClaudeRuleNative, false}},
		{"Opus 4.5", "claude-opus-4-5-20251101", 185_000, want{200_000, swarmWindowSourceAssumed, swarmClaudeRuleOlder, true}},
		{"Haiku 4.5", "claude-haiku-4-5-20251001", 100_000, want{200_000, swarmWindowSourceAssumed, swarmClaudeRuleOlder, false}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			bindings, proc, path := fixtureClaudeWindowFile(t)
			writeSwarmWindowFixture(t, path, fmt.Sprintf(`{"type":"assistant","timestamp":"2026-12-18T09:00:00Z","message":{"model":%q,"usage":{"input_tokens":%d}}}`+"\n", scenario.model, scenario.used))
			observed := newTranscriptWindowReader(bindings, proc)(t.Context())
			got, ok := observed.Windows["agent-claude"]
			if !ok || got.UsedTokens != scenario.used || got.WindowTokens != scenario.want.window || got.WindowSource != scenario.want.source ||
				got.WindowRule != scenario.want.rule || got.NearLimit != scenario.want.near {
				t.Fatalf("window = %+v (unknown %q), want %+v", got, observed.Unknown["agent-claude"], scenario.want)
			}
		})
	}
}

// The model and the window of a Claude reading come from its newest usage
// record alone. A size that the record gives, as Claude Code gives a status
// line in context_window.context_window_size, is the session's own and wins
// over every rule. No Claude Code transcript records that size today.
func TestSwarmWindowClaudeRecordedWindowAndModel(t *testing.T) {
	usage := func(second int, model string, used int64, window string) string {
		record := fmt.Sprintf(`{"type":"assistant","timestamp":"2026-12-18T09:00:%02dZ","message":{%s"usage":{"input_tokens":%d}}`, second, model, used)
		if window != "" {
			record += `,"context_window":{"context_window_size":` + window + `}`
		}
		return record + "}"
	}
	named := func(model string) string { return fmt.Sprintf(`"model":%q,`, model) }
	type want struct {
		model  string
		window int64
		source string
		rule   string
		near   bool
	}
	for _, scenario := range []struct {
		name    string
		records []string
		want    want
	}{
		{"an invalid model after a valid one", []string{usage(1, named("claude-fable-5-2"), 100, "200000"), usage(2, named("not a model id"), 950_000, "")},
			want{"", 0, "", swarmClaudeRuleNoID, false}},
		{"no model after a valid one", []string{usage(1, named("claude-fable-5-2"), 100, ""), usage(2, "", 950_000, "")},
			want{"", 0, "", swarmClaudeRuleNoID, false}},
		{"an unnamed id with a recorded size", []string{usage(1, named("invented-model-7"), 280_000, "300000")},
			want{"invented-model-7", 300_000, swarmWindowSourceSession, "", true}},
		{"a listed id with a smaller recorded size", []string{usage(1, named("claude-fable-5-2"), 190_000, "200000")},
			want{"claude-fable-5-2", 200_000, swarmWindowSourceSession, "", true}},
		{"a recorded size below the fill", []string{usage(1, named("claude-opus-4-6"), 250_000, "200000")},
			want{"claude-opus-4-6", 200_000, swarmWindowSourceSession, "", true}},
		{"a size on an earlier record only", []string{usage(1, named("invented-model-7"), 100, "300000"), usage(2, named("invented-model-7"), 280_000, "")},
			want{"invented-model-7", 0, "", swarmClaudeRuleNone, false}},
		{"a size of zero", []string{usage(1, named("claude-fable-5-2"), 100, "0")}, want{"claude-fable-5-2", 1_000_000, swarmWindowSourceAssumed, swarmClaudeRuleNative, false}},
		{"a negative size", []string{usage(1, named("claude-fable-5-2"), 100, "-5")}, want{"claude-fable-5-2", 1_000_000, swarmWindowSourceAssumed, swarmClaudeRuleNative, false}},
		{"a size above 32 bits", []string{usage(1, named("claude-fable-5-2"), 100, "2147483648")}, want{"claude-fable-5-2", 1_000_000, swarmWindowSourceAssumed, swarmClaudeRuleNative, false}},
		{"a size as text", []string{usage(1, named("claude-fable-5-2"), 100, `"200000"`)}, want{"claude-fable-5-2", 1_000_000, swarmWindowSourceAssumed, swarmClaudeRuleNative, false}},
		{"a size with a fraction", []string{usage(1, named("claude-fable-5-2"), 100, "200000.5")}, want{"claude-fable-5-2", 1_000_000, swarmWindowSourceAssumed, swarmClaudeRuleNative, false}},
		{"a null size", []string{usage(1, named("claude-fable-5-2"), 100, "null")}, want{"claude-fable-5-2", 1_000_000, swarmWindowSourceAssumed, swarmClaudeRuleNative, false}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			bindings, proc, path := fixtureClaudeWindowFile(t)
			writeSwarmWindowFixture(t, path, strings.Join(scenario.records, "\n")+"\n")
			observed := newTranscriptWindowReader(bindings, proc)(t.Context())
			got, ok := observed.Windows["agent-claude"]
			if !ok || got.Model != scenario.want.model || got.WindowTokens != scenario.want.window || got.WindowSource != scenario.want.source ||
				got.WindowRule != scenario.want.rule || got.NearLimit != scenario.want.near {
				t.Fatalf("window = %+v (unknown %q), want %+v", got, observed.Unknown["agent-claude"], scenario.want)
			}
		})
	}
}
