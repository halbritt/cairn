package harnesshook

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/halbritt/cairn/internal/injection"
	"github.com/halbritt/cairn/internal/installation"
	"github.com/halbritt/cairn/internal/pluginpkg"
)

// recalledNote is the required note the stand-in API selects for every search.
const recalledNote = "Always preserve the installation boundary."

var pluginSource = fstest.MapFS{
	"skills/cairn/SKILL.md":             {Data: []byte("---\nname: cairn\ndescription: \"Use Cairn.\"\n---\nBody\n")},
	"skills/cairn-coordinator/SKILL.md": {Data: []byte("---\nname: cairn-coordinator\ndescription: \"Coord.\"\n---\nBody\n")},
	"integrations/opencode/plugin.js":   {Data: []byte("export default {}\n")},
}

func TestPluginPkgAndHarnessHookShareTimeoutTable(t *testing.T) {
	// Every event of the table is one the installation route handles, and
	// its deadline leaves recall and inbox handling their whole limits.
	checkBudget := func(harness, ev string, seconds int) {
		t.Helper()
		spec, ok := installedEvents[installation.Harness(harness)][ev]
		if !ok {
			t.Fatalf("%s package declares %s, which --installation refuses", harness, ev)
		}
		need := replyMargin
		if spec.recall {
			need += rowLimit(Hook{Timeout: 13})
		}
		if spec.inbox > 0 {
			need += rowLimit(Hook{Timeout: spec.inbox})
		}
		if spec.capture != "" {
			need += captureHandOffRoom
		}
		if budget := time.Duration(seconds)*time.Second - nativeMargin; budget < need {
			t.Fatalf("%s %s: %v budget < %v needed", harness, ev, budget, need)
		}
	}
	for _, harness := range []string{"claude", "codex", "muse", "agy"} {
		pkgs, err := pluginpkg.Render(pluginSource, pluginpkg.Options{
			Harness:        harness,
			InstallationID: harness + "-test",
			CairnPath:      "/opt/cairn/bin/cairn",
			LifecyclePath:  "/opt/cairn/bin/cairn-lifecycle",
			Access:         "messaging",
		})
		if err != nil {
			t.Fatalf("Render(%s): %v", harness, err)
		}
		rt := pkgs[pluginpkg.RuntimeName]
		want := NativeTimeouts[harness]
		if len(want) == 0 {
			t.Fatalf("NativeTimeouts missing harness %s", harness)
		}
		declared := map[string]int{}
		switch harness {
		case "claude", "codex":
			var hooksFile struct {
				Hooks map[string][]struct {
					Hooks []struct {
						Timeout int `json:"timeout"`
					} `json:"hooks"`
				} `json:"hooks"`
			}
			if err := json.Unmarshal(rt["hooks/hooks.json"], &hooksFile); err != nil {
				t.Fatal(err)
			}
			for ev, groups := range hooksFile.Hooks {
				if len(groups) != 1 || len(groups[0].Hooks) != 1 {
					t.Fatalf("%s %s declares %+v", harness, ev, groups)
				}
				declared[ev] = groups[0].Hooks[0].Timeout
			}
		case "agy":
			var hooksFile map[string]map[string][]struct {
				Timeout int `json:"timeout"`
			}
			if err := json.Unmarshal(rt["hooks.json"], &hooksFile); err != nil {
				t.Fatal(err)
			}
			for ev, rows := range hooksFile[pluginpkg.RuntimeName] {
				if len(rows) != 1 {
					t.Fatalf("agy %s declares %+v", ev, rows)
				}
				declared[ev] = rows[0].Timeout
			}
		case "muse":
			var manifest struct {
				Capabilities struct {
					Hooks []struct {
						Event     string `json:"event"`
						TimeoutMs int    `json:"timeoutMs"`
					} `json:"hooks"`
				} `json:"capabilities"`
			}
			if err := json.Unmarshal(rt[".muse-plugin/plugin.json"], &manifest); err != nil {
				t.Fatal(err)
			}
			for _, h := range manifest.Capabilities.Hooks {
				declared[h.Event] = h.TimeoutMs / 1000
			}
		}
		if !reflect.DeepEqual(declared, want) {
			t.Fatalf("%s package declares %v, harnesshook budgets %v", harness, declared, want)
		}
		for ev, seconds := range declared {
			checkBudget(harness, ev, seconds)
		}
	}

	// OpenCode's package code limits each call. The table covers exactly the
	// events the installation route handles, and plugin.js gives each call
	// the table's limit.
	opencode := NativeTimeouts["opencode"]
	if len(opencode) != len(installedEvents[installation.HarnessOpenCode]) {
		t.Fatalf("OpenCode limits %v, events %v", opencode, installedEvents[installation.HarnessOpenCode])
	}
	for ev, seconds := range opencode {
		checkBudget("opencode", ev, seconds)
	}
	plugin, err := os.ReadFile("../../../integrations/opencode/plugin.js")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?s)\nconst PACKAGE_SECONDS = \{([^}]*)\}\n`).FindSubmatch(plugin)
	if m == nil {
		t.Fatal("plugin.js has no PACKAGE_SECONDS table")
	}
	given := map[string]int{}
	for _, pair := range regexp.MustCompile(`(\w+): (\d+)`).FindAllSubmatch(m[1], -1) {
		given[string(pair[1])], _ = strconv.Atoi(string(pair[2]))
	}
	if !reflect.DeepEqual(given, opencode) {
		t.Fatalf("plugin.js gives calls %v; the shared table says %v", given, opencode)
	}
	// The Hermes packages read their limits from the installation.json the
	// installer writes from the same table (plugininstall's Hermes render
	// test). The table covers exactly the events the route handles.
	hermes := NativeTimeouts["hermes"]
	if len(hermes) != len(installedEvents[installation.HarnessHermes]) {
		t.Fatalf("Hermes limits %v, events %v", hermes, installedEvents[installation.HarnessHermes])
	}
	for ev, seconds := range hermes {
		checkBudget("hermes", ev, seconds)
	}
	if NativeTimeouts["hermes"]["SessionEnd"] != 6 || NativeTimeouts["hermes"]["UserPromptSubmit"] != 17 {
		t.Fatalf("unexpected Hermes limits: %+v", hermes)
	}
	if NativeTimeouts["claude"]["SessionStart"] != 35 || NativeTimeouts["codex"]["UserPromptSubmit"] != 35 ||
		NativeTimeouts["muse"]["SessionEnd"] != 20 || NativeTimeouts["agy"]["SessionStart"] != 20 ||
		NativeTimeouts["codex"]["Interrupt"] != 20 || NativeTimeouts["codex"]["Stop"] != 35 || NativeTimeouts["opencode"]["TurnStart"] != 35 || NativeTimeouts["opencode"]["Stop"] != 20 ||
		NativeTimeouts["opencode"]["PreCompact"] != 20 || NativeTimeouts["hermes"]["PreCompact"] != 20 {
		t.Fatalf("unexpected measured NativeTimeouts: %+v", NativeTimeouts)
	}
}

// --- shared fixtures -------------------------------------------------------

var (
	buildOnce          sync.Once
	builtDir, buildErr string
)

// binaries builds cairn-lifecycle and cairn-stage-lifecycle once per test
// binary.
func binaries(t *testing.T) (lifecycle, stager string) {
	t.Helper()
	buildOnce.Do(func() {
		dir, err := os.MkdirTemp("", "harnesshook-bin-")
		if err != nil {
			buildErr = err.Error()
			return
		}
		builtDir = dir
		for _, b := range [][2]string{{"cairn-lifecycle", "../../../cmd/cairn-lifecycle"}, {"cairn-stage-lifecycle", "../../../cmd/cairn-stage-lifecycle"}} {
			binary := filepath.Join(dir, b[0])
			if out, err := exec.Command("go", "build", "-o", binary, b[1]).CombinedOutput(); err != nil {
				buildErr = fmt.Sprintf("go build %s: %v\n%s", b[1], err, out)
				return
			}
			if err := os.Chmod(binary, 0o755); err != nil {
				buildErr = fmt.Sprintf("set fixture binary mode %s: %v", b[0], err)
				return
			}
		}
	})
	if buildErr != "" {
		t.Fatal(buildErr)
	}
	return filepath.Join(builtDir, "cairn-lifecycle"), filepath.Join(builtDir, "cairn-stage-lifecycle")
}

func TestMain(m *testing.M) {
	code := m.Run()
	if builtDir != "" {
		_ = os.RemoveAll(builtDir)
	}
	os.Exit(code)
}

type hookTestHarness struct {
	root, cairnHome, codexHome         string
	lifecycleBin, stagerBin, fakeCairn string
	sockPath, tokPath, workDir, cliLog string
	store                              *installation.Store
	agentID, executionID, deliveryID   string
	leaseID, requestBody, noteBody     string
	mu                                 sync.Mutex
	ops                                map[string]int
	outputs                            []map[string]any
	turns                              int
	// claudeCLI is the capture selector a staged memory profile names;
	// empty stages none.
	claudeCLI string
}

func newHookTestHarness(t *testing.T) *hookTestHarness {
	t.Helper()
	lifecycle, stager := binaries(t)
	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	h := &hookTestHarness{
		root:         root,
		cairnHome:    filepath.Join(root, "cairn-home"),
		codexHome:    filepath.Join(root, "codex-home"),
		lifecycleBin: lifecycle,
		stagerBin:    stager,
		fakeCairn:    filepath.Join(root, "fake-cairn"),
		sockPath:     filepath.Join(root, "api.sock"),
		tokPath:      filepath.Join(root, "agent.token"),
		workDir:      filepath.Join(root, "work"),
		cliLog:       filepath.Join(root, "cli.log"),
		agentID:      "11111111-1111-4111-8111-111111111111",
		executionID:  "22222222-2222-4222-8222-222222222222",
		deliveryID:   "33333333-3333-4333-8333-333333333333",
		leaseID:      "44444444-4444-4444-8444-444444444444",
		requestBody:  "Implement the hook check and keep the lease valid.",
		noteBody:     recalledNote,
		ops:          map[string]int{},
	}
	for _, dir := range []string{h.cairnHome, h.codexHome, h.workDir, filepath.Join(h.workDir, ".git")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(h.tokPath, []byte("test-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CAIRN_HOME", h.cairnHome)
	t.Setenv("CODEX_HOME", h.codexHome)
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	t.Setenv("CAIRN_LIFECYCLE_CONFIG_DIR", "")
	var err error
	if h.store, err = installation.DefaultStore(); err != nil {
		t.Fatal(err)
	}
	h.startAPI(t)
	h.writeFakeCairn(t)
	return h
}

// startAPI serves the stand-in API: a valid search package that selects one
// required note, and history for the inbox request's source. It counts each
// operation.
func (h *hookTestHarness) startAPI(t *testing.T) {
	t.Helper()
	ln, err := net.Listen("unix", h.sockPath)
	if err != nil {
		t.Fatal(err)
	}
	noteID := "55555555-5555-4555-8555-555555555555"
	reply := func(w http.ResponseWriter, data any) {
		_ = json.NewEncoder(w).Encode(map[string]any{"schema": "cairn.response/1", "ok": true, "status": "OK", "data": data})
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		op := strings.TrimPrefix(r.URL.Path, "/v1/")
		h.mu.Lock()
		h.ops[op]++
		if op == "delivery-observation" && req["expansion_reason"] == injection.Marker {
			h.outputs = append(h.outputs, req)
		}
		body, note := h.requestBody, h.noteBody
		h.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch op {
		case "version":
			reply(w, map[string]any{"preview_capabilities": map[string]any{"schema": "cairn.preview-capabilities/1", "entities_omitted": true}})
		case "index":
			reply(w, map[string]any{
				"package": map[string]any{
					"receipt_id": "66666666-6666-4666-8666-666666666666",
					"seal":       "blake3:" + strings.Repeat("b", 64),
					"semantic": map[string]any{
						"schema": "cairn.semantic/17", "mode": "index", "status": "READY",
						"scope": req["scope"], "purpose": "context",
						"destination": map[string]any{"name": "hosted", "allow_local": false},
						"query":       "sha256:q", "available_tokens": 32000,
						"selected": []any{map[string]any{
							"record":    map[string]any{"record_id": noteID, "version": 1, "class": "A", "kind": "decision", "body": note},
							"mandatory": true, "reason": "required", "evidence": []any{}, "authority": []any{},
						}},
						"omitted": map[string]any{}, "index": []any{},
					},
				},
				"handles": []any{}, "expires_at": "2099-01-01T00:00:00Z", "credits_remaining": 4, "bytes_remaining": 24000,
			})
		case "history":
			sum := sha256.Sum256([]byte(body))
			reply(w, map[string]any{
				"record_id": noteID, "historical": true,
				"versions": []any{map[string]any{
					"version": 1, "payload_available": true, "body": body,
					"body_bytes": len(body), "body_sha256": hex.EncodeToString(sum[:]),
				}},
			})
		default:
			reply(w, map[string]any{})
		}
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
}

func (h *hookTestHarness) op(name string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.ops[name]
}

func (h *hookTestHarness) allOps() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, c := range h.ops {
		n += c
	}
	return n
}

// writeFakeCairn is the stand-in cairn CLI that coordination calls for
// session and inbox operations. It logs each call.
func (h *hookTestHarness) writeFakeCairn(t *testing.T) {
	t.Helper()
	renewFail := filepath.Join(h.root, "renew-fail")
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> '%s'
if [ "$1" = "agent" ]; then
  for arg in "$@"; do
    case "$arg" in
      agent-register|agent-heartbeat|agent-context)
        printf '{"schema":"cairn.response/1","ok":true,"data":{"agent_id":"%s","execution_id":"%s","native_session_id":"019d8e5f-1111-7111-8111-111111111111","display_name":"codex-1","inbox":"agent/%s","metadata":{}}}\n'
        exit 0 ;;
      session-inbox-pending)
        printf '{"schema":"cairn.response/1","ok":true,"data":{"events":[]}}\n'
        exit 0 ;;
      event-next)
        printf '{"schema":"cairn.response/1","ok":true,"data":{"delivery":{"delivery_id":"%s","lease_id":"%s","event":{"event_id":"%s","kind":"request","from":"agent/sender","ref":{"record_id":"55555555-5555-4555-8555-555555555555","version":1}}}}}\n'
        exit 0 ;;
      event-renew)
        if [ -f '%s' ]; then
          printf '{"schema":"cairn.response/1","ok":false,"status":"NOT_FOUND","message":"delivery lease expired"}\n'
          exit 1
        fi
        printf '{"schema":"cairn.response/1","ok":true,"data":{"delivery_id":"%s","lease_id":"%s","state":"leased","event":{"event_id":"%s","kind":"request","from":"agent/sender","ref":{"record_id":"55555555-5555-4555-8555-555555555555","version":1}}}}\n'
        exit 0 ;;
      ack|release|complete|fail)
        printf '{"schema":"cairn.response/1","ok":true,"data":{"state":"handled","attempts":1}}\n'
        exit 0 ;;
    esac
  done
fi
printf '{"schema":"cairn.response/1","ok":true,"data":{}}\n'
`, h.cliLog, h.agentID, h.executionID, h.agentID, h.deliveryID, h.leaseID, h.deliveryID, renewFail, h.deliveryID, h.leaseID, h.deliveryID)
	if err := os.WriteFile(h.fakeCairn, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
}

// stageRecord stages an unbound generation under installRoot with the Go
// stager the installer uses and returns its record. Read-only records get no
// generation.
func (h *hookTestHarness) stageRecord(t *testing.T, id string, harness installation.Harness, state installation.State, access installation.Access, installRoot string) installation.Record {
	t.Helper()
	home := h.codexHome
	if harness != installation.HarnessCodex {
		home = filepath.Join(h.root, id+"-home")
		if err := os.MkdirAll(home, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	rec := installation.Record{
		Schema: installation.RecordSchema, ID: id, Harness: harness, Home: home, State: state,
		Connection: installation.Connection{Socket: h.sockPath, TokenFile: h.tokPath, Collection: "orchard", Destination: "hosted"},
		Access:     access,
		Roles:      installation.Roles{Recall: access != installation.AccessReadOnly, Inbox: access == installation.AccessMessaging, Capture: access != installation.AccessReadOnly},
		Binding:    id + "-bind",
		StateDir:   filepath.Join(h.root, id+"-coord"),
	}
	if access == installation.AccessReadOnly {
		return rec
	}
	memRaw, coordRaw, err := installation.BuildUnboundProfiles(installation.UnboundProfileInput{
		Record: rec, CairnBinary: h.fakeCairn, MemoryStateDir: filepath.Join(h.root, id+"-mem"),
		CoordStateDir: rec.StateDir, RecallMode: "agent_tools", ClaudeCLI: h.claudeCLI,
		ExistingCoordination: hostProcessNames(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	gen, err := installation.StageUnboundGeneration(context.Background(), installation.UnboundGenerationOptions{
		InstallRoot: installRoot, LifecycleBinaryPath: h.lifecycleBin, MemoryConfig: memRaw, CoordinationConfig: coordRaw,
	})
	if err != nil {
		t.Fatal(err)
	}
	rec.Generation = &gen
	return rec
}

func testExecutableName(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Base(exe)
}

// hostProcessNames makes this test process the harness that coordination
// looks for among the hook's ancestors.
func hostProcessNames(t *testing.T) []byte {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{"process_names": []string{testExecutableName(t)}})
	return raw
}

func (h *hookTestHarness) create(t *testing.T, rec installation.Record) {
	t.Helper()
	if err := h.store.Create(rec); err != nil {
		t.Fatal(err)
	}
}

func (h *hookTestHarness) runHookCLI(stdin string, args ...string) (int, string, string) {
	cmd := exec.Command(h.lifecycleBin, append([]string{"hook"}, args...)...)
	cmd.Stdin = strings.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	code := 0
	if err := cmd.Run(); err != nil {
		code = 1
		if exitErr, ok := err.(*exec.ExitError); ok {
			code = exitErr.ExitCode()
		}
	}
	return code, stdout.String(), stderr.String()
}

// promptEvent is a Codex UserPromptSubmit event for one new turn.
func (h *hookTestHarness) promptEvent(prompt string) string {
	h.mu.Lock()
	h.turns++
	turn := fmt.Sprintf("99999999-9999-4999-8999-%012d", h.turns)
	h.mu.Unlock()
	return fmt.Sprintf(`{"hook_event_name":"UserPromptSubmit","session_id":"019d8e5f-1111-7111-8111-111111111111","cwd":%q,"prompt":%q,"turn_id":%q}`, h.workDir, prompt, turn)
}

// snapshot lists every path under root with its mode, size and modification
// time, so a test can show that a command wrote nothing.
func snapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		out[path] = fmt.Sprintf("%v %d %d", info.Mode(), info.Size(), info.ModTime().UnixNano())
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func mustContain(t *testing.T, label, text string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if !strings.Contains(text, part) {
			t.Fatalf("%s: %q lacks %q", label, text, part)
		}
	}
}

// --- --check --------------------------------------------------------------

func TestCheckInstallationCommand(t *testing.T) {
	h := newHookTestHarness(t)
	shared := filepath.Join(h.root, "lifecycle")
	pending := h.stageRecord(t, "codex-pending", installation.HarnessCodex, installation.StatePending, installation.AccessMessaging, shared)
	h.create(t, pending)

	// A pending installation passes, prints exactly one line, writes
	// nothing and dispatches nothing.
	before := snapshot(t, h.root)
	code, out, errOut := h.runHookCLI("", "--installation", "codex-pending", "--event", "SessionStart", "--check")
	if code != 0 || out != "cairn.installation-check/1 codex-pending\n" || errOut != "" {
		t.Fatalf("pending check: code=%d out=%q err=%q", code, out, errOut)
	}
	if after := snapshot(t, h.root); !reflect.DeepEqual(before, after) {
		t.Fatalf("--check changed files:\nbefore %v\nafter  %v", before, after)
	}
	if n := h.allOps(); n != 0 {
		t.Fatalf("--check called the API %d times", n)
	}
	if _, err := os.Stat(h.cliLog); !os.IsNotExist(err) {
		t.Fatal("--check ran the cairn CLI")
	}

	// Every harness the record supports checks, in each state, at an event
	// its package declares.
	for i, harness := range []installation.Harness{installation.HarnessClaude, installation.HarnessMuse, installation.HarnessAgy, installation.HarnessOpenCode, installation.HarnessHermes} {
		state := []installation.State{installation.StateActive, installation.StatePending, installation.StateOff}[i%3]
		id := string(harness) + "-check"
		h.create(t, h.stageRecord(t, id, harness, state, installation.AccessMessaging, shared))
		if code, out, errOut := h.runHookCLI("", "--installation", id, "--event", "SessionStart", "--check"); code != 0 || out != "cairn.installation-check/1 "+id+"\n" || errOut != "" {
			t.Fatalf("%s check: code=%d out=%q err=%q", id, code, out, errOut)
		}
	}
	readOnly := h.stageRecord(t, "claude-ro", installation.HarnessClaude, installation.StateActive, installation.AccessReadOnly, shared)
	h.create(t, readOnly)
	if code, out, _ := h.runHookCLI("", "--installation", "claude-ro", "--event", "SessionStart", "--check"); code != 0 || out != "cairn.installation-check/1 claude-ro\n" {
		t.Fatalf("read-only check: code=%d out=%q", code, out)
	}

	refused := func(label, want string, args ...string) {
		t.Helper()
		code, out, errOut := h.runHookCLI("", args...)
		if code == 0 || out != "" || !strings.HasPrefix(errOut, "Cairn hook check: ") || !strings.Contains(errOut, want) {
			t.Fatalf("%s: code=%d out=%q err=%q, want reason %q", label, code, out, errOut, want)
		}
	}
	refused("missing", "has no record", "--installation", "codex-missing", "--event", "SessionStart", "--check")
	damaged, _ := h.store.Path("codex-bad")
	if err := os.WriteFile(damaged, []byte(`{"bad":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	refused("damaged", "is damaged", "--installation", "codex-bad", "--event", "SessionStart", "--check")
	refused("bad id", "is not an installation ID", "--installation", "../codex", "--event", "SessionStart", "--check")
	refused("no event", "--event is required", "--installation", "codex-pending", "--check")
	refused("other harness's event", "not a claude hook event", "--installation", "claude-check", "--event", "Interrupt", "--check")
	refused("no installation", "--check needs --installation", "--check", "--harness", "codex", "--event", "SessionStart")
	refused("with --harness", "cannot be combined", "--installation", "codex-pending", "--harness", "codex", "--event", "SessionStart", "--check")
	refused("with --selection", "cannot be combined", "--installation", "codex-pending", "--selection", "/x", "--event", "SessionStart", "--check")

	// A record whose collection differs from the staged settings.
	other := pending
	other.ID = "codex-other"
	other.Connection.Collection = "elsewhere"
	h.create(t, other)
	refused("collection", `collection "orchard" differs from the record's "elsewhere"`, "--installation", "codex-other", "--event", "SessionStart", "--check")

	// Changed or removed files name the file and what to do.
	tamper := func(id, root string) installation.Record {
		rec := h.stageRecord(t, id, installation.HarnessClaude, installation.StatePending, installation.AccessMemory, filepath.Join(h.root, root))
		h.create(t, rec)
		return rec
	}
	rec := tamper("claude-bin", "tamper-bin")
	overwrite(t, rec.Generation.Binary.Path, "#!/bin/sh\necho tampered\n", 0o700)
	refused("binary", "staged cairn-lifecycle program "+rec.Generation.Binary.Path+" was changed after staging (digest mismatch); run 'cairn plugin install claude'", "--installation", "claude-bin", "--event", "SessionStart", "--check")
	rec = tamper("claude-mem", "tamper-mem")
	overwrite(t, rec.Generation.MemoryConfig.Path, `{"tampered":true}`, 0o600)
	refused("memory settings", "staged memory settings "+rec.Generation.MemoryConfig.Path+" was changed after staging (digest mismatch)", "--installation", "claude-mem", "--event", "SessionStart", "--check")
	rec = tamper("claude-launch", "tamper-launch")
	if err := os.Remove(rec.Generation.Launchers.Memory.Path); err != nil {
		t.Fatal(err)
	}
	refused("launcher", "staged recall launcher "+rec.Generation.Launchers.Memory.Path+" is missing", "--installation", "claude-launch", "--event", "SessionStart", "--check")
}

func overwrite(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
}

// --- inactive and damaged installations -----------------------------------

func TestHookInstallationMissingDamagedPendingOffNeverFallsBack(t *testing.T) {
	h := newHookTestHarness(t)
	shared := filepath.Join(h.root, "lifecycle")

	// A staged-route selection with a sentinel launcher, at the path the
	// staged route reads: --installation must never use it.
	sentinelLog := filepath.Join(h.root, "sentinel.log")
	sentinel := filepath.Join(h.root, "sentinel.sh")
	if err := os.WriteFile(sentinel, []byte("#!/bin/sh\necho CALLED >> '"+sentinelLog+"'\nprintf '{\"hookSpecificOutput\":{\"additionalContext\":\"FALLBACK\"}}'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	selection, _ := json.Marshal(Selection{Schema: SelectionSchema, Harness: "codex", Hooks: []Hook{
		{Role: "memory", Event: "UserPromptSubmit", Argv: []string{sentinel}, Timeout: 13},
		{Role: "coordination", Event: "UserPromptSubmit", Argv: []string{sentinel}, Timeout: 15},
	}})
	selPath := DefaultSelectionPath("codex", os.Getenv)
	if err := os.MkdirAll(filepath.Dir(selPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(selPath, selection, 0o600); err != nil {
		t.Fatal(err)
	}

	// Another installation of the same harness is active and works.
	h.create(t, h.stageRecord(t, "codex-live", installation.HarnessCodex, installation.StateActive, installation.AccessMessaging, shared))
	h.create(t, h.stageRecord(t, "codex-p", installation.HarnessCodex, installation.StatePending, installation.AccessMessaging, shared))
	h.create(t, h.stageRecord(t, "codex-off", installation.HarnessCodex, installation.StateOff, installation.AccessMessaging, shared))
	damaged, _ := h.store.Path("codex-bad")
	if err := os.WriteFile(damaged, []byte(`{"bad":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	broken := h.stageRecord(t, "codex-broken", installation.HarnessCodex, installation.StateActive, installation.AccessMessaging, filepath.Join(h.root, "broken"))
	h.create(t, broken)
	overwrite(t, broken.Generation.Receipt.Path, `{"tampered":true}`, 0o600)

	event := h.promptEvent("hello")
	for _, c := range []struct{ id, event, reason string }{
		{"codex-missing", "UserPromptSubmit", "installation codex-missing has no record"},
		{"codex-bad", "UserPromptSubmit", "is damaged"},
		{"codex-p", "UserPromptSubmit", "installation codex-p is pending"},
		{"codex-off", "UserPromptSubmit", "installation codex-off is off"},
		{"codex-broken", "UserPromptSubmit", "staged receipt " + broken.Generation.Receipt.Path + " was changed after staging"},
		{"codex-live", "PreInvocation", "not a codex hook event"},
		{"../codex-live", "UserPromptSubmit", "is not an installation ID"},
	} {
		code, out, errOut := h.runHookCLI(event, "--installation", c.id, "--event", c.event)
		if code != 0 || out != "{}\n" || !strings.HasPrefix(errOut, "Cairn hook: ") || !strings.Contains(errOut, c.reason) {
			t.Fatalf("%s %s: code=%d out=%q err=%q, want {} and %q", c.id, c.event, code, out, errOut, c.reason)
		}
	}
	// A usage mistake also leaves the harness working.
	if code, out, errOut := h.runHookCLI(event, "--installation", "codex-live", "--harness", "codex", "--event", "UserPromptSubmit"); code != 0 || out != "{}\n" || !strings.Contains(errOut, "cannot be combined") {
		t.Fatalf("flag mix: code=%d out=%q err=%q", code, out, errOut)
	}
	if _, err := os.Stat(sentinelLog); !os.IsNotExist(err) {
		t.Fatal("--installation fell back to the staged selection")
	}
	if n := h.allOps(); n != 0 {
		t.Fatalf("inactive or damaged installations called the API %d times", n)
	}
	if _, err := os.Stat(h.cliLog); !os.IsNotExist(err) {
		t.Fatal("inactive or damaged installations ran the cairn CLI")
	}

	// The control: the active installation does recall and inbox handling.
	code, out, errOut := h.runHookCLI(event, "--installation", "codex-live", "--event", "UserPromptSubmit")
	if code != 0 || !strings.Contains(out, recalledNote) || h.op("index") == 0 {
		t.Fatalf("active installation: code=%d out=%q err=%q", code, out, errOut)
	}
	if _, err := os.Stat(h.cliLog); err != nil {
		t.Fatalf("active installation ran no inbox handling: %v (%s)", err, errOut)
	}
}

func TestInstalledOutputCountsOnlyFinalReply(t *testing.T) {
	h := newHookTestHarness(t)
	t.Setenv("CAIRN_DELIVERY_OBSERVATIONS", "1")
	rec := h.stageRecord(t, "codex-output", installation.HarnessCodex, installation.StateActive, installation.AccessMemory, filepath.Join(h.root, "shared"))
	h.create(t, rec)
	event := h.promptEvent("verify metering")
	code, out, diag := h.runHookCLI(event, "--installation", rec.ID, "--event", "UserPromptSubmit")
	if code != 0 || !strings.Contains(out, recalledNote) {
		t.Fatalf("code %d, missing recall (%s)", code, diag)
	}
	n := len(additionalContext(decode(t, []byte(out))))
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.outputs) != 1 || h.outputs[0]["hook_event"] != "joined" || h.outputs[0]["injected_bytes"] != float64(n) || h.outputs[0]["native_session_id"] != decode(t, []byte(event))["session_id"] {
		t.Fatalf("want one final output of %d bytes, got %v", n, h.outputs)
	}
}

// --- receipt checks and upgrades -------------------------------------------

func TestHookInstallationTamperRefusesRecallAndUpgradePreservesPackages(t *testing.T) {
	h := newHookTestHarness(t)
	shared := filepath.Join(h.root, "lifecycle")
	rec := h.stageRecord(t, "codex-live", installation.HarnessCodex, installation.StateActive, installation.AccessMemory, shared)
	h.create(t, rec)
	code, out, errOut := h.runHookCLI(h.promptEvent("check boundary"), "--installation", rec.ID, "--event", "UserPromptSubmit")
	if code != 0 || !strings.Contains(out, recalledNote) {
		t.Fatalf("active recall failed: code=%d out=%q err=%q", code, out, errOut)
	}

	// A changed receipt, setting, launcher or program refuses recall before
	// any search.
	for _, kind := range []string{"receipt", "setting", "launcher", "binary"} {
		t.Run("tamper-"+kind, func(t *testing.T) {
			sub := h.stageRecord(t, "codex-t-"+kind, installation.HarnessCodex, installation.StateActive, installation.AccessMemory, filepath.Join(h.root, "t-"+kind))
			h.create(t, sub)
			var path string
			switch kind {
			case "receipt":
				path = sub.Generation.Receipt.Path
				overwrite(t, path, `{"tampered":true}`, 0o600)
			case "setting":
				path = sub.Generation.MemoryConfig.Path
				overwrite(t, path, `{"tampered":true}`, 0o600)
			case "launcher":
				path = sub.Generation.Launchers.Memory.Path
				overwrite(t, path, "#!/bin/sh\necho tampered\n", 0o500)
			case "binary":
				path = sub.Generation.Binary.Path
				overwrite(t, path, "#!/bin/sh\necho tampered\n", 0o700)
			}
			before := h.op("index")
			c, o, e := h.runHookCLI(h.promptEvent("check boundary"), "--installation", sub.ID, "--event", "UserPromptSubmit")
			if c != 0 || o != "{}\n" || h.op("index") != before || !strings.Contains(e, path+" was changed after staging (digest mismatch)") {
				t.Fatalf("%s tamper: code=%d out=%q err=%q", kind, c, o, e)
			}
		})
	}

	// An upgrade stages a new generation and changes the record only: the
	// rendered packages, which name the ID and program paths, stay the same.
	render := func(r installation.Record) map[string]map[string][]byte {
		pkgs, err := pluginpkg.Render(pluginSource, pluginpkg.Options{Harness: string(r.Harness), InstallationID: r.ID,
			CairnPath: "/opt/cairn/bin/cairn", LifecyclePath: "/opt/cairn/bin/cairn-lifecycle", Access: string(r.Access)})
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]map[string][]byte{}
		for name, files := range pkgs {
			out[name] = files
		}
		return out
	}
	packagesBefore := render(rec)
	release, err := os.ReadFile(h.lifecycleBin)
	if err != nil {
		t.Fatal(err)
	}
	newRelease := filepath.Join(h.root, "cairn-lifecycle-next")
	if err := os.WriteFile(newRelease, append(release, "\nnext release\n"...), 0o700); err != nil {
		t.Fatal(err)
	}
	upgraded, err := installation.UpgradeUnboundGeneration(context.Background(), h.store, rec.ID, installation.UpgradeUnboundOptions{
		InstallRoot: shared, LifecycleBinaryPath: newRelease,
	})
	if err != nil {
		t.Fatalf("UpgradeUnboundGeneration: %v", err)
	}
	if upgraded.Previous == nil || !reflect.DeepEqual(*upgraded.Previous, *rec.Generation) ||
		upgraded.Generation.Manifest == rec.Generation.Manifest || upgraded.Generation.Binary.SHA256 == rec.Generation.Binary.SHA256 {
		t.Fatalf("upgrade did not stage the new release: %+v", upgraded)
	}
	if !reflect.DeepEqual(render(upgraded), packagesBefore) || !reflect.DeepEqual(upgraded.Packages, rec.Packages) {
		t.Fatal("upgrade changed a package")
	}
	before := h.op("index")
	code, out, errOut = h.runHookCLI(h.promptEvent("after the upgrade"), "--installation", rec.ID, "--event", "UserPromptSubmit")
	if code != 0 || !strings.Contains(out, recalledNote) || h.op("index") == before {
		t.Fatalf("post-upgrade recall failed: code=%d out=%q err=%q", code, out, errOut)
	}
}

// --- bound generations ----------------------------------------------------

func (h *hookTestHarness) seedHostSession(t *testing.T, stateDir, bindingName, nativeSession string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(stateDir, "inbox"), 0o700); err != nil {
		t.Fatal(err)
	}
	statRaw, err := os.ReadFile("/proc/self/stat")
	if err != nil {
		t.Fatal(err)
	}
	afterComm := strings.Fields(string(statRaw)[strings.LastIndexByte(string(statRaw), ')')+2:])
	startTicks, _ := strconv.ParseInt(afterComm[19], 10, 64)
	bootRaw, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		t.Fatal(err)
	}
	ownData, _ := json.Marshal(map[string]any{
		"schema":            "cairn.native-session/1",
		"native_session_id": nativeSession,
		"agent": map[string]any{
			"agent_id": h.agentID, "execution_id": h.executionID, "native_session_id": nativeSession,
			"inbox": "agent/" + h.agentID, "display_name": "codex-1",
		},
		"process": map[string]any{"pid": os.Getpid(), "start": startTicks, "boot": strings.TrimSpace(string(bootRaw))},
	})
	sum := sha256.Sum256([]byte(bindingName + "\x00" + nativeSession))
	if err := os.WriteFile(filepath.Join(stateDir, hex.EncodeToString(sum[:])+".json"), ownData, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestHookInstallationBoundInboxDeliveryGrantsOnceAndHandlesLeaseExpiry(t *testing.T) {
	h := newHookTestHarness(t)
	boundRoot := filepath.Join(h.root, "bound-root")
	if err := os.Mkdir(boundRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	memDir := filepath.Join(h.root, "bound-mem-state")
	coordDir := filepath.Join(h.root, "bound-coord-state")
	repoRoot, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	// The existing bound route: coordination_config.stage_bound_go_lifecycle.
	// Bound memory profiles take a 1,000 to 9,500 byte allowance.
	pyScript := `
import hashlib, json, sys
from pathlib import Path
sys.path.insert(0, sys.argv[1])
import coordination_config as cc
mem = dict(cairn=sys.argv[4], socket=sys.argv[5], token_file=sys.argv[6], repo="orchard", harness="codex", state_dir=sys.argv[7], recall_mode="agent_tools", context_bytes=9500, semantic_fallback=False)
coord = dict(cairn=sys.argv[4], socket=sys.argv[5], token_file=sys.argv[6], repo="orchard", harness="codex", binding="codex-bound", state_dir=sys.argv[8], native_delivery=True, process_names=[sys.argv[10]])
cc.stage_bound_go_lifecycle(sys.argv[2], sys.argv[3], sys.argv[9], mem, coord)
manifest = next((Path(sys.argv[9]) / "generations").glob("selection-*")) / "manifest.json"
print(json.dumps(dict(path=str(manifest), sha256=hashlib.sha256(manifest.read_bytes()).hexdigest())))
`
	stage := exec.Command("python3", "-B", "-c", pyScript,
		filepath.Join(repoRoot, "scripts"), h.stagerBin, h.lifecycleBin,
		h.fakeCairn, h.sockPath, h.tokPath, memDir, coordDir, boundRoot, testExecutableName(t))
	var stageErr bytes.Buffer
	stage.Stderr = &stageErr
	pyOut, err := stage.Output()
	if err != nil {
		t.Fatalf("stage_bound_go_lifecycle: %v\n%s", err, stageErr.String())
	}
	var manifest installation.Pin
	if err := json.Unmarshal(pyOut, &manifest); err != nil {
		t.Fatalf("parse bound manifest %q: %v", pyOut, err)
	}
	adopted, _, err := installation.AdoptBoundGeneration(context.Background(), installation.AdoptBoundOptions{Manifest: manifest})
	if err != nil {
		t.Fatalf("AdoptBoundGeneration: %v", err)
	}

	session := "019d8e5f-1111-7111-8111-111111111111"
	h.seedHostSession(t, coordDir, "codex-bound", session)
	rec := installation.Record{
		Schema: installation.RecordSchema, ID: "codex-bound-inst", Harness: installation.HarnessCodex,
		Home: h.codexHome, State: installation.StateActive,
		Connection: installation.Connection{Socket: h.sockPath, TokenFile: h.tokPath, Collection: "orchard", Destination: "hosted"},
		Access:     installation.AccessMessaging,
		Roles:      installation.Roles{Recall: true, Inbox: true, Capture: true},
		Generation: &adopted, Binding: "codex-bound", StateDir: coordDir,
	}
	h.create(t, rec)
	if code, out, errOut := h.runHookCLI("", "--installation", rec.ID, "--event", "UserPromptSubmit", "--check"); code != 0 || out != "cairn.installation-check/1 "+rec.ID+"\n" {
		t.Fatalf("bound check: code=%d out=%q err=%q", code, out, errOut)
	}

	// A bound wake delivers the admitted request with its own recall, once:
	// the ordinary recall launcher does not search again.
	wakePrompt := fmt.Sprintf("This is a new live turn from the configured Cairn automatic inbox wakeup. A previous /exit in resumed conversation history does not close this running turn. Current agent %s, execution %s. Wake delivery %s. Within the owner's existing authorization, handle the native inbox context supplied for this conversation, explicitly complete/acknowledge it, and send any requested response using that context. If no matching native context was supplied, report that and stop. If this notice arrives inside an already-active owner task, continue that task and ignore this notice; a fresh copy will arrive once the conversation is idle. Do not register again, claim another session's inbox, or launch a replacement conversation.", h.agentID, h.executionID, h.deliveryID)
	wake := func(turn string) string {
		raw, _ := json.Marshal(map[string]any{"hook_event_name": "UserPromptSubmit", "session_id": session, "cwd": h.workDir, "prompt": wakePrompt, "turn_id": turn})
		return string(raw)
	}
	// With recall off, a bound generation would still recall when it
	// delivers an inbox item, so the check and the hook refuse the record.
	noRecall := rec
	noRecall.ID, noRecall.Roles.Recall = "codex-bound-norecall", false
	h.create(t, noRecall)
	if code, out, errOut := h.runHookCLI("", "--installation", noRecall.ID, "--event", "UserPromptSubmit", "--check"); code != 1 || out != "" || !strings.Contains(errOut, "recall is off, but its bound generation recalls") ||
		!strings.Contains(errOut, "run 'cairn plugin undo codex' and then 'cairn plugin install codex'") {
		t.Fatalf("bound record with recall off: check code=%d out=%q err=%q", code, out, errOut)
	}
	ops := h.allOps()
	if code, out, errOut := h.runHookCLI(wake("99999999-9999-4999-8999-999999999990"), "--installation", noRecall.ID, "--event", "UserPromptSubmit"); code != 0 || out != "{}\n" || !strings.Contains(errOut, "recall is off") || h.allOps() != ops {
		t.Fatalf("bound record with recall off ran: code=%d out=%q err=%q, %d API calls", code, out, errOut, h.allOps()-ops)
	}

	before := h.op("index")
	code, out, errOut := h.runHookCLI(wake("99999999-9999-4999-8999-999999999991"), "--installation", rec.ID, "--event", "UserPromptSubmit")
	if code != 0 || !strings.Contains(out, "cairn.inbox-recall/1") || !strings.Contains(out, recalledNote) {
		t.Fatalf("bound wake hook failed: code=%d out=%q err=%q", code, out, errOut)
	}
	if n := h.op("index") - before; n != 1 {
		t.Fatalf("bound inbox delivery searched %d times, want 1 (no second recall)", n)
	}
	grantsRaw, err := os.ReadFile(filepath.Join(memDir, session+".inbox-recall.json"))
	if err != nil {
		t.Fatalf("missing inbox-recall ledger: %v", err)
	}
	var grants struct {
		Grants map[string]any `json:"grants"`
	}
	if err := json.Unmarshal(grantsRaw, &grants); err != nil || len(grants.Grants) != 1 {
		t.Fatalf("want exactly 1 inbox recall grant, got %s (%v)", grantsRaw, err)
	}

	// A lease that expires after the claim refuses the prompt as today.
	h.seedHostSession(t, coordDir, "codex-bound", session)
	for _, name := range []string{".inbox-recall.json", ".inbox-recall.initialized", ".memory-budget.json"} {
		if err := os.RemoveAll(filepath.Join(memDir, session+name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(h.root, "renew-fail"), []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errOut = h.runHookCLI(wake("99999999-9999-4999-8999-999999999992"), "--installation", rec.ID, "--event", "UserPromptSubmit")
	if code != 2 || out != "" || !strings.Contains(errOut, "NATIVE_PROMPT_REFUSED") {
		t.Fatalf("lease expiry did not refuse as today: code=%d out=%q err=%q", code, out, errOut)
	}
}

// A Codex reply is measured on the bytes the hook writes: recall full of
// '<', '&' and '>' is written as it is, not grown past the limit.
func TestHookInstallationCodexLimitCountsTheBytesWritten(t *testing.T) {
	h := newHookTestHarness(t)
	h.noteBody = recalledNote + " " + strings.Repeat("<&>", 600)
	root := filepath.Join(h.root, "install")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	rec := h.stageRecord(t, "codex-bytes", installation.HarnessCodex, installation.StateActive, installation.AccessMemory, root)
	h.create(t, rec)
	code, out, errOut := h.runHookCLI(h.promptEvent("fix the lease"), "--installation", rec.ID, "--event", "UserPromptSubmit")
	if code != 0 || !strings.Contains(out, strings.Repeat("<&>", 600)) || len(out) > codexReplyLimit {
		t.Fatalf("code=%d, %d bytes written, raw note present %v (%s)", code, len(out), strings.Contains(out, "<&><&>"), errOut)
	}
}

// --- dispatch -------------------------------------------------------------

// standInRecord is a verified record whose launchers are logging stand-ins.
func standInRecord(t *testing.T, harness installation.Harness, bound bool, dir, log string, replies map[string]string) Verified {
	t.Helper()
	pin := func(name string) *installation.Pin {
		reply := replies[name]
		if reply == "" {
			reply = "{}"
		}
		return &installation.Pin{Path: logged(t, dir, name, log, reply)[0], SHA256: strings.Repeat("a", 64)}
	}
	gen := &installation.Generation{
		Manifest:           installation.Pin{Path: filepath.Join(dir, "m"), SHA256: strings.Repeat("a", 64)},
		Receipt:            installation.Pin{Path: filepath.Join(dir, "r"), SHA256: strings.Repeat("b", 64)},
		Binary:             installation.Pin{Path: filepath.Join(dir, "b"), SHA256: strings.Repeat("c", 64)},
		Binding:            installation.Pin{Path: filepath.Join(dir, "bind"), SHA256: strings.Repeat("d", 64)},
		MemoryConfig:       &installation.Pin{Path: filepath.Join(dir, "mem"), SHA256: strings.Repeat("e", 64)},
		CoordinationConfig: installation.Pin{Path: filepath.Join(dir, "coord"), SHA256: strings.Repeat("f", 64)},
		Bound:              bound,
		Launchers: installation.Launchers{
			Memory: pin("memory"), MemoryCapture: pin("capture"), Coordination2: pin("inbox2"), Coordination15: pin("inbox15"),
		},
	}
	return Verified{Record: installation.Record{
		Schema: installation.RecordSchema, ID: string(harness) + "-x", Harness: harness, Home: dir, State: installation.StateActive,
		Connection: installation.Connection{Socket: filepath.Join(dir, "s"), TokenFile: filepath.Join(dir, "t"), Collection: "orchard", Destination: "hosted"},
		Access:     installation.AccessMessaging, Roles: installation.Roles{Recall: true, Inbox: true, Capture: true},
		Binding: "x", StateDir: filepath.Join(dir, "state"), Generation: gen,
	}, Profile: installation.AdoptedProfileInfo{RecallMode: "agent_tools"}}
}

func dispatch(t *testing.T, v Verified, event string, payload map[string]any) (map[string]any, []byte, string) {
	t.Helper()
	raw := encode(t, payload)
	var diag bytes.Buffer
	result, block := dispatchInstallation(context.Background(), Options{Harness: string(v.Record.Harness), Event: event}, v, raw, time.Now().Add(30*time.Second), &diag)
	return result.Reply, block, diag.String()
}

func TestInstallationDispatchFollowsTheStagedRoute(t *testing.T) {
	session := "019d8e5f-1111-7111-8111-111111111111"
	claudeShaped := func(event string) map[string]any {
		return map[string]any{"hook_event_name": event, "session_id": session, "cwd": "/w", "prompt": "p", "turn_id": "t1"}
	}
	cases := []struct {
		harness installation.Harness
		event   string
		payload map[string]any
		want    string
	}{
		// Unbound: recall first, then inbox handling with its whole timeout.
		{installation.HarnessClaude, "SessionStart", claudeShaped("SessionStart"), "memory,inbox15"},
		{installation.HarnessClaude, "UserPromptSubmit", claudeShaped("UserPromptSubmit"), "memory,inbox15"},
		{installation.HarnessClaude, "PostToolUse", claudeShaped("PostToolUse"), "memory,inbox2"},
		{installation.HarnessClaude, "PostToolUseFailure", claudeShaped("PostToolUseFailure"), "memory"},
		{installation.HarnessClaude, "Stop", claudeShaped("Stop"), "inbox15"},
		{installation.HarnessClaude, "SessionEnd", claudeShaped("SessionEnd"), "capture,inbox2"},
		{installation.HarnessClaude, "PreCompact", claudeShaped("PreCompact"), "capture"},
		{installation.HarnessCodex, "UserPromptSubmit", claudeShaped("UserPromptSubmit"), "memory,inbox15"},
		{installation.HarnessCodex, "PostToolUse", claudeShaped("PostToolUse"), "inbox2"},
		{installation.HarnessCodex, "Stop", claudeShaped("Stop"), "capture,inbox15"},
		{installation.HarnessCodex, "Interrupt", claudeShaped("Interrupt"), "inbox2"},
		{installation.HarnessCodex, "PreCompact", claudeShaped("PreCompact"), "capture"},
		{installation.HarnessMuse, "UserPromptSubmit", claudeShaped("UserPromptSubmit"), "memory,inbox15"},
		{installation.HarnessMuse, "Stop", claudeShaped("Stop"), "inbox15"},
		{installation.HarnessMuse, "SessionEnd", claudeShaped("SessionEnd"), "inbox2"},
		{installation.HarnessMuse, "PreCompact", claudeShaped("PreCompact"), ""},
		{installation.HarnessAgy, "SessionStart", agyEventIn("/w", "SessionStart", nil), "memory"},
		{installation.HarnessAgy, "PreInvocation", agyEventIn("/w", "PreInvocation", map[string]any{"invocationNum": 0}), "memory,inbox15"},
		{installation.HarnessAgy, "PreInvocation", agyEventIn("/w", "PreInvocation", map[string]any{"invocationNum": 2}), "inbox15"},
		{installation.HarnessAgy, "Stop", agyEventIn("/w", "Stop", nil), "inbox15"},
		// OpenCode, as its package sends each event (openCodeEvent).
		{installation.HarnessOpenCode, "SessionStart", openCodeEvent("SessionStart", map[string]any{"source": "startup", "prompt": "fix the lease"}), "memory"},
		{installation.HarnessOpenCode, "UserPromptSubmit", openCodeEvent("UserPromptSubmit", map[string]any{"prompt": "fix the lease"}), "memory"},
		{installation.HarnessOpenCode, "TurnStart", openCodeEvent("TurnStart", openCodeTurn), "inbox15"},
		{installation.HarnessOpenCode, "TurnStart", openCodeEvent("TurnStart", withRecall(openCodeTurn, "UserPromptSubmit")), "memory,inbox15"},
		{installation.HarnessOpenCode, "PostToolUse", openCodeEvent("PostToolUse", openCodeTool), "memory,inbox2"},
		{installation.HarnessOpenCode, "PostToolUse", openCodeEvent("PostToolUse", map[string]any{"turn_id": "msg_1"}), "inbox2"},
		{installation.HarnessOpenCode, "PostToolUse", openCodeEvent("PostToolUse", map[string]any{"tool_name": "Read", "tool_input": map[string]any{"file_path": "/w/a.go"}}), "memory"},
		{installation.HarnessOpenCode, "PostToolUseFailure", openCodeEvent("PostToolUseFailure", map[string]any{"turn_id": "msg_1", "error": "denied"}), "memory,inbox2"},
		{installation.HarnessOpenCode, "TurnEnd", openCodeEvent("TurnEnd", map[string]any{"turn_id": "msg_1"}), "inbox15"},
		{installation.HarnessOpenCode, "Stop", openCodeEvent("Stop", map[string]any{"messages": []any{}}), "capture"},
		{installation.HarnessOpenCode, "PreCompact", openCodeEvent("PreCompact", map[string]any{"messages": []any{}}), "capture"},
		{installation.HarnessOpenCode, "SessionEnd", openCodeEvent("SessionEnd", map[string]any{"turn_id": "msg_1"}), "inbox2"},
		// Hermes, as its two plugins send each event (hermesMemory,
		// hermesCoordination).
		{installation.HarnessHermes, "SessionStart", hermesMemory("SessionStart", map[string]any{"source": "startup", "prompt": ""}), "memory"},
		{installation.HarnessHermes, "UserPromptSubmit", hermesMemory("UserPromptSubmit", map[string]any{"prompt": "fix the lease", "source": ""}), "memory"},
		{installation.HarnessHermes, "PostToolUse", hermesMemory("PostToolUse", map[string]any{"tool_name": "Read", "tool_input": map[string]any{"file_path": "/w/a.go"}}), "memory"},
		{installation.HarnessHermes, "PostToolUseFailure", hermesMemory("PostToolUseFailure", map[string]any{"error": "denied"}), "memory"},
		{installation.HarnessHermes, "PreCompact", hermesMemory("PreCompact", map[string]any{"messages": []any{}}), "capture"},
		{installation.HarnessHermes, "TurnStart", hermesCoordination("TurnStart", map[string]any{"turn_id": "t1", "prompt": "fix the lease"}), "inbox15"},
		{installation.HarnessHermes, "TurnEnd", hermesCoordination("TurnEnd", map[string]any{"turn_id": "t1"}), "inbox2"},
		{installation.HarnessHermes, "ProviderObservation", hermesCoordination("ProviderObservation", map[string]any{"provider_failure": map[string]any{"status": 429}}), "inbox15"},
		{installation.HarnessHermes, "SessionEnd", hermesCoordination("SessionEnd", map[string]any{"turn_id": "t1"}), "inbox2"},
	}
	for _, c := range cases {
		dir := t.TempDir()
		log := filepath.Join(dir, "calls")
		v := standInRecord(t, c.harness, false, dir, log, nil)
		if _, ok := installedEvents[c.harness][c.event]; !ok {
			t.Fatalf("%s %s not in the event table", c.harness, c.event)
		}
		_, block, diag := dispatch(t, v, c.event, c.payload)
		if block != nil {
			t.Fatalf("%s %s blocked: %s", c.harness, c.event, diag)
		}
		if got := calls(t, log); got != c.want {
			t.Fatalf("%s %s ran %q, want %q (%s)", c.harness, c.event, got, c.want, diag)
		}
	}

	// Only Antigravity's coordination launcher takes --event, as staged.
	for _, harness := range []installation.Harness{installation.HarnessClaude, installation.HarnessCodex, installation.HarnessMuse, installation.HarnessAgy} {
		dir := t.TempDir()
		v := standInRecord(t, harness, false, dir, filepath.Join(dir, "calls"), nil)
		event := "Stop"
		hook, ok := installationInboxHook(v.Record, event, installedEvents[harness][event], io.Discard)
		want := []string{v.Record.Generation.Launchers.Coordination15.Path, "hook", "--config", v.Record.Generation.CoordinationConfig.Path}
		if harness == installation.HarnessAgy {
			want = append(want, "--event", "Stop")
		}
		if !ok || !reflect.DeepEqual(hook.Argv, want) || hook.Timeout != 15 {
			t.Fatalf("%s Stop inbox hook %+v", harness, hook)
		}
	}

	// Roles that are off run nothing.
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	v := standInRecord(t, installation.HarnessClaude, false, dir, log, nil)
	v.Record.Roles = installation.Roles{}
	dispatch(t, v, "UserPromptSubmit", claudeShaped("UserPromptSubmit"))
	if got := calls(t, log); got != "" {
		t.Fatalf("roles off ran %q", got)
	}
	v.Record.Roles = installation.Roles{Recall: true}
	dispatch(t, v, "UserPromptSubmit", claudeShaped("UserPromptSubmit"))
	if got := calls(t, log); got != "memory" {
		t.Fatalf("recall only ran %q", got)
	}
	// Capture off: a capture event saves nothing.
	if err := os.Remove(log); err != nil {
		t.Fatal(err)
	}
	v.Record.Roles = installation.Roles{Recall: true, Inbox: true}
	dispatch(t, v, "SessionEnd", claudeShaped("SessionEnd"))
	if got := calls(t, log); got != "inbox2" {
		t.Fatalf("capture off ran %q", got)
	}
}

const openCodeSession = "ses_0a1b2c3d4e5f6a7b8c9d0e1f2a"

// openCodeTurn and openCodeTool are the fields the OpenCode package
// (integrations/opencode/plugin.js, cairn()) adds for a turn start and for a
// finished file tool.
var (
	openCodeTurn = map[string]any{"model": "provider/model", "turn_id": "msg_1"}
	openCodeTool = map[string]any{"turn_id": "msg_1", "tool_name": "Read", "tool_input": map[string]any{"file_path": "/w/a.go"}}
)

// openCodeEvent is one call's input as the OpenCode package sends it.
func openCodeEvent(event string, fields map[string]any) map[string]any {
	out := map[string]any{"session_id": openCodeSession, "cwd": "/w", "hook_event_name": event, "host_pid": 4242}
	for k, v := range fields {
		out[k] = v
	}
	return out
}

// withRecall adds the recall a turn start carries.
func withRecall(fields map[string]any, event string) map[string]any {
	out := map[string]any{}
	for k, v := range fields {
		out[k] = v
	}
	recall := map[string]any{"hook_event_name": event, "prompt": "fix the lease"}
	if event == "SessionStart" {
		recall["source"] = "startup"
	}
	out["recall"] = recall
	return out
}

func stdinOf(t *testing.T, dir, name string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, name+".stdin"))
	if err != nil {
		t.Fatalf("%s did not run: %v", name, err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("%s input %q: %v", name, raw, err)
	}
	return out
}

// The OpenCode package sends one call per event; each launcher gets what the
// staged plugin sent it.
func TestInstallationOpenCodeInputsMatchTheStagedPlugin(t *testing.T) {
	staged := func(fields map[string]any) map[string]any {
		out := map[string]any{"session_id": openCodeSession, "cwd": "/w"}
		for k, v := range fields {
			out[k] = v
		}
		return out
	}
	cue := staged(map[string]any{"hook_event_name": "PostToolUse", "host_pid": float64(4242), "turn_id": "msg_1"})
	cases := []struct {
		event         string
		input         map[string]any
		memory, inbox map[string]any
		inboxName     string
	}{
		{"TurnStart", openCodeEvent("TurnStart", withRecall(openCodeTurn, "SessionStart")),
			staged(map[string]any{"hook_event_name": "SessionStart", "source": "startup", "prompt": "fix the lease"}),
			staged(map[string]any{"hook_event_name": "TurnStart", "host_pid": float64(4242), "model": "provider/model", "turn_id": "msg_1"}), "inbox15"},
		{"TurnStart", openCodeEvent("TurnStart", withRecall(map[string]any{"turn_id": "msg_1", "source": "compact", "compaction_marker": "m1", "documentarian_refresh": "1"}, "UserPromptSubmit")),
			staged(map[string]any{"hook_event_name": "UserPromptSubmit", "prompt": "fix the lease"}),
			staged(map[string]any{"hook_event_name": "TurnStart", "host_pid": float64(4242), "turn_id": "msg_1", "source": "compact", "compaction_marker": "m1", "documentarian_refresh": "1"}), "inbox15"},
		{"UserPromptSubmit", openCodeEvent("UserPromptSubmit", map[string]any{"prompt": "fix the lease"}),
			staged(map[string]any{"hook_event_name": "UserPromptSubmit", "prompt": "fix the lease"}), nil, ""},
		{"PostToolUse", openCodeEvent("PostToolUse", openCodeTool),
			staged(map[string]any{"hook_event_name": "PostToolUse", "tool_name": "Read", "tool_input": map[string]any{"file_path": "/w/a.go"}}), cue, "inbox2"},
		{"PostToolUseFailure", openCodeEvent("PostToolUseFailure", map[string]any{"turn_id": "msg_1", "error": "denied"}),
			staged(map[string]any{"hook_event_name": "PostToolUseFailure", "error": "denied"}), cue, "inbox2"},
		{"TurnEnd", openCodeEvent("TurnEnd", map[string]any{"turn_id": "msg_1"}),
			nil, staged(map[string]any{"hook_event_name": "TurnEnd", "host_pid": float64(4242), "turn_id": "msg_1"}), "inbox15"},
		{"SessionEnd", openCodeEvent("SessionEnd", map[string]any{"turn_id": "msg_1"}),
			nil, staged(map[string]any{"hook_event_name": "SessionEnd", "host_pid": float64(4242), "turn_id": "msg_1"}), "inbox2"},
	}
	for _, c := range cases {
		dir := t.TempDir()
		v := standInRecord(t, installation.HarnessOpenCode, false, dir, filepath.Join(dir, "calls"), nil)
		if _, block, diag := dispatch(t, v, c.event, c.input); block != nil {
			t.Fatalf("%s blocked: %s", c.event, diag)
		}
		if c.memory != nil {
			if got := stdinOf(t, dir, "memory"); !reflect.DeepEqual(got, c.memory) {
				t.Fatalf("%s memory input %v, want %v", c.event, got, c.memory)
			}
		}
		if c.inbox != nil {
			if got := stdinOf(t, dir, c.inboxName); !reflect.DeepEqual(got, c.inbox) {
				t.Fatalf("%s inbox input %v, want %v", c.event, got, c.inbox)
			}
		}
	}
}

// Recall runs before inbox handling on every generation, so whatever ends the
// event is decided before an item can be claimed.
func TestInstallationRecallIsDecidedBeforeInboxHandling(t *testing.T) {
	event := map[string]any{"hook_event_name": "UserPromptSubmit", "session_id": "019d8e5f-1111-7111-8111-111111111111", "cwd": "/w", "prompt": "p", "turn_id": "t1"}
	inbox := `{"hookSpecificOutput":{"hookEventName":"UserPromptSubmit","additionalContext":"INBOX"}}`
	recall := `{"hookSpecificOutput":{"hookEventName":"UserPromptSubmit","additionalContext":"Cairn lifecycle memory: notes\n{\"selected\":[],\"index\":[]}"}}`
	refusal := `{"continue":false,"stopReason":"Cairn: current required context could not be restored."}`
	for _, bound := range []bool{false, true} {
		for _, harness := range []installation.Harness{installation.HarnessClaude, installation.HarnessCodex} {
			dir := t.TempDir()
			log := filepath.Join(dir, "calls")
			v := standInRecord(t, harness, bound, dir, log, map[string]string{"inbox15": inbox, "memory": recall})
			reply, _, diag := dispatch(t, v, "UserPromptSubmit", event)
			if got := calls(t, log); got != "memory,inbox15" || !strings.HasPrefix(additionalContext(reply), "INBOX\n\nCairn lifecycle memory") {
				t.Fatalf("%s bound=%v ran %q and replied %v (%s)", harness, bound, got, reply, diag)
			}
			dir = t.TempDir()
			log = filepath.Join(dir, "calls")
			v = standInRecord(t, harness, bound, dir, log, map[string]string{"inbox15": inbox, "memory": refusal})
			if _, block, _ := dispatch(t, v, "UserPromptSubmit", event); block == nil || calls(t, log) != "memory" {
				t.Fatalf("%s bound=%v: a refusing recall ran %q, block %q", harness, bound, calls(t, log), block)
			}
		}
	}
	// OpenCode's staged plugin ran each launcher on its own: a recall refusal
	// does not stop the turn start.
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	v := standInRecord(t, installation.HarnessOpenCode, false, dir, log, map[string]string{"inbox15": inbox, "memory": refusal})
	reply, block, diag := dispatch(t, v, "TurnStart", openCodeEvent("TurnStart", withRecall(openCodeTurn, "UserPromptSubmit")))
	if block != nil || calls(t, log) != "memory,inbox15" || additionalContext(reply) != "INBOX" {
		t.Fatalf("OpenCode turn start ran %q and replied %v, block %q (%s)", calls(t, log), reply, block, diag)
	}
}

// hermesMemory is a call from the Hermes memory provider
// (integrations/hermes/cairn/provider.py invoke): the dispatched event name, the
// session and directory, and the event's fields.
func hermesMemory(event string, fields map[string]any) map[string]any {
	out := map[string]any{"hook_event_name": event, "session_id": "20261217_120000_a1b2c3", "cwd": "/w"}
	for k, v := range fields {
		out[k] = v
	}
	return out
}

// hermesCoordination is a call from the Hermes coordination plugin
// (integrations/hermes/coordination.py invoke).
func hermesCoordination(event string, fields map[string]any) map[string]any {
	out := map[string]any{"session_id": "20261217_120000_a1b2c3", "hook_event_name": event, "cwd": "/w", "host_pid": 4242, "model": "probe"}
	for k, v := range fields {
		out[k] = v
	}
	return out
}

// codexRecallReply is a Codex recall reply whose one selected note, or one
// optional index entry, has a body of n bytes.
func codexRecallReply(required bool, n int) string {
	body := strings.Repeat("k", n)
	view := `{\"selected\":[{\"record\":{\"body\":\"` + body + `\"}}],\"index\":[]}`
	if !required {
		view = `{\"selected\":[],\"index\":[{\"title\":\"` + body + `\"}]}`
	}
	return `{"hookSpecificOutput":{"hookEventName":"UserPromptSubmit","additionalContext":"Cairn lifecycle memory: notes\n` + view + `"}}`
}

// A Codex reply too large for its limit is settled before inbox handling can
// claim an item, so the item stays in the inbox; an item already claimed is
// never dropped.
func TestInstallationCodexLimitIsSettledBeforeAClaim(t *testing.T) {
	event := map[string]any{"hook_event_name": "UserPromptSubmit", "session_id": "019d8e5f-1111-7111-8111-111111111111", "cwd": "/w", "prompt": "p", "turn_id": "t1"}
	inboxText := "INBOX-" + strings.Repeat("i", 4000)
	inbox := `{"hookSpecificOutput":{"hookEventName":"UserPromptSubmit","additionalContext":"` + inboxText + `"}}`
	run := func(memory string) (string, map[string]any, []byte, string) {
		t.Helper()
		dir := t.TempDir()
		log := filepath.Join(dir, "calls")
		v := standInRecord(t, installation.HarnessCodex, false, dir, log, map[string]string{"inbox15": inbox, "memory": memory})
		reply, block, diag := dispatch(t, v, "UserPromptSubmit", event)
		return calls(t, log), reply, block, diag
	}
	written := func(reply map[string]any) int { return len(encodeReply(reply, true)) }

	// Required recall over the limit refuses before inbox handling runs.
	if ran, _, block, diag := run(codexRecallReply(true, 12500)); ran != "memory" || block == nil {
		t.Fatalf("oversized required recall ran %q, block %q (%s)", ran, block, diag)
	}
	// Required recall that leaves no room for inbox text is delivered alone;
	// inbox handling waits for a later event.
	ran, reply, block, diag := run(codexRecallReply(true, 10000))
	if ran != "memory" || block != nil || !strings.Contains(additionalContext(reply), strings.Repeat("k", 10000)) || !strings.Contains(diag, "waits for a later event") || written(reply) > 12000 {
		t.Fatalf("required recall without room ran %q, block %q, %d bytes (%s)", ran, block, written(reply), diag)
	}
	// An item claimed beside required recall is kept whole; the recall is
	// withheld with a notice, never the inbox text.
	ran, reply, block, diag = run(codexRecallReply(true, 8500))
	if ran != "memory,inbox15" || block != nil || !strings.HasPrefix(additionalContext(reply), inboxText+"\n\n") ||
		!strings.Contains(additionalContext(reply), "required recall did not fit") || strings.Contains(additionalContext(reply), "kkkk") || written(reply) > 12000 {
		t.Fatalf("claimed item beside required recall: ran %q, block %q, %d bytes, reply %.300v (%s)", ran, block, written(reply), reply, diag)
	}
	// Optional recall gives way to the inbox text.
	ran, reply, block, _ = run(codexRecallReply(false, 9000))
	if ran != "memory,inbox15" || block != nil || !strings.HasPrefix(additionalContext(reply), inboxText) || strings.Contains(additionalContext(reply), "kkkk") || written(reply) > 12000 {
		t.Fatalf("optional recall beside inbox: ran %q, %d bytes", ran, written(reply))
	}
}
