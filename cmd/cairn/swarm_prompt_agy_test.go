package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// Every conversation in these tests is invented, as in
// swarm_window_agy_test.go, whose store builder they use.
const (
	agyStartSender = "5e0c7a31-2b4d-4f6a-8c9e-0a1b2c3d4e5f"
	agyStartOther  = "6f1d8b42-3c5e-4a7b-9d0f-1b2c3d4e5f60"
)

// The step types and field numbers in these fixtures are those of the
// client's schema, written out. Taken from the reader's constants they would
// follow a wrong number there.
//
// agyStepPayload is a step message: its type, status and metadata, and the
// one member that holds the step of that type.
func agyStepPayload(kind, member int, body ...[]byte) []byte {
	return bytes.Join([][]byte{agyNumber(1, uint64(kind)), agyNumber(4, 3), agyBytes(5, agyText(200)), agyBytes(member, body...)}, nil)
}

// agyAgentMessage is an AgentMessage from a sender to the fixture conversation.
func agyAgentMessage(sender, content string) []byte {
	return bytes.Join([][]byte{
		agyBytes(1, []byte("invented-message-id")), agyBytes(2, []byte(agyFixtureNative)), agyBytes(3, []byte(sender)), agyBytes(4, []byte(content)),
		agyNumber(5, 1), agyBytes(6, agyNumber(1, 1795939200)), agyBytes(9, agyText(700)), agyNumber(11, 1),
	}, nil)
}

// agySystemMessage is a CortexStepSystemMessage. Text of preface bytes, and
// render information of half as many, stand before its agent message.
func agySystemMessage(preface int, event string, agent []byte) []byte {
	message := [][]byte{agyBytes(1, agyText(preface)), agyBytes(2, agyBytes(1, agyText(preface/2))), agyBytes(3, []byte(event))}
	if agent != nil {
		message = append(message, agyBytes(4, agent))
	}
	return bytes.Join(append(message, agyBytes(5, agyBytes(1, []byte("key")), agyBytes(2, agyText(40)))), nil)
}

// The steps that a conversation begins with.
func agyPrefaceStep(second int) agyStep {
	return agyStep{kind: 90, created: agyTime(second), message: agyStepPayload(90, 103, agyBytes(1, agyText(200)))}
}

func agyHookStep(second int) agyStep {
	return agyStep{kind: 101, created: agyTime(second),
		message: agyStepPayload(101, 114, agySystemMessage(100, "hook_json_PreInvocation", nil))}
}

func agyTypedStep(second int) agyStep {
	return agyStep{kind: 14, created: agyTime(second), message: agyStepPayload(14, 19, agyBytes(1, agyText(80)))}
}

func agyMessageStep(second, preface int, sender, content string) agyStep {
	return agyStep{kind: 101, created: agyTime(second),
		message: agyStepPayload(101, 114, agySystemMessage(preface, "agent_message", agyAgentMessage(sender, content)))}
}

// agyStartReader reads the start of one fixture store the way a server does:
// again and again, with what it kept from the reading before.
type agyStartReader struct {
	file    swarmWindowFile
	path    string
	access  swarmTranscriptAccess
	cache   map[swarmTranscriptStamp]cachedSwarmAgyStart
	reads   int
	fetched int64
	parts   []byte
}

func newAgyStartReader(t *testing.T) *agyStartReader {
	t.Helper()
	home := filepath.Join(t.TempDir(), "antigravity-cli")
	reader := &agyStartReader{
		file: swarmWindowFile{home: home, directory: "conversations", relative: agyFixtureNative + ".db", harness: swarmHarnessAgy},
		path: filepath.Join(home, "conversations", agyFixtureNative+".db"),
	}
	if err := os.MkdirAll(filepath.Dir(reader.path), 0700); err != nil {
		t.Fatal(err)
	}
	reader.access = swarmTranscriptAccess{
		open: openSwarmTranscript, stat: (*os.File).Stat,
		reader: func(file *os.File) io.ReaderAt {
			return agyCountingReader{file, &reader.reads, &reader.fetched, &reader.parts}
		},
	}
	return reader
}

func (reader *agyStartReader) write(t *testing.T, store agyStore) {
	t.Helper()
	if store.pageSize == 0 {
		store.pageSize = 4096
	}
	writeSwarmWindowFixture(t, reader.path, string(store.build(t)))
}

func (reader *agyStartReader) read(ctx context.Context) (swarmAgyStart, bool, string) {
	next := make(map[swarmTranscriptStamp]cachedSwarmAgyStart)
	start, found, reason := reader.file.startAgy(ctx, reader.access, reader.cache, next)
	reader.cache = next
	return start, found, reason
}

func TestSwarmPromptAgyStartRows(t *testing.T) {
	first := swarmAgyStart{Sender: agyStartSender, Line: "invented task for the fixture", More: true}
	message := func(second int) agyStep {
		return agyMessageStep(second, 300, agyStartSender, "invented task for the fixture\nwith a second line")
	}
	other := agyMessageStep(9, 300, agyStartOther, "another invented message")
	misplaced := agyStep{kind: 90, created: agyTime(0), message: agyStepPayload(90, 114, agySystemMessage(50, "agent_message", agyAgentMessage(agyStartOther, "another invented message")))}
	for _, scenario := range []struct {
		name  string
		steps []agyStep
		at    int // the second of the step with the start; -1 for a conversation without one
	}{
		{"after a step of the client's own", []agyStep{agyPrefaceStep(0), message(1)}, 1},
		{"after a system message of a hook", []agyStep{agyHookStep(0), message(1)}, 1},
		{"in the first row", []agyStep{message(0), agyTypedStep(1)}, 0},
		{"in the fourth row", []agyStep{agyPrefaceStep(0), agyHookStep(1), agyPrefaceStep(2), message(3)}, 3},
		{"in the fifth row", []agyStep{agyPrefaceStep(0), agyHookStep(1), agyPrefaceStep(2), agyPrefaceStep(3), message(4)}, -1},
		{"before another agent message", []agyStep{agyPrefaceStep(0), message(1), other}, 1},
		{"after a system message on a step of another type", []agyStep{misplaced, message(1)}, 1},
		{"after a system-message step without a payload", []agyStep{{kind: 101, created: agyTime(0), absent: true}, message(1)}, 1},
		{"a user typed first", []agyStep{agyTypedStep(0), message(1)}, -1},
		{"a user typed before the agent message", []agyStep{agyPrefaceStep(0), agyTypedStep(1), message(2)}, -1},
		{"no row", nil, -1},
		{"only a step of the client's own", []agyStep{agyPrefaceStep(0)}, -1},
		{"only system messages of hooks", []agyStep{agyHookStep(0), agyHookStep(1), agyHookStep(2), agyHookStep(3)}, -1},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			reader := newAgyStartReader(t)
			reader.write(t, agyStore{steps: scenario.steps})
			got, found, reason := reader.read(t.Context())
			want := swarmAgyStart{}
			if scenario.at >= 0 {
				want = first
				want.At = agyTime(scenario.at)
			}
			if reason != "" || found != (scenario.at >= 0) || got.Sender != want.Sender || got.Line != want.Line || got.More != want.More || !got.At.Equal(want.At) {
				t.Fatalf("start = %+v, found = %v, reason = %q, want %+v", got, found, reason, want)
			}
		})
	}
}

func TestSwarmPromptAgyFirstLine(t *testing.T) {
	// The page shows this much of a first line and no more.
	if swarmAgyStartLine != 1024 || swarmAgyStartRows != 4 {
		t.Fatalf("a start holds %d bytes of a line from the first %d rows", swarmAgyStartLine, swarmAgyStartRows)
	}
	text := func(size int) string { return strings.Repeat("invented ", size/9+1)[:size] }
	for _, scenario := range []struct {
		name, content string
		line          int // bytes that are the line, after the blank start of the content
		more          bool
	}{
		{"one line", "invented task", 13, false},
		{"two lines", "invented task\nand more", 13, true},
		{"a line that ends in a carriage return and a line feed", "invented task\r\nand more", 13, true},
		{"a line break at the end", "invented task\n", 13, true},
		{"a line break at the start", "\ninvented task", 13, false},
		{"empty lines and white space at the start", "\n \r\n\tinvented task\nand more", 13, true},
		{"nothing but line breaks", "\n\r\n", 0, false},
		{"a line break before a line that goes past the cut", "\n" + text(swarmAgyStartLine), swarmAgyStartLine - 1, true},
		{"blank bytes before a line whose last character the cut divides", "\n\n\n" + text(swarmAgyStartLine-5) + "€", swarmAgyStartLine - 5, true},
		{"no content", "", 0, false},
		{"a line of the longest length", text(swarmAgyStartLine), swarmAgyStartLine, false},
		{"a line one byte longer", text(swarmAgyStartLine + 1), swarmAgyStartLine, true},
		{"a line break just past the longest length", text(swarmAgyStartLine) + "\nand more", swarmAgyStartLine, true},
		{"a line break as the last byte inside", text(swarmAgyStartLine-1) + "\nand more", swarmAgyStartLine - 1, true},
		{"three bytes of one character over the cut, one inside", text(swarmAgyStartLine-1) + "€ and more", swarmAgyStartLine - 1, true},
		{"three bytes of one character over the cut, two inside", text(swarmAgyStartLine-2) + "€ and more", swarmAgyStartLine - 2, true},
		{"a character that ends at the cut", text(swarmAgyStartLine-3) + "€ and more", swarmAgyStartLine, true},
		{"four bytes of one character over the cut, three inside", text(swarmAgyStartLine-3) + "𝄞 and more", swarmAgyStartLine - 3, true},
		{"a character that ends the content at the longest length", text(swarmAgyStartLine-3) + "€", swarmAgyStartLine, false},
		{"a byte at the cut that begins no character", text(swarmAgyStartLine-1) + "\x80 and more", swarmAgyStartLine, true},
		{"short content that ends inside a character", "invented task \xe2\x82", 16, false},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			reader := newAgyStartReader(t)
			reader.write(t, agyStore{steps: []agyStep{agyPrefaceStep(0), agyMessageStep(1, 300, agyStartSender, scenario.content)}})
			got, found, reason := reader.read(t.Context())
			// A message can begin with empty lines; the line is the first one with something in it.
			if reason != "" || !found || got.Line != strings.TrimLeft(scenario.content, "\n\r \t")[:scenario.line] || got.More != scenario.more || got.Sender != agyStartSender {
				t.Fatalf("line of %d bytes, more = %v, found = %v, reason = %q; want %d bytes, more = %v", len(got.Line), got.More, found, reason, scenario.line, scenario.more)
			}
		})
	}
}

func TestSwarmPromptAgySender(t *testing.T) {
	cost := func(t *testing.T, sender string) (swarmAgyStart, int64) {
		t.Helper()
		reader := newAgyStartReader(t)
		reader.write(t, agyStore{steps: []agyStep{agyPrefaceStep(0), agyMessageStep(1, 9000, sender, "invented task")}})
		got, found, reason := reader.read(t.Context())
		if reason != "" || !found || got.Line != "invented task" || got.More {
			t.Fatalf("start = %+v, found = %v, reason = %q", got, found, reason)
		}
		return got, reader.fetched
	}
	named, fetched := cost(t, agyStartSender)
	if named.Sender != agyStartSender {
		t.Fatalf("sender = %q", named.Sender)
	}
	for _, sender := range []string{"", "agent-3302", strings.ToUpper(agyStartSender), agyStartSender + "0", agyStartSender[:35] + "g", agyStartSender[:35] + "\n", string(agyText(60000))} {
		got, cost := cost(t, sender)
		if got.Sender != "" {
			t.Fatalf("a sender of %d bytes that is no conversation ID was taken", len(sender))
		}
		// A sender that cannot be a conversation ID is not fetched either.
		if cost > fetched+4096 {
			t.Fatalf("a sender of %d bytes cost %d bytes to read, and a conversation ID cost %d", len(sender), cost, fetched)
		}
	}
}

// The agent message of a real conversation begins up to 33 KB into its step,
// after text that the reader must pass without fetching it.
func TestSwarmPromptAgyContentOnOverflowPages(t *testing.T) {
	line := strings.Repeat("invented task ", 40)
	for _, pageSize := range []int{512, 4096, 32768} {
		t.Run(fmt.Sprintf("page %d", pageSize), func(t *testing.T) {
			read := func(rest int) *agyStartReader {
				content := line + "\n" + strings.Repeat("and invented more ", rest/18)
				reader := newAgyStartReader(t)
				reader.write(t, agyStore{pageSize: pageSize, steps: []agyStep{agyPrefaceStep(0), agyMessageStep(1, 3*pageSize+20000, agyStartSender, content), agyPrefaceStep(2)}})
				got, found, reason := reader.read(t.Context())
				if reason != "" || !found || got.Sender != agyStartSender || got.Line != line || !got.More || !got.At.Equal(agyTime(1)) {
					t.Fatalf("start with a line of %d bytes, found = %v, reason = %q", len(got.Line), found, reason)
				}
				return reader
			}
			// Past the b-tree pages the reader fetches field tags, lengths,
			// the sender and at most the longest line of the content: no
			// text before the agent message, and no content past the limit
			// of a line, however long the content is.
			for _, rest := range []int{600, 12*pageSize + 60000} {
				if reader := read(rest); bytes.Contains(reader.parts, []byte(agyFixtureMarker[:6])) || reader.fetched > int64(8*pageSize+3000) {
					t.Fatalf("read %d bytes in %d reads for content of %d bytes", reader.fetched, reader.reads, len(line)+1+rest/18*18)
				}
			}
		})
	}
}

func TestSwarmPromptAgyWriteAheadLog(t *testing.T) {
	const pageSize = 4096
	reader := newAgyStartReader(t)
	begun := agyStore{pageSize: pageSize, steps: []agyStep{agyPrefaceStep(0)}}
	saved := agyStore{pageSize: pageSize, steps: []agyStep{agyPrefaceStep(0), agyMessageStep(1, 9000, agyStartSender, "invented task\nand more")}}
	reader.write(t, begun)
	if got, found, reason := reader.read(t.Context()); found || reason != "" {
		t.Fatalf("store without an agent message: %+v, %v, %q", got, found, reason)
	}
	// The agent message is saved, and the client has not yet moved it from
	// its log into the store. The store file is as it was.
	writeSwarmWindowFixture(t, reader.path+"-wal", string(agyLog(pageSize, agySave(saved.build(t), pageSize, true))))
	got, found, reason := reader.read(t.Context())
	if reason != "" || !found || got.Sender != agyStartSender || got.Line != "invented task" || !got.More || !got.At.Equal(agyTime(1)) {
		t.Fatalf("start in the log: %+v, %v, %q", got, found, reason)
	}
	// A save that did not end is no state of the store.
	other := newAgyStartReader(t)
	other.write(t, begun)
	writeSwarmWindowFixture(t, other.path+"-wal", string(agyLog(pageSize, agySave(saved.build(t), pageSize, false))))
	if got, found, reason := other.read(t.Context()); found || reason != "" {
		t.Fatalf("start in a save that did not end: %+v, %v, %q", got, found, reason)
	}
}

// SQLite's own client creates a log and a lock file beside a store that it
// only reads. This reader opens what is there read-only and leaves the
// directory as it found it.
func TestSwarmPromptAgyOpensReadOnlyAndCreatesNothing(t *testing.T) {
	const pageSize = 4096
	reader := newAgyStartReader(t)
	reader.write(t, agyStore{pageSize: pageSize, steps: []agyStep{agyPrefaceStep(0)}})
	saved := agyStore{pageSize: pageSize, steps: []agyStep{agyPrefaceStep(0), agyMessageStep(1, 9000, agyStartSender, "invented task")}}
	writeSwarmWindowFixture(t, reader.path+"-wal", string(agyLog(pageSize, agySave(saved.build(t), pageSize, true))))
	opened := 0
	reader.access.open = func(root *os.Root, name string) (*os.File, error) {
		file, err := openSwarmTranscript(root, name)
		if err != nil {
			return nil, err
		}
		conn, err := file.SyscallConn()
		if err != nil {
			t.Fatal(err)
		}
		if err := conn.Control(func(fd uintptr) {
			flags, _, errno := syscall.Syscall(syscall.SYS_FCNTL, fd, syscall.F_GETFL, 0)
			if errno != 0 || flags&syscall.O_ACCMODE != syscall.O_RDONLY {
				t.Errorf("a file was opened with flags %#o, error %v", flags, errno)
			}
		}); err != nil {
			t.Fatal(err)
		}
		opened++
		return file, nil
	}
	listing := func() string {
		entries, err := os.ReadDir(filepath.Dir(reader.path))
		if err != nil {
			t.Fatal(err)
		}
		var list strings.Builder
		for _, entry := range entries {
			info, err := entry.Info()
			if err != nil {
				t.Fatal(err)
			}
			fmt.Fprintf(&list, "%s %d %v %d\n", entry.Name(), info.Size(), info.Mode(), info.ModTime().UnixNano())
		}
		return list.String()
	}
	before := listing()
	if got, found, reason := reader.read(t.Context()); reason != "" || !found || got.Sender != agyStartSender {
		t.Fatalf("start = %+v, found = %v, reason = %q", got, found, reason)
	}
	if after := listing(); opened != 2 || after != before || strings.Count(before, "\n") != 2 {
		t.Fatalf("%d files opened; the directory changed from %d to %d entries", opened, strings.Count(before, "\n"), strings.Count(after, "\n"))
	}
}

func TestSwarmPromptAgyRefusals(t *testing.T) {
	const pageSize = 4096
	message := agySystemMessage(20000, "agent_message", agyAgentMessage(agyStartSender, "invented task"))
	step := func(payload ...[]byte) agyStep {
		return agyStep{kind: 101, created: agyTime(1), message: bytes.Join(payload, nil)}
	}
	looped := agyStore{pageSize: pageSize, steps: []agyStep{agyPrefaceStep(0), agyMessageStep(1, 20000, agyStartSender, "invented task")}}.build(t)
	// Page 5 is the first overflow page of the second step. It names itself
	// as the page after it.
	if binary.BigEndian.Uint32(looped[4*pageSize:]) != 6 {
		t.Fatal("fixture has no overflow chain on page 5")
	}
	binary.BigEndian.PutUint32(looped[4*pageSize:], 5)
	moved := strings.Replace(agyFixtureStepSQL, "`render_info` blob,`step_payload` blob,", "`step_payload` blob,`render_info` blob,", 1)
	for _, scenario := range []struct {
		name   string
		image  []byte
		reason string
	}{
		{"a number of more than ten bytes", agyStore{pageSize: pageSize, steps: []agyStep{step([]byte{0x08}, bytes.Repeat([]byte{0xff}, 10), []byte{0x01}, agyBytes(114, message))}}.build(t), string(swarmAgyBadStep)},
		{"a field tag that does not end", agyStore{pageSize: pageSize, steps: []agyStep{step(agyNumber(1, 101), []byte{0x92})}}.build(t), string(swarmAgyBadStep)},
		{"a field longer than its step", agyStore{pageSize: pageSize, steps: []agyStep{step(agyNumber(1, 101), []byte{0x92, 0x07, 0x7f, 'x'})}}.build(t), string(swarmAgyBadStep)},
		{"an agent message longer than its system message", agyStore{pageSize: pageSize, steps: []agyStep{step(agyBytes(114, agyBytes(3, []byte("agent_message")), []byte{0x22, 0x7f, 'x'}))}}.build(t), string(swarmAgyBadStep)},
		{"a system message that is a number", agyStore{pageSize: pageSize, steps: []agyStep{step(agyNumber(114, 7))}}.build(t), string(swarmAgyBadStep)},
		{"an agent message that is a number", agyStore{pageSize: pageSize, steps: []agyStep{step(agyBytes(114, agyNumber(4, 7)))}}.build(t), string(swarmAgyBadStep)},
		{"a sender that is a number", agyStore{pageSize: pageSize, steps: []agyStep{step(agyBytes(114, agyBytes(4, agyNumber(3, 7))))}}.build(t), string(swarmAgyBadStep)},
		{"content that is a number", agyStore{pageSize: pageSize, steps: []agyStep{step(agyBytes(114, agyBytes(4, agyNumber(4, 7))))}}.build(t), string(swarmAgyBadStep)},
		{"a payload in another format", agyStore{pageSize: pageSize, steps: []agyStep{{kind: 101, created: agyTime(1), format: 1, message: agyStepPayload(101, 114, message)}}}.build(t), string(swarmAgyBadStep)},
		{"an overflow chain that comes back to its first page", looped, string(swarmAgyBadPage)},
		{"payload columns in another order", agyStore{pageSize: pageSize, stepSQL: moved, steps: []agyStep{agyPrefaceStep(0), agyMessageStep(1, 300, agyStartSender, "invented task")}}.build(t), string(swarmAgyBadSchema)},
		{"not a database", []byte(strings.Repeat(agyFixtureMarker, 400)), string(swarmAgyNotSQLite)},
		// 70,000 fields of two bytes lie before the system message: few bytes, one fetch each.
		{"more fetches than one reading may make", agyStore{pageSize: pageSize, steps: []agyStep{step(bytes.Repeat(agyNumber(7, 1), 70000), agyBytes(114, message))}}.build(t), string(swarmAgyTooLarge)},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			reader := newAgyStartReader(t)
			writeSwarmWindowFixture(t, reader.path, string(scenario.image))
			got, found, reason := reader.read(t.Context())
			if found || got != (swarmAgyStart{}) || reason != scenario.reason || reader.fetched > swarmAgyReadLimit {
				t.Fatalf("start = %+v, found = %v, reason = %q after %d bytes, want %q", got, found, reason, reader.fetched, scenario.reason)
			}
			// A refusal is kept for the state of the store that gave it.
			fetched := reader.fetched
			if _, _, again := reader.read(t.Context()); again != scenario.reason || reader.fetched != fetched {
				t.Fatalf("second reading: reason = %q after %d more bytes", again, reader.fetched-fetched)
			}
		})
	}

	t.Run("no store", func(t *testing.T) {
		reader := newAgyStartReader(t)
		if _, found, reason := reader.read(t.Context()); found || reason != "Antigravity has no conversation store for this session" {
			t.Fatalf("found = %v, reason = %q", found, reason)
		}
	})
	t.Run("a store that is a link", func(t *testing.T) {
		reader := newAgyStartReader(t)
		writeSwarmWindowFixture(t, filepath.Join(filepath.Dir(reader.path), agyStartOther+".db"), string(looped))
		if err := os.Symlink(agyStartOther+".db", reader.path); err != nil {
			t.Fatal(err)
		}
		if _, found, reason := reader.read(t.Context()); found || reason != "Session transcript could not be opened read-only" {
			t.Fatalf("found = %v, reason = %q", found, reason)
		}
	})
	t.Run("a store of another user", func(t *testing.T) {
		reader := newAgyStartReader(t)
		reader.write(t, agyStore{steps: []agyStep{agyPrefaceStep(0), agyMessageStep(1, 300, agyStartSender, "invented task")}})
		reader.access.stat = func(file *os.File) (os.FileInfo, error) {
			info, err := file.Stat()
			if err != nil {
				return nil, err
			}
			altered := *info.Sys().(*syscall.Stat_t)
			altered.Uid++
			return swarmFileInfoWithOwner{info, altered}, nil
		}
		if _, found, reason := reader.read(t.Context()); found || reason != "Session transcript is not owned by this user" || reader.reads != 0 {
			t.Fatalf("found = %v, reason = %q after %d reads", found, reason, reader.reads)
		}
	})
}

func TestSwarmPromptAgyStepTime(t *testing.T) {
	for _, scenario := range []struct {
		name string
		meta []byte
	}{
		{"a step without a time", agyNumber(3, 2)},
		// The metadata ends inside its first field.
		{"metadata in another encoding", []byte{0x0a, 0x7f, 'x'}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			step := agyMessageStep(1, 300, agyStartSender, "invented task")
			step.meta = scenario.meta
			reader := newAgyStartReader(t)
			reader.write(t, agyStore{steps: []agyStep{agyPrefaceStep(0), step}})
			if got, found, reason := reader.read(t.Context()); reason != "" || !found || got.Line != "invented task" || got.Sender != agyStartSender || !got.At.IsZero() {
				t.Fatalf("start = %+v, found = %v, reason = %q, want the message without a time", got, found, reason)
			}
		})
	}
}

func TestSwarmPromptAgyKeepsWhatItRead(t *testing.T) {
	begun := agyStore{pageSize: 4096, steps: []agyStep{agyPrefaceStep(0)}}
	started := agyStore{pageSize: 4096, steps: []agyStep{agyPrefaceStep(0), agyMessageStep(1, 9000, agyStartSender, "invented task")}}
	grown := agyStore{pageSize: 4096, steps: append(started.steps[:2:2], agyPrefaceStep(2), agyPrefaceStep(3))}
	changed := agyStore{pageSize: 4096, steps: []agyStep{agyPrefaceStep(0), agyMessageStep(1, 9000, agyStartOther, "another invented task")}}
	want := func(t *testing.T, reader *agyStartReader, sender string, fetch bool) {
		t.Helper()
		before := reader.reads
		got, found, reason := reader.read(t.Context())
		if reason != "" || found != (sender != "") || got.Sender != sender || (reader.reads != before) != fetch {
			t.Fatalf("start = %+v, found = %v, reason = %q after %d reads; want sender %q and fetch %v", got, found, reason, reader.reads-before, sender, fetch)
		}
	}
	t.Run("a start for good", func(t *testing.T) {
		reader := newAgyStartReader(t)
		reader.write(t, started)
		want(t, reader, agyStartSender, true)
		want(t, reader, agyStartSender, false)
		// The conversation goes on. Its first rows are history.
		reader.write(t, grown)
		want(t, reader, agyStartSender, false)
		want(t, reader, agyStartSender, false)
	})
	t.Run("no start until the store changes", func(t *testing.T) {
		reader := newAgyStartReader(t)
		reader.write(t, begun)
		want(t, reader, "", true)
		want(t, reader, "", false)
		reader.write(t, started)
		want(t, reader, agyStartSender, true)
	})
	t.Run("another file under the name", func(t *testing.T) {
		reader := newAgyStartReader(t)
		reader.write(t, started)
		want(t, reader, agyStartSender, true)
		writeSwarmWindowFixture(t, reader.path+".next", string(changed.build(t)))
		if err := os.Rename(reader.path+".next", reader.path); err != nil {
			t.Fatal(err)
		}
		want(t, reader, agyStartOther, true)
	})
	t.Run("another name for the file's number", func(t *testing.T) {
		// A file system gives the number of a removed file to a new one. Here
		// one file changes and has a second name, which stands for that.
		reader := newAgyStartReader(t)
		reader.write(t, started)
		want(t, reader, agyStartSender, true)
		second := *reader
		second.file.relative = agyStartOther + ".db"
		if err := os.Link(reader.path, filepath.Join(filepath.Dir(reader.path), second.file.relative)); err != nil {
			t.Fatal(err)
		}
		reader.write(t, changed)
		before := reader.reads
		if got, found, reason := second.read(t.Context()); reason != "" || !found || got.Sender != agyStartOther || reader.reads == before {
			t.Fatalf("start under the second name = %+v, found = %v, reason = %q after %d reads", got, found, reason, reader.reads-before)
		}
	})
}

func TestSwarmPromptAgyStoreChangesWhileRead(t *testing.T) {
	reader := newAgyStartReader(t)
	begun := agyStore{pageSize: 4096, steps: []agyStep{agyPrefaceStep(0)}}
	started := agyStore{pageSize: 4096, steps: []agyStep{agyPrefaceStep(0), agyMessageStep(1, 9000, agyStartSender, "invented task")}}
	reader.write(t, begun)
	changes, limit := 0, 1
	reader.access.reader = func(file *os.File) io.ReaderAt {
		return agyChangingReader{file, func() {
			if changes++; changes <= limit {
				if changes == 1 {
					reader.write(t, started)
				}
				stamp := agyTime(changes)
				if err := os.Chtimes(reader.path, stamp, stamp); err != nil {
					t.Fatal(err)
				}
			}
		}}
	}
	// A save overlaps the first pass. The second pass reads the saved state.
	if got, found, reason := reader.read(t.Context()); reason != "" || !found || got.Sender != agyStartSender {
		t.Fatalf("reading across a save: %+v, %v, %q", got, found, reason)
	}
	// A store that changes under every pass gives a reason, and no start.
	reader.cache = nil
	reader.write(t, begun)
	changes, limit = 0, 1<<30
	if got, found, reason := reader.read(t.Context()); found || reason != "Antigravity conversation store changed while it was read" {
		t.Fatalf("reading of a store that never settled: %+v, %v, %q", got, found, reason)
	}
}

func TestSwarmPromptAgyContainsAReaderDefect(t *testing.T) {
	reader := newAgyStartReader(t)
	reader.write(t, agyStore{steps: []agyStep{agyPrefaceStep(0), agyMessageStep(1, 300, agyStartSender, "invented task")}})
	for _, value := range []func() any{
		func() any { return agyFixtureMarker + " in a panic value" },
		func() any {
			var short []byte
			index := 5
			defer func() { panic(recover()) }()
			return short[index]
		},
	} {
		reader.access.reader = func(file *os.File) io.ReaderAt { return swarmWindowFailingReader{file, value} }
		if got, found, reason := reader.read(t.Context()); found || got != (swarmAgyStart{}) || reason != swarmAgyStartReaderFailed {
			t.Fatalf("start = %+v, found = %v, reason = %q", got, found, reason)
		}
	}
	// The defect is gone: nothing of it was kept.
	reader.access.reader = nil
	if got, found, reason := reader.read(t.Context()); reason != "" || !found || got.Line != "invented task" {
		t.Fatalf("start = %+v, found = %v, reason = %q", got, found, reason)
	}
}

func TestSwarmPromptAgyContextCanceled(t *testing.T) {
	reader := newAgyStartReader(t)
	reader.write(t, agyStore{steps: []agyStep{agyPrefaceStep(0), agyMessageStep(1, 9000, agyStartSender, "invented task")}})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	reads := 0
	reader.access.reader = func(file *os.File) io.ReaderAt {
		return agyChangingReader{file, func() {
			if reads++; reads == 2 {
				cancel()
			}
		}}
	}
	if got, found, reason := reader.read(ctx); found || reason != "Context read canceled" || reads > 2 {
		t.Fatalf("canceled reading made %d reads: %+v, %v, %q", reads, got, found, reason)
	}
	// A canceled reading is not kept: the next one reads the store.
	if got, found, reason := reader.read(t.Context()); reason != "" || !found || got.Sender != agyStartSender {
		t.Fatalf("reading after a canceled one: %+v, %v, %q", got, found, reason)
	}
	// A context that is canceled already costs no read, also with nothing kept.
	reader.cache, reads = nil, 0
	if got, found, reason := reader.read(ctx); found || reason != "Context read canceled" || reads != 0 {
		t.Fatalf("reading with a canceled context made %d reads: %+v, %v, %q", reads, got, found, reason)
	}
}

// A store that SQLite wrote, with the client's schema, page size and journal
// mode. The agent message lies on overflow pages that SQLite laid out, in a
// save that was not checkpointed.
func TestSwarmPromptAgyReadsStoreWrittenBySQLite(t *testing.T) {
	if _, err := exec.LookPath("sqlite3"); err != nil {
		t.Skip("sqlite3 is not installed")
	}
	reader := newAgyStartReader(t)
	blob := func(data []byte) string { return "X'" + hex.EncodeToString(data) + "'" }
	insert := func(script *strings.Builder, number int, step agyStep) {
		fmt.Fprintf(script, "INSERT INTO steps(idx,step_type,status,metadata,step_payload) VALUES(%d,%d,3,%s,%s);\n", number, step.kind, blob(step.metadata()), blob(step.message))
	}
	line := strings.Repeat("invented task ", 90)
	var script strings.Builder
	script.WriteString("PRAGMA page_size=32768;\nPRAGMA journal_mode=WAL;\nPRAGMA wal_autocheckpoint=0;\n")
	fmt.Fprintf(&script, "%s;\n%s;\n%s;\n", agyFixtureStepSQL, swarmAgyStepTypeIndex, agyFixtureGenerationSQL)
	insert(&script, 0, agyPrefaceStep(0))
	script.WriteString("PRAGMA wal_checkpoint(TRUNCATE);\n.dbconfig no_ckpt_on_close on\n")
	insert(&script, 1, agyMessageStep(1, 150000, agyStartSender, line+"\n"+string(agyText(9000))))
	for number := 2; number < 40; number++ {
		insert(&script, number, agyStep{kind: 132, created: agyTime(number), message: agyStepPayload(132, 5, agyText(700*number))})
	}
	agySQLiteProgram(t, reader.path, script.String())
	if log, err := os.Stat(reader.path + "-wal"); err != nil || log.Size() <= swarmAgyLogHeader {
		t.Fatalf("sqlite3 left no write-ahead log to read: %v", err)
	}
	got, found, reason := reader.read(t.Context())
	if reason != "" || !found || got.Sender != agyStartSender || got.Line != line[:swarmAgyStartLine] || !got.More || !got.At.Equal(agyTime(1)) {
		t.Fatalf("start with a line of %d bytes, found = %v, reason = %q", len(got.Line), found, reason)
	}
	// Without the log the store is the state of the last checkpoint: one row.
	if err := os.Remove(reader.path + "-wal"); err != nil {
		t.Fatal(err)
	}
	os.Remove(reader.path + "-shm")
	reader.cache = nil
	if got, found, reason := reader.read(t.Context()); found || reason != "" {
		t.Fatalf("checkpointed store: %+v, %v, %q", got, found, reason)
	}
}

// The start is in the first rows of the steps table, from row key 0. A store
// whose row 0 is missing has no start there, whatever follows.
func TestSwarmPromptAgyMissingRowEndsTheSearch(t *testing.T) {
	reader := newAgyStartReader(t)
	reader.write(t, agyStore{firstStep: 1, steps: []agyStep{agyMessageStep(1, 300, agyStartSender, "invented task")}})
	if got, found, reason := reader.read(t.Context()); found || reason != "" || got != (swarmAgyStart{}) {
		t.Fatalf("start = %+v, found = %v, reason = %q, want none", got, found, reason)
	}
}

// A step type, step payload or step format of another storage class than the
// client writes is refused; it is not passed over or read as the one it
// should be.
func TestSwarmPromptAgyColumnClasses(t *testing.T) {
	message := agyStepPayload(101, 114, agySystemMessage(300, "agent_message", agyAgentMessage(agyStartSender, "invented task")))
	for _, scenario := range []struct {
		name    string
		columns map[int]any
	}{
		{"a step type that is text", map[int]any{1: "101"}},
		{"a step type that is a blob", map[int]any{1: []byte{101}}},
		{"a payload that is text", map[int]any{9: string(message)}},
		{"a payload that is a number", map[int]any{9: 7}},
		{"a format that is text", map[int]any{10: "0"}},
		{"a format that is a blob", map[int]any{10: []byte{0}}},
		{"a format that is null", map[int]any{10: nil}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			step := agyMessageStep(1, 300, agyStartSender, "invented task")
			step.columns = scenario.columns
			reader := newAgyStartReader(t)
			// The step lies between the client's own step and a valid start,
			// so that passing over it would find that start.
			reader.write(t, agyStore{steps: []agyStep{agyPrefaceStep(0), step, agyMessageStep(2, 300, agyStartOther, "another invented task")}})
			if got, found, reason := reader.read(t.Context()); found || got != (swarmAgyStart{}) || reason != string(swarmAgyBadStep) {
				t.Fatalf("start = %+v, found = %v, reason = %q, want %q", got, found, reason, swarmAgyBadStep)
			}
		})
	}
}

// Only a step time that is in another encoding leaves the start without a
// time. Any other failure of the time reading refuses the store, as the
// reading would refuse it anywhere else.
func TestSwarmPromptAgyStepTimeFailure(t *testing.T) {
	step := agyMessageStep(1, 300, agyStartSender, "invented task")
	// 70,000 fields of two bytes before the time: few bytes, one fetch each.
	step.meta = append(bytes.Repeat(agyNumber(7, 1), 70000), agyBytes(1, agyNumber(1, 1795939200))...)
	reader := newAgyStartReader(t)
	reader.write(t, agyStore{steps: []agyStep{agyPrefaceStep(0), step}})
	if got, found, reason := reader.read(t.Context()); found || got != (swarmAgyStart{}) || reason != string(swarmAgyTooLarge) {
		t.Fatalf("start = %+v, found = %v, reason = %q, want %q", got, found, reason, swarmAgyTooLarge)
	}
}

// The last sender field of an agent message decides, as in a protobuf
// decoder. A later one that is no conversation ID leaves no sender.
func TestSwarmPromptAgyLastSenderDecides(t *testing.T) {
	for _, scenario := range []struct {
		name    string
		senders []string
		want    string
	}{
		{"a conversation ID, then another text", []string{agyStartSender, "agent-3302"}, ""},
		{"a conversation ID, then one of another length", []string{agyStartSender, agyStartSender + "0"}, ""},
		{"another text, then a conversation ID", []string{"agent-3302", agyStartSender}, agyStartSender},
		{"two conversation IDs", []string{agyStartOther, agyStartSender}, agyStartSender},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			var fields [][]byte
			for _, sender := range scenario.senders {
				fields = append(fields, agyBytes(3, []byte(sender)))
			}
			agent := bytes.Join(append(fields, agyBytes(4, []byte("invented task"))), nil)
			step := agyStep{kind: 101, created: agyTime(1), message: agyStepPayload(101, 114, agySystemMessage(300, "agent_message", agent))}
			reader := newAgyStartReader(t)
			reader.write(t, agyStore{steps: []agyStep{agyPrefaceStep(0), step}})
			if got, found, reason := reader.read(t.Context()); reason != "" || !found || got.Line != "invented task" || got.Sender != scenario.want {
				t.Fatalf("start = %+v, found = %v, reason = %q, want sender %q", got, found, reason, scenario.want)
			}
		})
	}
}
