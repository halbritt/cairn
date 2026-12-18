package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// Every Hermes session in these tests is invented. The marker stands where a
// real row holds a system prompt.
const (
	hermesFixtureNative = "20261218_090000_0a1b2c3d"
	hermesFixtureMarker = "PRIVATE_HERMES_MARKER"
	// The sessions table as Hermes creates it, cut down, with two columns
	// that ALTER TABLE added: SQLite writes them before the table constraint.
	hermesFixtureSQL = "CREATE TABLE sessions (\n    id TEXT PRIMARY KEY,\n    source TEXT NOT NULL,\n    user_id TEXT,\n" +
		"    model TEXT,\n    model_config TEXT,\n    system_prompt TEXT,\n    parent_session_id TEXT,\n    started_at REAL NOT NULL,\n" +
		"    ended_at REAL,\n    end_reason TEXT,\n    title TEXT, \"last_activity_at\" REAL, \"display_identity\" BLOB,\n" +
		"    FOREIGN KEY (parent_session_id) REFERENCES sessions(id)\n)"
)

var hermesFixtureAt = time.Date(2026, 12, 18, 9, 0, 0, 250_000_000, time.UTC)

// hermesSession is one row of the fixture's sessions table.
type hermesSession struct {
	id       string
	model    any
	config   any // model_config
	activity any // last_activity_at
	ended    any // ended_at
	old      bool
	indexed  int // the row key that the index gives for the ID; 0 for the row's own
}

func hermesConfig(prompt, window int64, model string) string {
	route := map[string]any{"model": model, "provider": "invented", "base_url": "http://127.0.0.1:1/v1"}
	if window != 0 {
		route["context_length"] = window
	}
	data, _ := json.Marshal(map[string]any{
		"_usage_anchor":   map[string]any{"prompt_tokens": prompt, "completion_tokens": 40, "base_count": 7, "base_last_role": "user", "base_last_fp": strings.Repeat("ab", 32)},
		"_context_route":  route,
		"gateway_runtime": map[string]any{"provider": "invented", "model": model},
	})
	return string(data)
}

func hermesRow(id string) hermesSession {
	return hermesSession{id: id, model: "invented-model-1", config: hermesConfig(150_000, 200_000, "invented-model-2"),
		activity: float64(hermesFixtureAt.UnixNano()) / 1e9}
}

// hermesStore lays out a state store with the sessions table and its key
// index, perLeaf rows to a leaf (0 fills a leaf).
func hermesStore(t *testing.T, pageSize, perLeaf int, sql string, sessions []hermesSession) []byte {
	t.Helper()
	fixture := &agySQLite{t: t, pageSize: pageSize, usable: pageSize}
	schema, table, index := fixture.alloc(), fixture.alloc(), fixture.alloc()
	sorted := append([]hermesSession(nil), sessions...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].id < sorted[j].id })
	var rows []agyRow
	var entries [][]byte
	for number, session := range sessions {
		rowid := int64(number + 1)
		values := []any{session.id, "cli", nil, session.model, session.config, string(agyText(3000)) + hermesFixtureMarker,
			nil, float64(hermesFixtureAt.Unix() - 3600), session.ended, nil, "invented title"}
		if !session.old {
			values = append(values, session.activity, []byte{1, 2})
		}
		rows = append(rows, agyRow{rowid, agyRecord(values...)})
	}
	for _, session := range sorted {
		for number, unsorted := range sessions {
			if unsorted.id == session.id {
				rowid := number + 1
				if session.indexed != 0 {
					rowid = session.indexed
				}
				entries = append(entries, agyRecord(session.id, rowid))
			}
		}
	}
	fixture.table(table, rows, perLeaf)
	fixture.index(index, entries, perLeaf)
	fixture.table(schema, []agyRow{
		{1, agyRecord("table", "sessions", "sessions", int(table), sql)},
		{2, agyRecord("index", "sqlite_autoindex_sessions_1", "sessions", int(index), nil)},
	}, 0)
	return fixture.bytes(false)
}

// fixtureHermesWindowStore registers live Hermes sessions under one binding
// whose config_home is a temporary Hermes home, and returns the store path.
func fixtureHermesWindowStore(t *testing.T, natives ...string) (bindings, proc, path string) {
	t.Helper()
	root := t.TempDir()
	bindings, stateDir, proc := makeSwarmHerdrDirectories(t, root)
	home := filepath.Join(root, "hermes")
	writeSwarmHerdrJSON(t, bindings, "hermes", map[string]any{"harness": "hermes", "config_home": home, "state_dir": stateDir})
	for number, native := range natives {
		pid := 200 + number
		process := writeSwarmPaneProcess(t, proc, pid, "")
		writeSwarmHerdrJSON(t, stateDir, fmt.Sprintf("agent-hermes-%d", number), map[string]any{
			"workspace": root, "process": process,
			"agent": map[string]any{"agent_id": fmt.Sprintf("agent-hermes-%d", number), "native_session_id": native, "metadata": map[string]string{"harness": "hermes"}},
		})
	}
	if err := os.MkdirAll(home, 0700); err != nil {
		t.Fatal(err)
	}
	return bindings, proc, filepath.Join(home, "state.db")
}

func readHermesStore(t *testing.T, bindings, proc string) swarmWindowObservation {
	t.Helper()
	observed := newTranscriptWindowReader(bindings, proc)(t.Context())
	if observed.Status != "ok" {
		t.Fatalf("unexpected observation: %+v", observed)
	}
	data, err := json.Marshal(observed)
	if err != nil || bytes.Contains(data, []byte(hermesFixtureMarker)) {
		t.Fatal("observation leaked row text or failed to marshal")
	}
	return observed
}

func TestSwarmWindowHermesReading(t *testing.T) {
	for _, pageSize := range []int{512, 4096} {
		t.Run(fmt.Sprint(pageSize), func(t *testing.T) {
			bindings, proc, path := fixtureHermesWindowStore(t, hermesFixtureNative)
			near := hermesRow(hermesFixtureNative)
			near.config = hermesConfig(185_000, 200_000, "invented-model-2")
			writeSwarmWindowFixture(t, path, string(hermesStore(t, pageSize, 0, hermesFixtureSQL, []hermesSession{hermesRow("20261218_080000_ffffffff"), near})))
			got := readHermesStore(t, bindings, proc).Windows["agent-hermes-0"]
			if got.UsedTokens != 185_000 || got.WindowTokens != 200_000 || got.WindowSource != swarmWindowSourceSession || !got.NearLimit ||
				got.Model != "invented-model-2" || got.Source != "hermes state store" || !got.CompactionsUnknown || got.Compactions != 0 ||
				!got.MeasuredAt.Equal(hermesFixtureAt) {
				t.Fatalf("window = %+v", got)
			}
		})
	}
}

// Many sessions share one store. Each is found by its own ID through the
// index, whatever its place in the tree, and an ID the store does not hold
// is no session.
func TestSwarmWindowHermesFindsTheSessionByID(t *testing.T) {
	var sessions []hermesSession
	for number := range 300 {
		row := hermesRow(fmt.Sprintf("20261218_%06d_%08x", number*7%300, number))
		row.config = hermesConfig(int64(1000+number), 200_000, "invented-model-2")
		sessions = append(sessions, row)
	}
	pick := []int{0, 1, 150, 298, 299}
	var natives []string
	for _, number := range pick {
		natives = append(natives, sessions[number].id)
	}
	// Before every ID, after every ID, between two, and a prefix of one.
	natives = append(natives, "00000000_000000_00000000", "99999999_999999_ffffffff", sessions[5].id[:16]+"_", sessions[5].id[:20])
	for _, perLeaf := range []int{40, 3} {
		t.Run(fmt.Sprintf("%d a leaf", perLeaf), func(t *testing.T) {
			bindings, proc, path := fixtureHermesWindowStore(t, natives...)
			writeSwarmWindowFixture(t, path, string(hermesStore(t, 4096, perLeaf, hermesFixtureSQL, sessions)))
			observed := readHermesStore(t, bindings, proc)
			for at, number := range pick {
				if got := observed.Windows[fmt.Sprintf("agent-hermes-%d", at)]; got.UsedTokens != int64(1000+number) {
					t.Fatalf("session %s: window = %+v, unknown %q", sessions[number].id, got, observed.Unknown[fmt.Sprintf("agent-hermes-%d", at)])
				}
			}
			for at := len(pick); at < len(natives); at++ {
				if reason := observed.Unknown[fmt.Sprintf("agent-hermes-%d", at)]; reason != string(swarmHermesNoSession) {
					t.Fatalf("absent session %q: reason %q", natives[at], reason)
				}
			}
		})
	}
}

func TestSwarmWindowHermesRowValues(t *testing.T) {
	type want struct {
		used, window int64
		model        string
		reason       string
	}
	for _, scenario := range []struct {
		name   string
		change func(*hermesSession)
		sql    string
		want   want
	}{
		{"no context length", func(row *hermesSession) { row.config = hermesConfig(150_000, 0, "invented-model-2") }, "", want{150_000, 0, "invented-model-2", ""}},
		{"a context length above 32 bits", func(row *hermesSession) { row.config = hermesConfig(150_000, 1<<32, "invented-model-2") }, "", want{150_000, 0, "invented-model-2", ""}},
		{"a route model that is no model ID", func(row *hermesSession) { row.config = hermesConfig(150_000, 200_000, "not a model") }, "", want{150_000, 200_000, "invented-model-1", ""}},
		{"no model anywhere", func(row *hermesSession) { row.config, row.model = hermesConfig(150_000, 200_000, ""), nil }, "", want{150_000, 200_000, "", ""}},
		{"no model configuration", func(row *hermesSession) { row.config = nil }, "", want{reason: string(swarmHermesNoReading)}},
		{"an anchor cleared at a compaction", func(row *hermesSession) { row.config = `{"_usage_anchor":null}` }, "", want{reason: string(swarmHermesNoReading)}},
		{"the sentinel after a compaction", func(row *hermesSession) { row.config = hermesConfig(-1, 200_000, "invented-model-2") }, "", want{reason: string(swarmHermesNoReading)}},
		{"no tokens", func(row *hermesSession) { row.config = hermesConfig(0, 200_000, "invented-model-2") }, "", want{reason: string(swarmHermesNoReading)}},
		{"a model configuration that is no JSON", func(row *hermesSession) { row.config = "{" }, "", want{reason: string(swarmHermesBadConfig)}},
		{"tokens as text", func(row *hermesSession) { row.config = `{"_usage_anchor":{"prompt_tokens":"150000"}}` }, "", want{reason: string(swarmHermesBadConfig)}},
		{"an ended session", func(row *hermesSession) { row.ended = float64(hermesFixtureAt.Unix()) }, "", want{reason: string(swarmHermesEnded)}},
		{"no activity time", func(row *hermesSession) { row.activity = nil }, "", want{reason: string(swarmHermesNoTime)}},
		{"a row from before the activity column", func(row *hermesSession) { row.old = true }, "", want{reason: string(swarmHermesNoTime)}},
		{"an activity time past the year 9999", func(row *hermesSession) { row.activity = 253402300800.0 }, "", want{reason: string(swarmHermesNoTime)}},
		{"a table without row keys", nil, hermesFixtureSQL + " WITHOUT ROWID", want{reason: "Hermes state store has an unsupported schema"}},
		{"a table without the activity column", nil, strings.Replace(hermesFixtureSQL, `"last_activity_at"`, `"last_seen_at"`, 1), want{reason: "Hermes state store has an unsupported schema"}},
		{"another key column first", nil, strings.Replace(hermesFixtureSQL, "id TEXT PRIMARY KEY,\n    source TEXT NOT NULL", "source TEXT NOT NULL,\n    id TEXT PRIMARY KEY", 1), want{reason: "Hermes state store has an unsupported schema"}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			row := hermesRow(hermesFixtureNative)
			if scenario.change != nil {
				scenario.change(&row)
			}
			sql := hermesFixtureSQL
			if scenario.sql != "" {
				sql = scenario.sql
			}
			bindings, proc, path := fixtureHermesWindowStore(t, hermesFixtureNative)
			writeSwarmWindowFixture(t, path, string(hermesStore(t, 4096, 0, sql, []hermesSession{row})))
			observed := readHermesStore(t, bindings, proc)
			got, reason := observed.Windows["agent-hermes-0"], observed.Unknown["agent-hermes-0"]
			if reason != scenario.want.reason || got.UsedTokens != scenario.want.used || got.WindowTokens != scenario.want.window || got.Model != scenario.want.model ||
				(got.WindowSource == swarmWindowSourceSession) != (scenario.want.window > 0) {
				t.Fatalf("window = %+v, reason = %q, want %+v", got, reason, scenario.want)
			}
		})
	}
}

func TestSwarmWindowHermesStoreRefusals(t *testing.T) {
	t.Run("no store", func(t *testing.T) {
		bindings, proc, _ := fixtureHermesWindowStore(t, hermesFixtureNative)
		if reason := readHermesStore(t, bindings, proc).Unknown["agent-hermes-0"]; reason != "Hermes has no state store" {
			t.Fatalf("reason = %q", reason)
		}
	})
	t.Run("not a database", func(t *testing.T) {
		bindings, proc, path := fixtureHermesWindowStore(t, hermesFixtureNative)
		writeSwarmWindowFixture(t, path, strings.Repeat(hermesFixtureMarker, 400))
		if reason := readHermesStore(t, bindings, proc).Unknown["agent-hermes-0"]; reason != "Hermes state store is not a supported SQLite file" {
			t.Fatalf("reason = %q", reason)
		}
	})
	t.Run("an index entry that names another session's row", func(t *testing.T) {
		bindings, proc, path := fixtureHermesWindowStore(t, hermesFixtureNative)
		other, own := hermesRow("20261218_080000_ffffffff"), hermesRow(hermesFixtureNative)
		own.indexed = 1
		writeSwarmWindowFixture(t, path, string(hermesStore(t, 4096, 0, hermesFixtureSQL, []hermesSession{other, own})))
		if reason := readHermesStore(t, bindings, proc).Unknown["agent-hermes-0"]; reason != "Hermes state store has a page this reader cannot decode" {
			t.Fatalf("reason = %q", reason)
		}
	})
	t.Run("a store without the key index", func(t *testing.T) {
		bindings, proc, path := fixtureHermesWindowStore(t, hermesFixtureNative)
		image := hermesStore(t, 4096, 0, hermesFixtureSQL, []hermesSession{hermesRow(hermesFixtureNative)})
		// Rename the index in the schema page, keeping its length.
		image = bytes.Replace(image, []byte("sqlite_autoindex_sessions_1"), []byte("sqlite_autoindex_sessions_2"), 1)
		writeSwarmWindowFixture(t, path, string(image))
		if reason := readHermesStore(t, bindings, proc).Unknown["agent-hermes-0"]; reason != "Hermes state store has an unsupported schema" {
			t.Fatalf("reason = %q", reason)
		}
	})
}

// Two sessions of one store keep their own readings when the store does not
// change between observations.
func TestSwarmWindowHermesKeepsEachSession(t *testing.T) {
	first, second := hermesRow(hermesFixtureNative), hermesRow("20261218_100000_99999999")
	second.config = hermesConfig(42, 200_000, "invented-model-2")
	bindings, proc, path := fixtureHermesWindowStore(t, first.id, second.id)
	writeSwarmWindowFixture(t, path, string(hermesStore(t, 4096, 0, hermesFixtureSQL, []hermesSession{first, second})))
	read := newTranscriptWindowReader(bindings, proc)
	for range 2 {
		observed := read(t.Context())
		if observed.Windows["agent-hermes-0"].UsedTokens != 150_000 || observed.Windows["agent-hermes-1"].UsedTokens != 42 {
			t.Fatalf("observation = %+v", observed)
		}
	}
}

// The hand-written store is checked with SQLite itself.
func TestSwarmWindowHermesFixtureIsSQLite(t *testing.T) {
	if _, err := exec.LookPath("sqlite3"); err != nil {
		t.Skip("sqlite3 is not installed")
	}
	var sessions []hermesSession
	for number := range 40 {
		sessions = append(sessions, hermesRow(fmt.Sprintf("20261218_%06d_%08x", (number*13)%40, number)))
	}
	sessions[7].old = true
	for _, perLeaf := range []int{0, 3} {
		path := filepath.Join(t.TempDir(), "state.db")
		writeSwarmWindowFixture(t, path, string(hermesStore(t, 4096, perLeaf, hermesFixtureSQL, sessions)))
		query := fmt.Sprintf("PRAGMA integrity_check; SELECT json_extract(model_config, '$._usage_anchor.prompt_tokens'), last_activity_at IS NULL FROM sessions WHERE id = '%s'; SELECT count(*) FROM sessions;\n", sessions[7].id)
		if got, want := agySQLiteProgram(t, path, query), "ok\n150000|1\n40\n"; got != want {
			t.Fatalf("%d rows a leaf: sqlite3 reads the fixture as %q, want %q", perLeaf, got, want)
		}
	}
}

// The store lies below the home that the binding names, as hermes_home or
// config_home, or below ~/.hermes when it names none. Two different homes, or
// a relative one, give no reading.
func TestSwarmWindowHermesHome(t *testing.T) {
	for _, scenario := range []struct {
		name   string
		keys   func(root string) map[string]any
		store  func(root string) string // where the store is written
		reason string
	}{
		{"hermes_home", func(root string) map[string]any { return map[string]any{"hermes_home": filepath.Join(root, "profile")} },
			func(root string) string { return filepath.Join(root, "profile") }, ""},
		{"config_home", func(root string) map[string]any { return map[string]any{"config_home": filepath.Join(root, "profile")} },
			func(root string) string { return filepath.Join(root, "profile") }, ""},
		{"both, the same", func(root string) map[string]any {
			return map[string]any{"hermes_home": filepath.Join(root, "profile") + "/", "config_home": filepath.Join(root, "profile")}
		}, func(root string) string { return filepath.Join(root, "profile") }, ""},
		{"neither", func(root string) map[string]any { return map[string]any{} },
			func(root string) string { return filepath.Join(root, "user", ".hermes") }, ""},
		{"both, different", func(root string) map[string]any {
			return map[string]any{"hermes_home": filepath.Join(root, "profile"), "config_home": filepath.Join(root, "user", ".hermes")}
		}, func(root string) string { return filepath.Join(root, "profile") }, "Hermes binding names two different homes"},
		{"a relative home", func(root string) map[string]any { return map[string]any{"hermes_home": "profile"} },
			func(root string) string { return filepath.Join(root, "profile") }, "Hermes home of the binding is not an absolute path"},
		// A session of another profile: its row is not in the default store.
		{"neither, for a session of another profile", func(root string) map[string]any { return map[string]any{} },
			func(root string) string { return filepath.Join(root, "profile") }, "Hermes has no state store"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			root := t.TempDir()
			t.Setenv("HOME", filepath.Join(root, "user"))
			bindings, stateDir, proc := makeSwarmHerdrDirectories(t, root)
			binding := map[string]any{"harness": "hermes", "state_dir": stateDir}
			for key, value := range scenario.keys(root) {
				binding[key] = value
			}
			writeSwarmHerdrJSON(t, bindings, "hermes", binding)
			fixtureSwarmWindowSession(t, stateDir, proc, "hermes", "agent-hermes", hermesFixtureNative, root)
			if err := os.MkdirAll(filepath.Join(root, "user", ".hermes"), 0700); err != nil {
				t.Fatal(err)
			}
			writeSwarmWindowFixture(t, filepath.Join(scenario.store(root), "state.db"), string(hermesStore(t, 4096, 0, hermesFixtureSQL, []hermesSession{hermesRow(hermesFixtureNative)})))
			observed := readHermesStore(t, bindings, proc)
			if got, reason := observed.Windows["agent-hermes"], observed.Unknown["agent-hermes"]; reason != scenario.reason || (reason == "") != (got.UsedTokens == 150_000) {
				t.Fatalf("window = %+v, reason = %q, want %q", got, reason, scenario.reason)
			}
		})
	}
}
