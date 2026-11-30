package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"time"
	"unicode/utf8"
)

// An Antigravity conversation that another conversation started has no
// user-input step. It begins with a system-message step that carries the
// agent message of the sender. The step_payload column of the steps table
// holds the whole step message. The field numbers below carry the names from
// the protobuf descriptors that the agy client embeds (checked against agy
// 1.5.20), as in swarm_window_agy.go.
const (
	// swarmAgyStartLine is the most bytes of a first line that a start holds.
	swarmAgyStartLine = 1024
	// The agent message is in one of the first rows: after a preface that the
	// client writes itself, and before anything else.
	swarmAgyStartRows = 4

	// CortexStepType
	swarmAgyUserInputStep     = 14
	swarmAgySystemMessageStep = 101
	// The step message: its member for a system-message step
	swarmAgyStepSystemMessage = 114 // system_message, a CortexStepSystemMessage
	// CortexStepSystemMessage
	swarmAgySystemAgentMessage = 4 // agent_message, an AgentMessage
	// AgentMessage
	swarmAgyMessageSender  = 3 // sender, a conversation ID
	swarmAgyMessageContent = 4 // content

	// The columns of the steps table after those of swarmAgyStepTable.
	swarmAgyStepPayloadColumns = "`error_details` blob,`permissions` blob,`task_details` blob,`render_info` blob,`step_payload` blob,`step_format` integer NOT NULL DEFAULT 0,"

	swarmAgyBadStep swarmAgyRefusal = "Antigravity step record has an unsupported encoding"
	// The reason for a store on which this reader stopped on a defect of its own.
	swarmAgyStartReaderFailed = "Conversation start reader failed on this session"
)

// swarmAgyStart says how an Antigravity conversation began when another
// conversation started it with an agent message.
type swarmAgyStart struct {
	Sender string    // the sender's conversation ID; "" when the field is not a conversation ID
	Line   string    // the content up to its first line break, at most swarmAgyStartLine (1024) bytes, cut at a rune boundary
	More   bool      // the content goes on after Line (a line break or the cut)
	At     time.Time // created_at of that step; zero when it cannot be read
}

type cachedSwarmAgyStart struct {
	start  swarmAgyStart
	found  bool
	reason string
}

// startAgy reads how the conversation of an Antigravity store began. found is
// false with no reason when a user typed its first message or when none of
// its first rows is an agent message. A reason is one of a fixed set of texts
// and holds nothing of the store.
//
// The store is opened and read like the fill reading in measure: below the
// session's own directory, read-only, without a lock, at most 4 MiB a try,
// and a reading counts only when the store and its log did not change under
// it. A defect of this reader on one store becomes that store's reason. The
// panic value stays unread, because it could hold text of the store.
func (file swarmWindowFile) startAgy(ctx context.Context, access swarmTranscriptAccess, cache, next map[swarmTranscriptStamp]cachedSwarmAgyStart) (start swarmAgyStart, found bool, reason string) {
	defer func() {
		if recover() != nil {
			start, found, reason = swarmAgyStart{}, false, swarmAgyStartReaderFailed
		}
	}()
	refused := func(reason string) cachedSwarmAgyStart { return cachedSwarmAgyStart{reason: reason} }
	result := func() cachedSwarmAgyStart {
		root, reason := file.openRoot()
		if reason != "" {
			return refused(reason)
		}
		defer root.Close()
		if ctx.Err() != nil {
			return refused("Context read canceled")
		}
		store, err := access.open(root, file.relative)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return refused("Antigravity has no conversation store for this session")
			}
			return refused("Session transcript could not be opened read-only")
		}
		defer store.Close()
		opened, reason := file.stampAgy(access, store, nil)
		if reason != "" {
			return refused(reason)
		}
		// A start that was found is history: the client adds rows after the
		// first ones. It is kept for this file under this name, whatever the
		// client saves later. The name is part of the key because a file
		// system gives the number of a removed file to a new one.
		kept := swarmTranscriptStamp{identity: opened.identity, harness: "agy start of " + file.relative}
		if cached, ok := next[kept]; ok {
			return cached
		}
		if cached, ok := cache[kept]; ok {
			next[kept] = cached
			return cached
		}
		// Anything else is kept for one state of the store and its log: a
		// conversation without a start can get one with the next save.
		result := swarmAgyRead(ctx, file, access, root, store, cache, next, (*swarmAgyReading).start, refused)
		if result.found {
			next[kept] = result
		}
		return result
	}()
	return result.start, result.found, result.reason
}

// start looks for the agent message that began the conversation, in the first
// rows of the steps table. It stops at a step that a user typed.
func (r *swarmAgyReading) start() (cachedSwarmAgyStart, error) {
	var none cachedSwarmAgyStart
	r.budget, r.held = swarmAgyReadLimit, make(map[uint32][]byte)
	if err := r.open(); err != nil {
		return none, err
	}
	_, steps, _, err := r.schema()
	if err != nil {
		return none, err
	}
	if !r.payloads {
		return none, swarmAgyBadSchema
	}
	for index := int64(0); index < swarmAgyStartRows; index++ {
		record, err := r.row(steps, index)
		if err != nil {
			return none, err
		}
		if record == nil {
			break
		}
		// idx, step_type, status, has_subtrajectory, metadata, four columns
		// that this reader skips, step_payload, step_format.
		columns, err := record.columns(11)
		if err != nil {
			return none, err
		}
		kind, ok, err := record.integer(columns[1])
		if err != nil {
			return none, err
		}
		if !ok {
			return none, swarmAgyBadStep
		}
		if kind == swarmAgyUserInputStep {
			break
		}
		if kind != swarmAgySystemMessageStep {
			continue
		}
		start, found, err := r.agentMessage(record, columns[9], columns[10])
		if err != nil {
			return none, err
		}
		if !found {
			continue
		}
		// The time stands beside the message. A step whose metadata this
		// reader cannot decode still gives its message, without a time.
		at, err := r.stepTime(steps, index)
		switch {
		case err == nil:
			start.At = at
		case err != swarmAgyBadRecord:
			return none, err
		}
		return cachedSwarmAgyStart{start: start, found: true}, nil
	}
	return none, nil
}

// agentMessage reads the sender and the first line of the agent message of a
// system-message step. It reports false for a step without an agent message.
// The page that holds the first part of the row is in memory whole, with
// what it holds of the text before the agent message. Nothing of it is
// decoded or kept. Past that part, on overflow pages, only field tags and
// lengths are fetched on the way.
func (r *swarmAgyReading) agentMessage(record *swarmAgyRecord, payload, format swarmAgyColumn) (swarmAgyStart, bool, error) {
	var start swarmAgyStart
	if payload.kind == 0 {
		return start, false, nil
	}
	// step_format 0 is the protobuf encoding that this reader knows.
	encoding, ok, err := record.integer(format)
	if err != nil {
		return start, false, err
	}
	if !ok || encoding != 0 || !payload.blob() {
		return start, false, swarmAgyBadStep
	}
	found := false
	err = swarmAgyMessage{record: record, start: payload.offset, end: payload.offset + payload.size}.fields(func(field swarmAgyField) error {
		if field.number != swarmAgyStepSystemMessage {
			return nil
		}
		return field.within(func(field swarmAgyField) error {
			if field.number != swarmAgySystemAgentMessage {
				return nil
			}
			found = true
			return field.within(start.take)
		})
	})
	if err == swarmAgyBadRecord {
		err = swarmAgyBadStep
	}
	if err != nil {
		return swarmAgyStart{}, false, err
	}
	return start, found, nil
}

// take reads one field of an AgentMessage into the start.
func (start *swarmAgyStart) take(field swarmAgyField) error {
	if field.number != swarmAgyMessageSender && field.number != swarmAgyMessageContent {
		return nil
	}
	if field.wire != 2 {
		return swarmAgyBadRecord
	}
	size := field.body.end - field.body.start
	if field.number == swarmAgyMessageSender {
		// Only a text of the length and form of a conversation ID is fetched.
		start.Sender = ""
		if size == 36 {
			sender := make([]byte, size)
			if err := field.body.record.readAt(sender, field.body.start); err != nil {
				return err
			}
			if swarmAgyConversationID.Match(sender) {
				start.Sender = string(sender)
			}
		}
		return nil
	}
	line := make([]byte, min(size, swarmAgyStartLine))
	if err := field.body.record.readAt(line, field.body.start); err != nil {
		return err
	}
	// A message can begin with an empty line. The line that is taken is the
	// first one with something in it.
	whole := size <= swarmAgyStartLine
	blank := len(line) - len(bytes.TrimLeft(line, "\n\r \t"))
	size, line = size-int64(blank), line[blank:]
	if end := bytes.IndexAny(line, "\n\r"); end >= 0 {
		line = line[:end]
	} else if !whole {
		// The limit can fall inside a character of several bytes. That
		// character is left out.
		for back := 1; back <= utf8.UTFMax && back <= len(line); back++ {
			if at := len(line) - back; utf8.RuneStart(line[at]) {
				if !utf8.FullRune(line[at:]) {
					line = line[:at]
				}
				break
			}
		}
	}
	start.Line, start.More = string(line), int64(len(line)) < size
	return nil
}
