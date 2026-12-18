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

// A Hermes session keeps its context reading on its row of the sessions table
// in state.db, below the Hermes home. The session ID that Cairn registers is
// the row's id. model_config is JSON that Hermes writes beside each reading
// of the provider (agent/usage_anchor.py, persist_usage_anchor):
//
//   - _usage_anchor.prompt_tokens: the provider's usage.prompt_tokens of the
//     last request, input and cache reads and writes together. Hermes clears
//     the anchor at a compaction or a rewind, and writes it again at the next
//     reading.
//   - _context_route: the model, and context_length, which Hermes writes only
//     when the route's endpoint confirmed that window.
//
// The reader takes those three values and last_activity_at, the time of the
// session's last activity. No message text is read: the row's other columns
// are passed over, and model_config holds no text of the conversation.
// Hermes compresses a conversation in place and keeps no count of it on the
// row, so compactions are unknown.
const (
	swarmHermesStore          = "state.db"
	swarmHermesSessions       = "sessions"
	swarmHermesSessionsIndex  = "sqlite_autoindex_sessions_1"
	swarmHermesSource         = "hermes state store"
	swarmHermesSchemaLimit    = 32 << 10
	swarmHermesConfigLimit    = 64 << 10
	swarmHermesSessionIDLimit = 256

	swarmHermesNoSession swarmAgyRefusal = "Hermes state store has no row for this session"
	swarmHermesNoReading swarmAgyRefusal = "Hermes has no provider reading for this session since its start or its last compaction"
	swarmHermesNoTime    swarmAgyRefusal = "Hermes session row has no activity time"
	swarmHermesBadConfig swarmAgyRefusal = "Hermes session row has a model configuration this reader cannot decode"
	// Hermes can continue a conversation under a new session ID, for example
	// after a compression, and end the row of the old one.
	swarmHermesEnded swarmAgyRefusal = "Hermes session row has ended; its conversation may go on under another session ID"
)

// swarmHermesReasons names the store in the reasons that the page reader
// shares with the Antigravity reader.
var swarmHermesReasons = strings.NewReplacer(
	"Antigravity conversation store", "Hermes state store",
	"Antigravity write-ahead log", "Hermes write-ahead log",
	"Antigravity generation record", "Hermes session row",
)

// swarmHermesStorePath maps a Cairn session to the Hermes state store. Hermes
// takes its home from an override in the process, then HERMES_HOME, then
// ~/.hermes (hermes_constants.get_hermes_home); a profile runs with its own
// HERMES_HOME. The reader reads no process environment, so only the binding
// can name another home: its hermes_home or config_home. Two different homes
// are ambiguous and give no reading. Without either, the reader takes the
// default ~/.hermes, and a session of another profile finds no row of its own
// ID there.
func swarmHermesStorePath(session swarmLocalSession) (home, path string, err error) {
	if session.NativeSessionID == "" || len(session.NativeSessionID) > swarmHermesSessionIDLimit {
		return "", "", errors.New("Session does not name a Hermes session")
	}
	switch named, config := session.HermesHome, session.ConfigHome; {
	case named != "" && config != "" && filepath.Clean(named) != filepath.Clean(config):
		return "", "", errors.New("Hermes binding names two different homes")
	case named != "":
		home = named
	case config != "":
		home = config
	default:
		user, err := os.UserHomeDir()
		if err != nil || !filepath.IsAbs(user) {
			return "", "", errors.New("Hermes home could not be resolved")
		}
		home = filepath.Join(user, ".hermes")
	}
	if !filepath.IsAbs(home) {
		return "", "", errors.New("Hermes home of the binding is not an absolute path")
	}
	return filepath.Clean(home), filepath.Join(filepath.Clean(home), swarmHermesStore), nil
}

func (file swarmWindowFile) measureHermes(ctx context.Context, access swarmTranscriptAccess, root *os.Root, store *os.File,
	cache, next map[swarmTranscriptStamp]cachedSwarmWindow) cachedSwarmWindow {
	refused := func(reason string) cachedSwarmWindow {
		return cachedSwarmWindow{reason: swarmHermesReasons.Replace(reason)}
	}
	return swarmAgyRead(ctx, file, access, root, store, cache, next,
		func(reading *swarmAgyReading) (cachedSwarmWindow, error) {
			window, err := reading.hermes(file.native)
			return cachedSwarmWindow{window: window}, err
		}, refused)
}

type swarmHermesConfig struct {
	Anchor *struct {
		PromptTokens *int64 `json:"prompt_tokens"`
	} `json:"_usage_anchor"`
	Route *struct {
		Model         string `json:"model"`
		ContextLength *int64 `json:"context_length"`
	} `json:"_context_route"`
}

// hermes reads the context reading of one session.
func (r *swarmAgyReading) hermes(native string) (swarmWindow, error) {
	r.budget, r.held = swarmAgyReadLimit, make(map[uint32][]byte)
	if err := r.open(); err != nil {
		return swarmWindow{}, err
	}
	entries, err := r.schemaEntries(map[string]bool{swarmHermesSessions: true, swarmHermesSessionsIndex: true}, swarmHermesSchemaLimit)
	if err != nil {
		return swarmWindow{}, err
	}
	table, index := entries[swarmHermesSessions], entries[swarmHermesSessionsIndex]
	if table.root == 0 || index.root == 0 || index.table != swarmHermesSessions || index.sql != "" {
		return swarmWindow{}, swarmAgyBadSchema
	}
	names, ok := swarmSQLiteColumns(table.sql)
	if !ok {
		return swarmWindow{}, swarmAgyBadSchema
	}
	positions, ok := swarmSQLitePositions(names, "id", "model", "model_config", "last_activity_at", "ended_at")
	if !ok || positions[0] != 0 {
		return swarmWindow{}, swarmAgyBadSchema
	}
	rowid, found, err := r.textKey(index.root, 0, make(map[uint32]bool), []byte(native))
	if err != nil {
		return swarmWindow{}, err
	}
	if !found {
		return swarmWindow{}, swarmHermesNoSession
	}
	record, err := r.row(table.root, rowid)
	if err != nil {
		return swarmWindow{}, err
	}
	if record == nil {
		return swarmWindow{}, swarmAgyBadPage
	}
	count := max(positions[1], positions[2], positions[3], positions[4]) + 1
	columns, err := record.locate(count, true)
	if err != nil {
		return swarmWindow{}, err
	}
	// Columns that ALTER TABLE added after the row was written are NULL.
	for len(columns) < count {
		columns = append(columns, swarmAgyColumn{})
	}
	id, ok, err := record.text(columns[0], swarmHermesSessionIDLimit)
	if err != nil {
		return swarmWindow{}, err
	}
	if !ok || id != native {
		return swarmWindow{}, swarmAgyBadPage
	}
	if columns[positions[4]].kind != 0 {
		return swarmWindow{}, swarmHermesEnded
	}
	window := swarmWindow{Source: swarmHermesSource, CompactionsUnknown: true}
	var config swarmHermesConfig
	if text, ok, err := record.text(columns[positions[2]], swarmHermesConfigLimit); err != nil {
		return swarmWindow{}, err
	} else if ok && json.Unmarshal([]byte(text), &config) != nil {
		return swarmWindow{}, swarmHermesBadConfig
	}
	if config.Anchor == nil || config.Anchor.PromptTokens == nil || *config.Anchor.PromptTokens <= 0 {
		return swarmWindow{}, swarmHermesNoReading
	}
	window.UsedTokens = *config.Anchor.PromptTokens
	if route := config.Route; route != nil {
		if route.ContextLength != nil && *route.ContextLength >= 1 && *route.ContextLength <= math.MaxInt32 {
			window.WindowTokens, window.WindowSource = *route.ContextLength, swarmWindowSourceSession
		}
		if swarmModelID.MatchString(route.Model) {
			window.Model = route.Model
		}
	}
	if window.Model == "" {
		if model, ok, err := record.text(columns[positions[1]], 96); err != nil {
			return swarmWindow{}, err
		} else if ok && swarmModelID.MatchString(model) {
			window.Model = model
		}
	}
	at, ok, err := record.real(columns[positions[3]])
	if err != nil {
		return swarmWindow{}, err
	}
	// Seconds since 1970 up to the end of the year 9999.
	if !ok || at < 1 || at > 253402300799 {
		return swarmWindow{}, swarmHermesNoTime
	}
	// Hermes writes time.time(); a float64 of today's seconds holds about a
	// microsecond, so the time is kept to the microsecond.
	seconds, fraction := math.Modf(at)
	window.MeasuredAt = time.Unix(int64(seconds), int64(math.Round(fraction*1e6))*1e3).UTC()
	window.NearLimit = window.WindowTokens > 0 && window.UsedTokens >= window.WindowTokens-window.WindowTokens/10
	return window, nil
}
