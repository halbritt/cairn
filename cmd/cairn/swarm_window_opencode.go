package main

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// An OpenCode session keeps its messages in the session_message table of
// opencode.db, below OpenCode's data directory (OpenCode 2.6.1,
// packages/core/src/session/sql.ts). Each row has the session ID, the message
// type, a sequence number per session and the message as JSON without its
// type and id. An index orders the rows by (session_id, type, seq).
//
// The reader takes the newest assistant message of the session that has
// finished with token counts. In 2.6.1 tokens.input excludes the cached
// tokens, so the prompt of that request was input + cache.read + cache.write
// (session/compaction.ts). Its time.completed is the measurement time and its
// model.id the model. OpenCode records no window for a session: a model
// catalog's limit is no proof of the session's window, so the window is
// unknown. A compaction that completed after that message replaced the
// context it measured, so the session then has no reading. Compactions are
// not counted.
//
// The store's log is read through its index (swarm_window_wal.go). The reader
// decodes the index entries of the session, the row of the newest reading and,
// when one is newer, the row of the newest compaction; of those it keeps the
// numbers above and the model ID. Message text lies in other columns and
// tables, and is not read.
const (
	swarmOpenCodeStore     = "opencode.db"
	swarmOpenCodeMessages  = "session_message"
	swarmOpenCodeIndex     = "session_message_session_type_seq_idx"
	swarmOpenCodeIndexKey  = "ON`session_message`(`session_id`,`type`,`seq`)"
	swarmOpenCodeSource    = "opencode message store"
	swarmOpenCodeDataLimit = 1 << 20
	swarmOpenCodeIDLimit   = 256

	swarmOpenCodeNoReading  swarmAgyRefusal = "OpenCode store has no finished assistant message with token counts for this session"
	swarmOpenCodeCompacted  swarmAgyRefusal = "OpenCode has no provider reading for this session since its last compaction"
	swarmOpenCodeBadMessage swarmAgyRefusal = "OpenCode message has data this reader cannot decode"
	swarmOpenCodeLarge      swarmAgyRefusal = "OpenCode message is larger than this reader reads"

	// No record of an OpenCode session holds its window: session_message and
	// session_v2 have no limit, and a model catalog is configuration.
	swarmOpenCodeRuleNone = "OpenCode records no context window for a session; a model catalog's limit is configuration, not the session's window"
)

var swarmOpenCodeReasons = strings.NewReplacer(
	"Antigravity conversation store", "OpenCode store",
	"Antigravity write-ahead log", "OpenCode write-ahead log",
	"Antigravity generation record", "OpenCode message",
)

// swarmOpenCodeStorePath maps a Cairn session to OpenCode's store. OpenCode
// takes its data directory from XDG_DATA_HOME, and the file name from
// OPENCODE_DB or its release channel. The reader reads no process
// environment, so only the binding can name another directory, as
// opencode_data. Without it the reader takes $HOME/.local/share/opencode and
// opencode.db, the store of a released client; a session stored elsewhere
// finds no message of its ID there.
func swarmOpenCodeStorePath(session swarmLocalSession) (home, path string, err error) {
	if session.NativeSessionID == "" || len(session.NativeSessionID) > swarmOpenCodeIDLimit {
		return "", "", errors.New("Session does not name an OpenCode session")
	}
	home = session.OpenCodeData
	if home == "" {
		user, err := os.UserHomeDir()
		if err != nil || !filepath.IsAbs(user) {
			return "", "", errors.New("OpenCode data directory could not be resolved")
		}
		home = filepath.Join(user, ".local", "share", "opencode")
	}
	if !filepath.IsAbs(home) {
		return "", "", errors.New("OpenCode data directory of the binding is not an absolute path")
	}
	return filepath.Clean(home), filepath.Join(filepath.Clean(home), swarmOpenCodeStore), nil
}

func (file swarmWindowFile) measureOpenCode(ctx context.Context, access swarmTranscriptAccess, root *os.Root, store *os.File,
	cache, next map[swarmTranscriptStamp]cachedSwarmWindow) cachedSwarmWindow {
	refused := func(reason string) cachedSwarmWindow {
		return cachedSwarmWindow{reason: swarmOpenCodeReasons.Replace(reason)}
	}
	return swarmAgyRead(ctx, file, access, root, store, cache, next,
		func(reading *swarmAgyReading) (cachedSwarmWindow, error) {
			window, err := reading.opencode(file.native)
			return cachedSwarmWindow{window: window}, err
		}, refused)
}

// swarmOpenCodeNumber is a token count: OpenCode's schema allows any finite
// number, and a count is a whole number that a float64 holds exactly.
type swarmOpenCodeNumber = *float64

func swarmOpenCodeCount(value swarmOpenCodeNumber) (int64, bool) {
	if value == nil || *value < 0 || *value > 1<<53 || *value != math.Trunc(*value) {
		return 0, false
	}
	return int64(*value), true
}

type swarmOpenCodeAssistant struct {
	Model *struct {
		ID string `json:"id"`
	} `json:"model"`
	Tokens *struct {
		Input swarmOpenCodeNumber `json:"input"`
		Cache *struct {
			Read  swarmOpenCodeNumber `json:"read"`
			Write swarmOpenCodeNumber `json:"write"`
		} `json:"cache"`
	} `json:"tokens"`
	Time *struct {
		Completed *float64 `json:"completed"`
	} `json:"time"`
}

type swarmOpenCodeCompaction struct {
	Status string `json:"status"`
}

// opencodeMessage is a row of the message table found through the index.
type opencodeMessage struct {
	seq, rowid int64
}

// opencode reads the context reading of one session.
func (r *swarmAgyReading) opencode(native string) (swarmWindow, error) {
	r.budget, r.held = swarmAgyReadLimit, make(map[uint32][]byte)
	if err := r.open(); err != nil {
		return swarmWindow{}, err
	}
	entries, err := r.schemaEntries(map[string]bool{swarmOpenCodeMessages: true, swarmOpenCodeIndex: true}, swarmHermesSchemaLimit)
	if err != nil {
		return swarmWindow{}, err
	}
	table, index := entries[swarmOpenCodeMessages], entries[swarmOpenCodeIndex]
	if table.root == 0 || index.root == 0 || index.table != swarmOpenCodeMessages ||
		!strings.Contains(strings.Join(strings.Fields(index.sql), ""), swarmOpenCodeIndexKey) {
		return swarmWindow{}, swarmAgyBadSchema
	}
	names, ok := swarmSQLiteColumns(table.sql)
	if !ok {
		return swarmWindow{}, swarmAgyBadSchema
	}
	positions, ok := swarmSQLitePositions(names, "session_id", "type", "seq", "data")
	if !ok {
		return swarmWindow{}, swarmAgyBadSchema
	}
	// newest visits the entries of one message type of the session, newest
	// first, until visit stops. An index entry is (session_id, type, seq,
	// rowid), and seq falls from entry to entry.
	newest := func(kind string, visit func(opencodeMessage) (bool, error)) error {
		previous := int64(math.MaxInt64)
		_, err := r.prefixed(index.root, 0, make(map[uint32]bool), [][]byte{[]byte(native), []byte(kind)}, 4,
			func(record *swarmAgyRecord, columns []swarmAgyColumn) (bool, error) {
				seq, ok, err := record.integer(columns[2])
				if err != nil || !ok {
					return true, errors.Join(err, swarmAgyBadSchema)
				}
				rowid, ok, err := record.integer(columns[3])
				if err != nil || !ok {
					return true, errors.Join(err, swarmAgyBadSchema)
				}
				if seq >= previous {
					return true, swarmAgyBadPage
				}
				previous = seq
				return visit(opencodeMessage{seq: seq, rowid: rowid})
			})
		return err
	}
	// data reads the JSON of a message row after checking the row against
	// its index entry.
	data := func(message opencodeMessage, kind string) ([]byte, error) {
		record, err := r.row(table.root, message.rowid)
		if err != nil {
			return nil, err
		}
		if record == nil {
			return nil, swarmAgyBadPage
		}
		count := max(positions[0], positions[1], positions[2], positions[3]) + 1
		columns, err := record.columns(count)
		if err != nil {
			return nil, err
		}
		session, ok, err := record.text(columns[positions[0]], swarmOpenCodeIDLimit)
		if err != nil || !ok || session != native {
			return nil, errors.Join(err, swarmAgyBadPage)
		}
		typed, ok, err := record.text(columns[positions[1]], 64)
		if err != nil || !ok || typed != kind {
			return nil, errors.Join(err, swarmAgyBadPage)
		}
		if seq, ok, err := record.integer(columns[positions[2]]); err != nil || !ok || seq != message.seq {
			return nil, errors.Join(err, swarmAgyBadPage)
		}
		column := columns[positions[3]]
		if column.kind < 13 || column.kind%2 == 0 {
			return nil, swarmOpenCodeBadMessage
		}
		if column.size > swarmOpenCodeDataLimit {
			return nil, swarmOpenCodeLarge
		}
		text := make([]byte, column.size)
		if err := record.readAt(text, column.offset); err != nil {
			return nil, err
		}
		return text, nil
	}

	window := swarmWindow{Source: swarmOpenCodeSource, CompactionsUnknown: true, WindowRule: swarmOpenCodeRuleNone}
	var reading opencodeMessage
	back := 0
	err = newest("assistant", func(message opencodeMessage) (bool, error) {
		if back++; back > swarmAgyMaxFailed {
			return true, nil
		}
		text, err := data(message, "assistant")
		if err != nil {
			return true, err
		}
		var assistant swarmOpenCodeAssistant
		if json.Unmarshal(text, &assistant) != nil {
			return true, swarmOpenCodeBadMessage
		}
		// A message still streaming, or one that failed, has no counts yet.
		if assistant.Tokens == nil || assistant.Time == nil || assistant.Time.Completed == nil {
			return false, nil
		}
		input, ok := swarmOpenCodeCount(assistant.Tokens.Input)
		if !ok || assistant.Tokens.Cache == nil {
			return true, swarmOpenCodeBadMessage
		}
		read, readOK := swarmOpenCodeCount(assistant.Tokens.Cache.Read)
		write, writeOK := swarmOpenCodeCount(assistant.Tokens.Cache.Write)
		completed := *assistant.Time.Completed
		// Milliseconds since 1970 up to the end of the year 9999.
		if !readOK || !writeOK || completed < 1 || completed > 253402300799999 || completed != math.Trunc(completed) {
			return true, swarmOpenCodeBadMessage
		}
		if input+read+write == 0 {
			return false, nil
		}
		window.UsedTokens, window.MeasuredAt = input+read+write, time.UnixMilli(int64(completed)).UTC()
		if assistant.Model != nil && swarmModelID.MatchString(assistant.Model.ID) {
			window.Model = assistant.Model.ID
		}
		reading = message
		return true, nil
	})
	if err != nil {
		return swarmWindow{}, err
	}
	if window.MeasuredAt.IsZero() {
		return swarmWindow{}, swarmOpenCodeNoReading
	}
	// A compaction that completed after the reading replaced its context. A
	// running or failed one has not.
	compacted, later := false, 0
	err = newest("compaction", func(message opencodeMessage) (bool, error) {
		if message.seq < reading.seq {
			return true, nil
		}
		if later++; later > swarmAgyMaxFailed {
			return true, swarmAgyTooLarge
		}
		text, err := data(message, "compaction")
		if err != nil {
			return true, err
		}
		var status swarmOpenCodeCompaction
		if json.Unmarshal(text, &status) != nil {
			return true, swarmOpenCodeBadMessage
		}
		compacted = status.Status == "completed"
		return compacted, nil
	})
	if err != nil {
		return swarmWindow{}, err
	}
	if compacted {
		return swarmWindow{}, swarmOpenCodeCompacted
	}
	return window, nil
}
