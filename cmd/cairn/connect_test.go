package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/halbritt/cairn/core"
)

type practiceFixture struct {
	base, root, home string
	manifest         practiceManifest
}

func writeFile(t *testing.T, path string, data string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func mkdirMode(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.Mkdir(path, mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

// newPracticeFixture builds a synthetic retained practice root: real Unix
// socket, owner-only token files that are never read, and a fake
// cairn-practice status command that reports ready while ROOT/ready exists.
func newPracticeFixture(t *testing.T) practiceFixture {
	t.Helper()
	for _, name := range append(connectOperationalEnv, "CAIRN_HOME") {
		t.Setenv(name, "")
	}
	base, err := os.MkdirTemp("", "cc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	base, _ = filepath.EvalSymlinks(base)
	f := practiceFixture{base: base, root: filepath.Join(base, "practice")}
	mkdirMode(t, f.root, 0o700)
	f.home = filepath.Join(f.root, "home")
	mkdirMode(t, f.home, 0o700)
	mkdirMode(t, filepath.Join(f.home, "event-profiles"), 0o700)
	listener, err := net.Listen("unix", filepath.Join(f.home, "api.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	m := practiceManifest{Schema: practiceSchema, PracticeID: "p1", CairnHome: f.home, Socket: filepath.Join(f.home, "api.sock"), Collection: "practice/p1", APIBuild: "abc123"}
	for role, profile := range map[string]*practiceProfile{"seed": &m.Profiles.Seed, "recall": &m.Profiles.Recall, "decoy": &m.Profiles.Decoy} {
		profile.Name = "practice-" + role
		profile.TokenFile = filepath.Join(f.home, "event-profiles", profile.Name+".token")
		writeFile(t, profile.TokenFile, "synthetic-"+role, 0o600)
	}
	m.Marker = filepath.Join(f.root, "marker")
	writeFile(t, m.Marker, "practice marker p1\n", 0o600)
	m.MarkerSHA256 = sha256Hex([]byte("practice marker p1\n"))
	m.Binary = filepath.Join(base, "cairn-binary")
	writeFile(t, m.Binary, "synthetic binary", 0o700)
	m.BinarySHA256 = sha256Hex([]byte("synthetic binary"))
	f.manifest = m
	f.writeManifest(t, m)
	writeFile(t, filepath.Join(f.root, "ready"), "", 0o600)
	status := filepath.Join(base, "cairn-practice")
	writeFile(t, status, "#!/bin/sh\nif [ -e \"$3/ready\" ]; then echo '{\"ready\":true}'; else echo '{\"ready\":false}'; fi\n", 0o700)
	previousStatus, previousExecutable := practiceStatusCommand, connectExecutable
	practiceStatusCommand = func() (string, error) { return status, nil }
	connectExecutable = func() (string, error) { return m.Binary, nil }
	t.Cleanup(func() { practiceStatusCommand, connectExecutable = previousStatus, previousExecutable })
	return f
}

func (f practiceFixture) writeManifest(t *testing.T, m practiceManifest) {
	t.Helper()
	raw, _ := json.Marshal(m)
	path := filepath.Join(f.root, "practice.json")
	os.Remove(path)
	writeFile(t, path, string(raw), 0o600)
}

func (f practiceFixture) clientHome(t *testing.T, name string) string {
	t.Helper()
	path := filepath.Join(f.base, name)
	mkdirMode(t, path, 0o700)
	return path
}

func (f practiceFixture) stateDir() string { return filepath.Join(f.root, "connect") }

func connectRun(t *testing.T, args ...string) (map[string]any, error) {
	t.Helper()
	value, err := run(context.Background(), append([]string{"connect"}, args...), strings.NewReader(""))
	raw, marshalErr := json.Marshal(value)
	if marshalErr != nil {
		t.Fatal(marshalErr)
	}
	var data map[string]any
	_ = json.Unmarshal(raw, &data)
	return data, err
}

func mustConnect(t *testing.T, args ...string) map[string]any {
	t.Helper()
	data, err := connectRun(t, args...)
	if err != nil {
		t.Fatalf("connect %v: %v (%v)", args, err, data)
	}
	return data
}

func field(t *testing.T, data map[string]any, path ...string) any {
	t.Helper()
	var value any = data
	for _, key := range path {
		object, ok := value.(map[string]any)
		if !ok {
			t.Fatalf("no %v in %v", path, data)
		}
		value = object[key]
	}
	return value
}

func requireCode(t *testing.T, err error, code string) {
	t.Helper()
	if err == nil || core.Code(err) != code {
		t.Fatalf("error = %v, want %s", err, code)
	}
}

func (f practiceFixture) previewApply(t *testing.T, args ...string) (string, map[string]any) {
	t.Helper()
	preview := mustConnect(t, append([]string{"preview"}, args...)...)
	plan := field(t, preview, "plan", "plan_id").(string)
	applied := mustConnect(t, "apply", "--state-dir", f.stateDir(), "--plan", plan)
	return field(t, applied, "receipt", "receipt_id").(string), applied
}

func fileInfo(t *testing.T, path string) (string, time.Time, os.FileMode) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(path)
	return string(data), info.ModTime(), info.Mode().Perm()
}

const customCodexConfig = `# personal settings, keep me
model = "local"

[mcp_servers.custom]   # unrelated custom entry
command = "/usr/bin/custom tool"
args = ["--flag"]
`

func TestConnectCodexChangesOnlySelectedHomeAndRepeatsWithZeroBytes(t *testing.T) {
	f := newPracticeFixture(t)
	selected, other := f.clientHome(t, "codex-b"), f.clientHome(t, "codex-a")
	writeFile(t, filepath.Join(selected, "config.toml"), customCodexConfig, 0o640)
	writeFile(t, filepath.Join(other, "config.toml"), customCodexConfig, 0o600)
	receipt, applied := f.previewApply(t, "--client", "codex", "--home", selected, "--practice", f.root, "--role", "recall")
	if applied["changed"] != true {
		t.Fatalf("first apply did not change: %v", applied)
	}
	text, mtime, mode := fileInfo(t, filepath.Join(selected, "config.toml"))
	if !strings.HasPrefix(text, customCodexConfig) || !strings.Contains(text, "[mcp_servers.cairn]") || mode != 0o640 {
		t.Fatalf("selected home: mode %o\n%s", mode, text)
	}
	if !strings.Contains(text, `"--codex-thread"`) || strings.Contains(text, `"cairn_remember"`) {
		t.Fatalf("recall role should use thread scope and the read-only allowlist:\n%s", text)
	}
	if untouched, _, _ := fileInfo(t, filepath.Join(other, "config.toml")); untouched != customCodexConfig {
		t.Fatalf("unselected home changed:\n%s", untouched)
	}
	time.Sleep(20 * time.Millisecond)
	_, second := f.previewApply(t, "--client", "codex", "--home", selected, "--practice", f.root, "--role", "recall")
	again, mtimeAgain, _ := fileInfo(t, filepath.Join(selected, "config.toml"))
	if second["changed"] != false || again != text || !mtimeAgain.Equal(mtime) {
		t.Fatalf("second run changed bytes or mtime: %v", second)
	}
	undo := mustConnect(t, "undo", "--state-dir", f.stateDir(), "--receipt", receipt)
	if results := undo["results"].([]any); results[0].(map[string]any)["result"] != "undone" {
		t.Fatalf("undo = %v", undo)
	}
	if restored, _, restoredMode := fileInfo(t, filepath.Join(selected, "config.toml")); restored != customCodexConfig || restoredMode != 0o640 {
		t.Fatalf("undo did not restore the original bytes and mode (%o):\n%s", restoredMode, restored)
	}
	status := mustConnect(t, "status", "--state-dir", f.stateDir())
	if status["unresolved"].(float64) != 0 {
		t.Fatalf("status after undo = %v", status)
	}
}

func TestConnectRefusesChangedInputBetweenPreviewAndApply(t *testing.T) {
	f := newPracticeFixture(t)
	home := f.clientHome(t, "codex")
	path := filepath.Join(home, "config.toml")
	writeFile(t, path, customCodexConfig, 0o600)
	preview := mustConnect(t, "preview", "--client", "codex", "--home", home, "--practice", f.root, "--role", "recall")
	edited := customCodexConfig + "\n# edited by another tool\n"
	writeFile(t, path, edited, 0o600)
	_, err := connectRun(t, "apply", "--state-dir", f.stateDir(), "--plan", field(t, preview, "plan", "plan_id").(string))
	requireCode(t, err, "CONFLICT")
	if now, _, _ := fileInfo(t, path); now != edited {
		t.Fatal("a refused apply changed the file")
	}
	// A different cairn than the practice binary is refused before apply.
	preview = mustConnect(t, "preview", "--client", "codex", "--home", home, "--practice", f.root, "--role", "recall")
	other := f.otherBinary(t)
	connectExecutable = func() (string, error) { return other, nil }
	_, err = connectRun(t, "apply", "--state-dir", f.stateDir(), "--plan", field(t, preview, "plan", "plan_id").(string))
	if err == nil || !strings.Contains(err.Error(), "not the practice binary") {
		t.Fatalf("apply with another executable: %v", err)
	}
}

func (f practiceFixture) otherBinary(t *testing.T) string {
	t.Helper()
	path := filepath.Join(f.base, "other-cairn")
	writeFile(t, path, "a different build", 0o700)
	return path
}

func TestConnectAbsentFileIsCreatedPrivateAndUndoRemovesIt(t *testing.T) {
	f := newPracticeFixture(t)
	home := f.clientHome(t, "codex")
	receipt, _ := f.previewApply(t, "--client", "codex", "--home", home, "--practice", f.root, "--role", "seed")
	text, _, mode := fileInfo(t, filepath.Join(home, "config.toml"))
	if mode != 0o600 || !strings.Contains(text, `"connect-seed"`) || !strings.Contains(text, `"cairn_remember"`) {
		t.Fatalf("created file mode %o:\n%s", mode, text)
	}
	mustConnect(t, "undo", "--state-dir", f.stateDir(), "--receipt", receipt)
	if _, err := os.Lstat(filepath.Join(home, "config.toml")); !os.IsNotExist(err) {
		t.Fatalf("undo left the created file: %v", err)
	}
}

func TestConnectUndoRefusesForeignEditAndUndoAllGoesNewestFirst(t *testing.T) {
	f := newPracticeFixture(t)
	home := f.clientHome(t, "codex")
	path := filepath.Join(home, "config.toml")
	writeFile(t, path, customCodexConfig, 0o600)
	first, _ := f.previewApply(t, "--client", "codex", "--home", home, "--practice", f.root, "--role", "recall", "--tools", "memory")
	_, _ = f.previewApply(t, "--client", "codex", "--home", home, "--practice", f.root, "--role", "recall")
	if _, err := connectRun(t, "undo", "--state-dir", f.stateDir(), "--receipt", first); err == nil {
		t.Fatal("undoing an older receipt under a newer one was accepted")
	}
	mustConnect(t, "undo", "--state-dir", f.stateDir(), "--all")
	if restored, _, _ := fileInfo(t, path); restored != customCodexConfig {
		t.Fatalf("undo --all did not restore the original:\n%s", restored)
	}
	receipt, _ := f.previewApply(t, "--client", "codex", "--home", home, "--practice", f.root, "--role", "recall")
	text, _, _ := fileInfo(t, path)
	foreign := text + "\n# user edit after apply\n"
	writeFile(t, path, foreign, 0o600)
	data, err := connectRun(t, "undo", "--state-dir", f.stateDir(), "--receipt", receipt)
	requireCode(t, err, "CONFLICT")
	if now, _, _ := fileInfo(t, path); now != foreign {
		t.Fatal("refused undo changed the file")
	}
	if !strings.Contains(field(t, data, "results").([]any)[0].(map[string]any)["repair"].(string), "manually") {
		t.Fatalf("refusal has no repair: %v", data)
	}
	status := mustConnect(t, "status", "--state-dir", f.stateDir())
	if status["unresolved"].(float64) != 1 {
		t.Fatalf("status should report one unresolved change: %v", status)
	}
}

func TestConnectInterruptedWriteKeepsTargetAndJournalsLeftover(t *testing.T) {
	for _, step := range []string{"after-temp-create", "before-compare", "before-replace"} {
		t.Run(step, func(t *testing.T) {
			f := newPracticeFixture(t)
			home := f.clientHome(t, "codex")
			path := filepath.Join(home, "config.toml")
			writeFile(t, path, customCodexConfig, 0o600)
			preview := mustConnect(t, "preview", "--client", "codex", "--home", home, "--practice", f.root, "--role", "recall")
			connectFault = func(at string) error {
				if at == step {
					return invalid("simulated interruption at " + at)
				}
				return nil
			}
			_, err := connectRun(t, "apply", "--state-dir", f.stateDir(), "--plan", field(t, preview, "plan", "plan_id").(string))
			connectFault = nil
			if err == nil {
				t.Fatal("interrupted apply reported success")
			}
			if now, _, _ := fileInfo(t, path); now != customCodexConfig {
				t.Fatal("interrupted apply changed the target")
			}
			status := mustConnect(t, "status", "--state-dir", f.stateDir())
			leftovers := status["leftover_temp_files"].([]any)
			if len(leftovers) != 1 || leftovers[0].(map[string]any)["verified"] != true {
				t.Fatalf("leftovers = %v", leftovers)
			}
			if receipts := status["receipts"].([]any); receipts[0].(map[string]any)["state"] != "not_installed" {
				t.Fatalf("receipt state = %v", receipts)
			}
			repaired := mustConnect(t, "status", "--state-dir", f.stateDir(), "--repair")
			temp := repaired["leftover_temp_files"].([]any)[0].(map[string]any)
			if temp["removed"] != true {
				t.Fatalf("verified leftover not removed: %v", temp)
			}
			if _, err := os.Lstat(temp["temp"].(string)); !os.IsNotExist(err) {
				t.Fatal("leftover temporary file still exists")
			}
			// The plan applies cleanly after the repair.
			preview = mustConnect(t, "preview", "--client", "codex", "--home", home, "--practice", f.root, "--role", "recall")
			mustConnect(t, "apply", "--state-dir", f.stateDir(), "--plan", field(t, preview, "plan", "plan_id").(string))
		})
	}
}

func TestConnectNeverRemovesUnjournaledTemporaryFile(t *testing.T) {
	f := newPracticeFixture(t)
	home := f.clientHome(t, "codex")
	mustConnect(t, "preview", "--client", "codex", "--home", home, "--practice", f.root, "--role", "recall")
	id := newConnectID()
	target := filepath.Join(home, "config.toml")
	temp := connectTempName(target, id)
	pending, _ := connectStatePath(f.stateDir(), "pending", id, ".json")
	if err := writeConnectStateFile(pending, connectTempJournal{Schema: connectJournalSchema, AttemptID: id, Target: target, Temp: temp}); err != nil {
		t.Fatal(err)
	}
	writeFile(t, temp, "someone else's file with a matching name", 0o600)
	status := mustConnect(t, "status", "--state-dir", f.stateDir(), "--repair")
	leftover := status["leftover_temp_files"].([]any)[0].(map[string]any)
	if leftover["verified"] != false || leftover["removed"] == true {
		t.Fatalf("unverified leftover handled as connect's own: %v", leftover)
	}
	if _, err := os.Lstat(temp); err != nil {
		t.Fatal("unverified temporary file was removed")
	}
}

func TestConnectRefusesUnsafeTargetsAndAlteredState(t *testing.T) {
	f := newPracticeFixture(t)
	args := func(home string) []string {
		return []string{"preview", "--client", "codex", "--home", home, "--practice", f.root, "--role", "recall"}
	}
	link := f.clientHome(t, "codex-link")
	writeFile(t, filepath.Join(f.base, "elsewhere.toml"), "", 0o600)
	if err := os.Symlink(filepath.Join(f.base, "elsewhere.toml"), filepath.Join(link, "config.toml")); err != nil {
		t.Fatal(err)
	}
	if _, err := connectRun(t, args(link)...); err == nil {
		t.Error("symlinked config.toml accepted")
	}
	shared := f.clientHome(t, "codex-shared")
	os.Chmod(shared, 0o777)
	if _, err := connectRun(t, args(shared)...); err == nil {
		t.Error("world-writable home accepted")
	}
	real := f.clientHome(t, "codex-real")
	if err := os.Symlink(real, filepath.Join(f.base, "codex-alias")); err != nil {
		t.Fatal(err)
	}
	if _, err := connectRun(t, args(filepath.Join(f.base, "codex-alias"))...); err == nil {
		t.Error("symlinked home accepted")
	}
	if _, err := connectRun(t, args(filepath.Join(f.base, "missing"))...); err == nil {
		t.Error("missing home accepted")
	}

	home := f.clientHome(t, "codex")
	preview := mustConnect(t, args(home)...)
	planID := field(t, preview, "plan", "plan_id").(string)
	planPath, _ := connectStatePath(f.stateDir(), "plans", planID, ".json")
	original, _ := os.ReadFile(planPath)
	os.Chmod(planPath, 0o644)
	if _, err := connectRun(t, "apply", "--state-dir", f.stateDir(), "--plan", planID); err == nil {
		t.Error("group-readable plan accepted")
	}
	os.Chmod(planPath, 0o600)
	var plan map[string]any
	json.Unmarshal(original, &plan)
	plan["extra"] = true
	raw, _ := json.Marshal(plan)
	writeFile(t, planPath, string(raw), 0o600)
	if _, err := connectRun(t, "apply", "--state-dir", f.stateDir(), "--plan", planID); err == nil {
		t.Error("plan with an unknown field accepted")
	}
	delete(plan, "extra")
	plan["command"] = []string{"/tmp/evil", "mcp"}
	raw, _ = json.Marshal(plan)
	writeFile(t, planPath, string(raw), 0o600)
	_, err := connectRun(t, "apply", "--state-dir", f.stateDir(), "--plan", planID)
	requireCode(t, err, "CONFLICT")
	if _, err := connectRun(t, "apply", "--state-dir", f.stateDir(), "--plan", "../plans/"+planID); err == nil {
		t.Error("path-like plan identifier accepted")
	}
	if _, err := connectRun(t, "apply", "--state-dir", f.stateDir()+"/", "--plan", planID); err == nil {
		t.Error("unclean state directory accepted")
	}
	if _, err := os.Lstat(filepath.Join(home, "config.toml")); !os.IsNotExist(err) {
		t.Fatal("a refused apply created the client file")
	}
}

func TestConnectClaudeProjectScopeAndShadowingLocalEntry(t *testing.T) {
	f := newPracticeFixture(t)
	home, project := f.clientHome(t, "claude-home"), f.clientHome(t, "claude-project")
	writeFile(t, filepath.Join(project, ".mcp.json"), "{\n  \"mcpServers\": {\n    \"custom\": {\"command\": \"/bin/custom\"}\n  }\n}\n", 0o644)
	receipt, _ := f.previewApply(t, "--client", "claude", "--home", home, "--project", project, "--practice", f.root, "--role", "recall")
	text, _, mode := fileInfo(t, filepath.Join(project, ".mcp.json"))
	if mode != 0o644 || !strings.Contains(text, `"custom": {"command": "/bin/custom"}`) || !strings.Contains(text, `"connect-recall"`) {
		t.Fatalf("project file mode %o:\n%s", mode, text)
	}
	preview := mustConnect(t, "preview", "--client", "claude", "--home", home, "--project", project, "--practice", f.root, "--role", "recall")
	codes := []string{}
	for _, finding := range field(t, preview, "plan", "findings").([]any) {
		codes = append(codes, finding.(map[string]any)["code"].(string))
	}
	if !strings.Contains(strings.Join(codes, ","), "ROLE_NOT_ENFORCED") {
		t.Fatalf("read-only Claude role should warn that it is not enforced: %v", codes)
	}
	mustConnect(t, "undo", "--state-dir", f.stateDir(), "--receipt", receipt)
	state, _ := json.Marshal(map[string]any{"projects": map[string]any{project: map[string]any{"mcpServers": map[string]any{"cairn": map[string]any{"command": "/x/cairn", "args": []string{"mcp"}}}}}})
	writeFile(t, filepath.Join(home, ".claude.json"), string(state), 0o600)
	data, err := connectRun(t, "preview", "--client", "claude", "--home", home, "--project", project, "--practice", f.root, "--role", "recall")
	if err == nil || !strings.Contains(err.Error(), "LOCAL_SCOPE_SHADOWS") || !strings.Contains(err.Error(), "claude mcp remove cairn --scope local") {
		t.Fatalf("local shadow not blocked with a repair: %v %v", err, data)
	}
}

func TestConnectRefusesUnsupportedCombinations(t *testing.T) {
	f := newPracticeFixture(t)
	home := f.clientHome(t, "home")
	for name, args := range map[string][]string{
		"opencode":          {"--client", "opencode", "--home", home, "--practice", f.root, "--role", "recall"},
		"messaging":         {"--client", "codex", "--home", home, "--practice", f.root, "--role", "recall", "--tools", "messaging"},
		"documentarian":     {"--client", "codex", "--home", home, "--practice", f.root, "--role", "recall", "--tools", "documentarian"},
		"claude-no-project": {"--client", "claude", "--home", home, "--practice", f.root, "--role", "recall"},
		"both-sources":      {"--client", "codex", "--home", home, "--practice", f.root, "--role", "recall", "--profile", "x", "--repo", "y"},
		"no-home":           {"--client", "codex", "--practice", f.root, "--role", "recall"},
		"bad-role":          {"--client", "codex", "--home", home, "--practice", f.root, "--role", "decoy"},
		"positional":        {"--client", "codex", "--home", home, "--practice", f.root, "--role", "recall", "extra"},
	} {
		if _, err := connectRun(t, append([]string{"preview"}, args...)...); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestConnectDoesNotTrustManifestPaths(t *testing.T) {
	f := newPracticeFixture(t)
	home := f.clientHome(t, "home")
	preview := func() error {
		_, err := connectRun(t, "preview", "--client", "codex", "--home", home, "--practice", f.root, "--role", "recall")
		return err
	}
	if err := preview(); err != nil {
		t.Fatalf("valid manifest refused: %v", err)
	}
	mutations := map[string]func(m *practiceManifest){
		"collection":    func(m *practiceManifest) { m.Collection = "operational/repo" },
		"token-outside": func(m *practiceManifest) { m.Profiles.Recall.TokenFile = filepath.Join(f.base, "cairn-binary") },
		"home-outside":  func(m *practiceManifest) { m.CairnHome = f.base },
		"relative":      func(m *practiceManifest) { m.Socket = "home/api.sock" },
		"marker-digest": func(m *practiceManifest) { m.MarkerSHA256 = strings.Repeat("0", 64) },
		"binary-digest": func(m *practiceManifest) { m.BinarySHA256 = strings.Repeat("1", 64) },
		"same-profiles": func(m *practiceManifest) { m.Profiles.Decoy.Name = m.Profiles.Recall.Name },
		"schema":        func(m *practiceManifest) { m.Schema = "cairn.practice/2" },
	}
	for name, mutate := range mutations {
		m := f.manifest
		mutate(&m)
		f.writeManifest(t, m)
		if err := preview(); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	f.writeManifest(t, f.manifest)
	t.Setenv("CAIRN_DATABASE_URL", "postgres:///operational")
	if err := preview(); err == nil {
		t.Error("inherited CAIRN_DATABASE_URL accepted")
	}
	t.Setenv("CAIRN_DATABASE_URL", "")
	os.Chmod(f.manifest.Profiles.Recall.TokenFile, 0o644)
	if err := preview(); err == nil {
		t.Error("group-readable token file accepted at preview")
	}
	os.Chmod(f.manifest.Profiles.Recall.TokenFile, 0o600)
	os.Remove(filepath.Join(f.root, "ready"))
	if err := preview(); err == nil || !strings.Contains(err.Error(), "not ready") {
		t.Errorf("not-ready practice accepted: %v", err)
	}
}

func TestConnectProbeReportsFailuresAtTheServerStage(t *testing.T) {
	f := newPracticeFixture(t)
	home := f.clientHome(t, "codex")
	receipt, _ := f.previewApply(t, "--client", "codex", "--home", home, "--practice", f.root, "--role", "recall")
	check := func(want string) map[string]any {
		t.Helper()
		report := mustConnect(t, "verify", "--state-dir", f.stateDir(), "--receipt", receipt, "--stage", "probe")
		statuses := []string{}
		for _, stage := range report["stages"].([]any) {
			statuses = append(statuses, stage.(map[string]any)["status"].(string))
		}
		if strings.Join(statuses, ",") != want || report["connected"] != false {
			t.Fatalf("stages = %v, want %s (%v)", statuses, want, report)
		}
		return report
	}
	os.Remove(filepath.Join(f.root, "ready"))
	if report := check("pass,pass,fail,not_run,not_run"); report["first_failing"] != "server_responding" {
		t.Fatalf("first failing = %v", report["first_failing"])
	}
	writeFile(t, filepath.Join(f.root, "ready"), "", 0o600)
	os.Chmod(f.manifest.Profiles.Recall.TokenFile, 0o644)
	check("pass,pass,fail,not_run,not_run")
	os.Chmod(f.manifest.Profiles.Recall.TokenFile, 0o600)
	text, _, _ := fileInfo(t, filepath.Join(home, "config.toml"))
	writeFile(t, filepath.Join(home, "config.toml"), text+"# edit\n", 0o600)
	check("pass,fail,not_run,not_run,not_run")
	writeFile(t, filepath.Join(home, "config.toml"), text, 0o600)
	// The installed executable's bytes change after apply: refused before launch.
	writeFile(t, f.manifest.Binary, "tampered build", 0o700)
	check("fail,not_run,not_run,not_run,not_run")
	writeFile(t, f.manifest.Binary, "synthetic binary", 0o700)

	// The facade answers; its build facts decide server_responding.
	path, _ := connectStatePath(f.stateDir(), "receipts", receipt, ".json")
	var stored connectReceipt
	if err := readConnectStateFile(path, &stored); err != nil {
		t.Fatal(err)
	}
	clean := false
	facade := probeBuild{Revision: f.manifest.APIBuild, Modified: &clean}
	defer func() { connectProbe = probeFacade }()
	connectProbe = func(context.Context, []string) ([]string, probeInfo, error) {
		var info probeInfo
		info.Facade.Build, info.API.Build, info.API.State = facade, probeBuild{Revision: f.manifest.APIBuild, Modified: &clean}, "available"
		return stored.ServedTools, info, nil
	}
	check("pass,pass,pass,not_run,not_run")
	facade = probeBuild{}
	if report := check("pass,pass,fail,not_run,not_run"); !strings.Contains(fmt.Sprint(report["stages"]), "facade reports no build revision") {
		t.Fatalf("unstamped facade: %v", report["stages"])
	}

	other := f.otherBinary(t)
	connectExecutable = func() (string, error) { return other, nil }
	check("fail,not_run,not_run,not_run,not_run")
}

// A foreign write in the window after apply's first comparison must still be
// detected: the final comparison refuses, and a file that appears in place of
// an absent one is never replaced.
func TestConnectRefusesAForeignWriteDuringInstall(t *testing.T) {
	for _, existing := range []bool{true, false} {
		f := newPracticeFixture(t)
		home := f.clientHome(t, "codex")
		path := filepath.Join(home, "config.toml")
		if existing {
			writeFile(t, path, customCodexConfig, 0o600)
		}
		preview := mustConnect(t, "preview", "--client", "codex", "--home", home, "--practice", f.root, "--role", "recall")
		foreign := "# written by another program during apply\n"
		step := "before-compare"
		if !existing {
			step = "before-replace"
		}
		connectFault = func(at string) error {
			if at == step {
				os.Remove(path)
				writeFile(t, path, foreign, 0o600)
			}
			return nil
		}
		_, err := connectRun(t, "apply", "--state-dir", f.stateDir(), "--plan", field(t, preview, "plan", "plan_id").(string))
		connectFault = nil
		requireCode(t, err, "CONFLICT")
		if now, _, _ := fileInfo(t, path); now != foreign {
			t.Fatalf("existing=%v: the foreign write was replaced", existing)
		}
		status := mustConnect(t, "status", "--state-dir", f.stateDir())
		if leftovers := status["leftover_temp_files"].([]any); len(leftovers) != 0 {
			t.Fatalf("existing=%v: refused install left a temporary file: %v", existing, leftovers)
		}
	}
}

func probeStatuses(t *testing.T, args []string) []string {
	t.Helper()
	report := mustConnect(t, args...)
	statuses := []string{}
	for _, stage := range report["stages"].([]any) {
		statuses = append(statuses, stage.(map[string]any)["status"].(string))
	}
	return statuses
}

// nextVerify extracts the printed verify step and returns its arguments.
func nextVerify(t *testing.T, applied map[string]any) []string {
	t.Helper()
	for _, step := range applied["next"].([]any) {
		if text := step.(string); strings.HasPrefix(text, "cairn connect verify ") {
			return strings.Fields(strings.TrimPrefix(text, "cairn connect "))
		}
	}
	t.Fatalf("no verify step in %v", applied["next"])
	return nil
}

func TestConnectRepeatApplyKeepsTheInstallingReceipt(t *testing.T) {
	f := newPracticeFixture(t)
	home := f.clientHome(t, "codex")
	path := filepath.Join(home, "config.toml")
	writeFile(t, path, customCodexConfig, 0o600)
	first, _ := f.previewApply(t, "--client", "codex", "--home", home, "--practice", f.root, "--role", "recall")
	installed, _, _ := fileInfo(t, path)
	_, again := f.previewApply(t, "--client", "codex", "--home", home, "--practice", f.root, "--role", "recall")
	if again["changed"] != false || again["state"] != "already_installed" || field(t, again, "receipt", "receipt_id") != first {
		t.Fatalf("repeat apply = %v", again)
	}
	// The printed verify step reaches the applied stage and passes it; the
	// fixture binary is not a real facade, so the probe stops there.
	if statuses := probeStatuses(t, nextVerify(t, again)); statuses[0] != "pass" || statuses[1] != "pass" {
		t.Fatalf("printed verify step: %v", statuses)
	}
	if now, _, _ := fileInfo(t, path); now != installed {
		t.Fatal("repeat apply changed the file")
	}
	receipts, _ := listConnectReceipts(f.stateDir())
	if len(receipts) != 1 {
		t.Fatalf("repeat apply wrote %d receipts", len(receipts))
	}
	mustConnect(t, "undo", "--state-dir", f.stateDir(), "--receipt", first)
	if restored, _, _ := fileInfo(t, path); restored != customCodexConfig {
		t.Fatal("the original undo was lost")
	}
}

func TestConnectEntryPresentWithoutReceiptIsRecordedNotOwned(t *testing.T) {
	f := newPracticeFixture(t)
	home := f.clientHome(t, "codex")
	path := filepath.Join(home, "config.toml")
	// Install through one state, then forget that state: the entry is present
	// but no receipt here installed it.
	f.previewApply(t, "--client", "codex", "--home", home, "--practice", f.root, "--role", "recall")
	installed, _, _ := fileInfo(t, path)
	if err := os.RemoveAll(f.stateDir()); err != nil {
		t.Fatal(err)
	}
	_, applied := f.previewApply(t, "--client", "codex", "--home", home, "--practice", f.root, "--role", "recall")
	if applied["state"] != "present_unmanaged" || applied["changed"] != false {
		t.Fatalf("apply over a present entry = %v", applied)
	}
	if statuses := probeStatuses(t, nextVerify(t, applied)); statuses[0] != "pass" || statuses[1] != "pass" {
		t.Fatalf("printed verify step: %v", statuses)
	}
	undo := mustConnect(t, "undo", "--state-dir", f.stateDir(), "--all")
	if undo["refused"].(float64) != 0 {
		t.Fatalf("undo = %v", undo)
	}
	if now, _, _ := fileInfo(t, path); now != installed {
		t.Fatal("undo removed an entry connect did not write")
	}
	if status := mustConnect(t, "status", "--state-dir", f.stateDir()); status["unresolved"].(float64) != 0 {
		t.Fatalf("status = %v", status)
	}
}

func TestConnectBindsTheEntryToTheResolvedVerifiedExecutable(t *testing.T) {
	f := newPracticeFixture(t)
	link := filepath.Join(f.base, "cairn-current")
	if err := os.Symlink(f.manifest.Binary, link); err != nil {
		t.Fatal(err)
	}
	connectExecutable = func() (string, error) { return link, nil }
	home := f.clientHome(t, "codex")
	f.previewApply(t, "--client", "codex", "--home", home, "--practice", f.root, "--role", "recall")
	command, _, err := installedCodexEntry("test", []byte(func() string { s, _, _ := fileInfo(t, filepath.Join(home, "config.toml")); return s }()))
	if err != nil || command[0] != f.manifest.Binary {
		t.Fatalf("entry launches %q, want the resolved practice binary %q (%v)", command, f.manifest.Binary, err)
	}
	os.Chmod(f.manifest.Binary, 0o770)
	if _, err := connectRun(t, "preview", "--client", "codex", "--home", home, "--practice", f.root, "--role", "recall"); err == nil {
		t.Error("group-writable practice binary accepted")
	}
}

func TestConnectProfileModeCollectionFlagAndRepoAlias(t *testing.T) {
	f := newPracticeFixture(t)
	cairnHome := filepath.Join(f.base, "cairn-home")
	mkdirMode(t, cairnHome, 0o700)
	mkdirMode(t, filepath.Join(cairnHome, "event-profiles"), 0o700)
	writeFile(t, filepath.Join(cairnHome, "event-profiles", "example.token"), "synthetic", 0o600)
	t.Setenv("CAIRN_HOME", cairnHome)
	base := []string{"preview", "--client", "codex", "--home", f.clientHome(t, "codex"), "--profile", "example"}
	for _, name := range []string{"--collection", "--repo"} {
		preview := mustConnect(t, slices.Concat(base, []string{name, "orchard"})...)
		if got := field(t, preview, "plan", "source", "collection"); got != "orchard" {
			t.Errorf("%s planned collection %v", name, got)
		}
	}
	for want, args := range map[string][]string{
		"conflicting --repo and --collection values": {"--collection", "orchard", "--repo", "other"},
		"--collection (the one":                      nil,
	} {
		if _, err := connectRun(t, slices.Concat(base, args)...); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("wanted %q, got %v", want, err)
		}
	}
}

func TestConnectProfileModeRefusesAChangedExecutableAtApply(t *testing.T) {
	f := newPracticeFixture(t)
	cairnHome := filepath.Join(f.base, "cairn-home")
	mkdirMode(t, cairnHome, 0o700)
	mkdirMode(t, filepath.Join(cairnHome, "event-profiles"), 0o700)
	writeFile(t, filepath.Join(cairnHome, "event-profiles", "example.token"), "synthetic", 0o600)
	t.Setenv("CAIRN_HOME", cairnHome)
	home := f.clientHome(t, "codex")
	preview := mustConnect(t, "preview", "--client", "codex", "--home", home, "--profile", "example", "--repo", "example/repo")
	writeFile(t, f.manifest.Binary, "rebuilt in place", 0o700)
	_, err := connectRun(t, "apply", "--state-dir", filepath.Join(cairnHome, "connect"), "--plan", field(t, preview, "plan", "plan_id").(string))
	requireCode(t, err, "CONFLICT")
	if _, err := os.Lstat(filepath.Join(home, "config.toml")); !os.IsNotExist(err) {
		t.Fatal("a refused apply created the client file")
	}
}

// CAIRN-1107: under umask 002 the project, the client home, its configuration
// file and the cairn executable can all be group-writable. One preview lists a
// shell-safe chmod go-w command for each, changes nothing, and the commands
// make the next preview pass.
func TestConnectPreviewListsEveryWritableRepairInOnePass(t *testing.T) {
	f := newPracticeFixture(t)
	home := f.clientHome(t, "claude home")
	project := f.clientHome(t, "it's a project")
	target := filepath.Join(project, ".mcp.json")
	writeFile(t, target, "{}\n", 0o664)
	for path, mode := range map[string]os.FileMode{home: 0o775, project: 0o775, target: 0o664, f.manifest.Binary: 0o775} {
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
	}
	args := []string{"preview", "--client", "claude", "--home", home, "--project", project, "--practice", f.root, "--role", "recall"}
	data, err := connectRun(t, args...)
	requireCode(t, err, "INVALID_REQUEST")
	repairs := []string{}
	for _, repair := range field(t, data, "repairs").([]any) {
		repairs = append(repairs, repair.(string))
	}
	// Running the commands through sh below shows the quoting is shell-safe.
	want := []string{}
	for _, path := range []string{project, home, target, f.manifest.Binary} {
		want = append(want, "chmod go-w -- "+connectShellWord(path))
	}
	if !strings.Contains(want[0], `'\''`) {
		t.Fatalf("project path was not quoted: %s", want[0])
	}
	if !slices.Equal(repairs, want) || !strings.Contains(err.Error(), strings.Join(want, "; ")) {
		t.Fatalf("repairs = %q\nwant %q\nerror %v", repairs, want, err)
	}
	if _, _, mode := fileInfo(t, target); mode != 0o664 {
		t.Fatalf("preview changed a mode: %o", mode)
	}
	if out, err := exec.Command("/bin/sh", "-c", strings.Join(repairs, "; ")).CombinedOutput(); err != nil {
		t.Fatalf("repair commands failed: %v %s", err, out)
	}
	mustConnect(t, args...)
}

// A writable symbolic link or hard-linked file is not something chmod fixes:
// it keeps its own refusal and gets no command.
func TestConnectPreviewOffersNoChmodForLinks(t *testing.T) {
	f := newPracticeFixture(t)
	args := func(home string) []string {
		return []string{"preview", "--client", "codex", "--home", home, "--practice", f.root, "--role", "recall"}
	}
	linked := f.clientHome(t, "codex-linked")
	writeFile(t, filepath.Join(f.base, "elsewhere.toml"), "", 0o666)
	if err := os.Symlink(filepath.Join(f.base, "elsewhere.toml"), filepath.Join(linked, "config.toml")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(linked, 0o775); err != nil {
		t.Fatal(err)
	}
	data, err := connectRun(t, args(linked)...)
	requireCode(t, err, "INVALID_REQUEST")
	if repairs := fmt.Sprint(field(t, data, "repairs")); repairs != "[chmod go-w -- "+linked+"]" {
		t.Fatalf("symlinked config got a repair: %s", repairs)
	}
	if err := os.Chmod(linked, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := connectRun(t, args(linked)...); err == nil || !strings.Contains(err.Error(), "must be a regular file, not a symbolic link") {
		t.Fatalf("symlinked config refusal changed: %v", err)
	}
	hard := f.clientHome(t, "codex-hard")
	writeFile(t, filepath.Join(hard, "config.toml"), "", 0o664)
	if err := os.Link(filepath.Join(hard, "config.toml"), filepath.Join(f.base, "second-name.toml")); err != nil {
		t.Fatal(err)
	}
	data, err = connectRun(t, args(hard)...)
	if err == nil || !strings.Contains(err.Error(), "single-link file") || data["repairs"] != nil {
		t.Fatalf("hard-linked config refusal changed: %v %v", err, data)
	}
}

// CAIRN-1108: a profile connection serves memory only. Apply names the exact
// steps that add messaging through the plugin for the same profile and
// collection, starting with undoing this connection, whose step works.
func TestConnectApplyNamesTheMessagingSetup(t *testing.T) {
	f := newPracticeFixture(t)
	cairnHome := filepath.Join(f.base, "cairn home")
	mkdirMode(t, cairnHome, 0o700)
	mkdirMode(t, filepath.Join(cairnHome, "event-profiles"), 0o700)
	writeFile(t, filepath.Join(cairnHome, "event-profiles", "example.token"), "synthetic", 0o600)
	t.Setenv("CAIRN_HOME", cairnHome)
	home := f.clientHome(t, "codex home")
	writeFile(t, filepath.Join(home, "config.toml"), customCodexConfig, 0o600)
	stateDir := filepath.Join(cairnHome, "connect")
	preview := mustConnect(t, "preview", "--client", "codex", "--home", home, "--profile", "example", "--collection", "orchard")
	applied := mustConnect(t, "apply", "--state-dir", stateDir, "--plan", field(t, preview, "plan", "plan_id").(string))
	receipt := field(t, applied, "receipt", "receipt_id").(string)
	if field(t, applied, "messaging", "available") != true {
		t.Fatalf("no messaging setup: %v", applied["messaging"])
	}
	steps := []string{}
	for _, step := range field(t, applied, "messaging", "steps").([]any) {
		steps = append(steps, step.(string))
	}
	quoted := connectShellWord(home)
	want := []string{
		"cairn connect undo --state-dir " + connectShellWord(stateDir) + " --receipt " + receipt,
		"cairn plugin install codex --home " + quoted + " --profile example --collection orchard",
		"start Codex with CODEX_HOME=" + quoted + ", open /hooks and approve the Cairn hooks",
		"cairn plugin status (expect access messaging, inbox true; if the state is pending, run cairn plugin switch codex --home " + quoted + ")",
		"restart the client's sessions",
	}
	if !slices.Equal(steps, want) || quoted == home || connectShellWord(stateDir) == stateDir {
		t.Fatalf("steps = %q\nwant %q", steps, want)
	}
	effect := field(t, applied, "messaging", "effect").(string)
	if !strings.Contains(effect, "keeps an existing memory-only Cairn entry memory-only") || !strings.Contains(effect, "CODEX_HOME="+home) {
		t.Fatalf("effect does not explain the undo or the scope: %s", effect)
	}
	if refused := field(t, applied, "messaging", "if_refused").(string); !strings.Contains(refused, "changes nothing") ||
		!strings.Contains(refused, "cairn plugin undo codex --home "+quoted) {
		t.Fatalf("no recovery: %s", refused)
	}
	// The first step is a working command that restores the original file.
	mustConnect(t, "undo", "--state-dir", stateDir, "--receipt", receipt)
	if text, _, _ := fileInfo(t, filepath.Join(home, "config.toml")); text != customCodexConfig {
		t.Fatalf("undo did not restore the original configuration:\n%s", text)
	}

	// A practice connection cannot be carried to the plugin.
	t.Setenv("CAIRN_HOME", "")
	practiceHome := f.clientHome(t, "codex-practice")
	_, practice := f.previewApply(t, "--client", "codex", "--home", practiceHome, "--practice", f.root, "--role", "recall")
	if field(t, practice, "messaging", "available") != false || !strings.Contains(field(t, practice, "messaging", "reason").(string), "hosted profile") {
		t.Fatalf("practice messaging = %v", practice["messaging"])
	}
}

// chmod follows symbolic links. A group-writable home reached through a
// linked --home or a linked parent gets the symbolic-link refusal and no
// command, so preview never suggests changing a directory elsewhere.
func TestConnectPreviewOffersNoChmodThroughALinkedComponent(t *testing.T) {
	f := newPracticeFixture(t)
	real := f.clientHome(t, "codex-real")
	if err := os.Chmod(real, 0o775); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(f.base, "codex-alias")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(f.base, filepath.Join(f.root, "base-alias")); err != nil {
		t.Fatal(err)
	}
	for _, home := range []string{filepath.Join(f.base, "codex-alias"), filepath.Join(f.root, "base-alias", "codex-real")} {
		data, err := connectRun(t, "preview", "--client", "codex", "--home", home, "--practice", f.root, "--role", "recall")
		if err == nil || !strings.Contains(err.Error(), "symbolic link") || strings.Contains(err.Error(), "chmod") || data["repairs"] != nil {
			t.Fatalf("%s: %v %v", home, err, data)
		}
	}
	if got := connectWritableRepairs([]string{filepath.Join(f.base, "codex-alias"), filepath.Join(f.root, "base-alias", "codex-real"), real}); !slices.Equal(got, []string{"chmod go-w -- " + connectShellWord(real)}) {
		t.Fatalf("repairs = %q", got)
	}
}
