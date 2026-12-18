package installation

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The coordination hook finds its native process by name. A fresh profile
// names the harness, as the older installer did. An existing profile keeps
// its list, an empty list or no key at all, and Muse keeps its
// versioned-binary lookup.
func TestBuildUnboundProfilesNamesTheNativeProcess(t *testing.T) {
	for _, tc := range []struct {
		harness  Harness
		existing string
		want     any
	}{
		{HarnessCodex, "", []any{"codex"}},
		{HarnessClaude, "", []any{"claude"}},
		{HarnessHermes, "", []any{"hermes"}},
		{HarnessAgy, "", []any{"agy"}},
		{HarnessOpenCode, "", []any{"opencode"}},
		{HarnessCodex, `{"process_names":["codex","codex-x"]}`, []any{"codex", "codex-x"}},
		{HarnessCodex, `{"process_names":[]}`, []any{}},
		{HarnessCodex, `{"native_delivery":true}`, nil},
		{HarnessClaude, `{"native_delivery":true}`, nil},
		{HarnessMuse, "", nil},
		{HarnessMuse, `{"process_names":["muse-bin-x"]}`, []any{"muse-bin-x"}},
	} {
		rec := testRecordFixture()
		rec.Harness = tc.harness
		rec.Generation = nil
		_, coordRaw, err := BuildUnboundProfiles(UnboundProfileInput{
			Record: rec, CairnBinary: "/usr/local/bin/cairn", MemoryAbsent: true,
			CoordStateDir: "/srv/cairn/coordination/state/x", ExistingCoordination: []byte(tc.existing),
		})
		if err != nil {
			t.Fatalf("%s: %v", tc.harness, err)
		}
		var coord map[string]any
		if err := json.Unmarshal(coordRaw, &coord); err != nil {
			t.Fatal(err)
		}
		got, present := coord["process_names"]
		if tc.want == nil {
			if present {
				t.Fatalf("%s: process_names %v, want none", tc.harness, got)
			}
			continue
		}
		if b1, _ := json.Marshal(got); string(b1) != mustJSON(t, tc.want) {
			t.Fatalf("%s %q: process_names %s, want %s", tc.harness, tc.existing, b1, mustJSON(t, tc.want))
		}
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestBuildUnboundProfilesPreservesSettingsNumbersAndStripsBinding(t *testing.T) {
	rec := testRecordFixture()
	rec.Generation = nil
	rec.Roles = Roles{}
	rec.Access = AccessMemory

	existingMem := []byte(`{
  "cairn": "/old/cairn",
  "socket": "/old/api.sock",
  "token_file": "/old/token",
  "repo": "old-repo",
  "harness": "codex",
  "state_dir": "/srv/cairn/old-mem-state",
  "preview_model": "claude-haiku-4-5",
  "recall_model": "claude-sonnet-4-6",
  "recall_mode": "agent_tools",
  "capture_observations": false,
  "big_int": 900719925474099312345,
  "ratio": 1.25,
  "inbox_recall_binding": "/srv/cairn/old-gen/binding.json",
  "custom_exclusion": ["secret-dir"]
}`)
	existingCoord := []byte(`{
  "cairn": "/old/cairn",
  "socket": "/old/api.sock",
  "token_file": "/old/token",
  "repo": "old-repo",
  "harness": "codex",
  "binding": "codex-a",
  "state_dir": "/srv/cairn/coordination/state/codex-a",
  "native_delivery": true,
  "compact_inbox_version": 1,
  "notice_digest_version": 1,
  "notice_digest_window_seconds": 120,
  "large_counter": 900719925474099399999,
  "inbox_recall_binding": "/srv/cairn/old-gen/binding.json"
}`)

	memRaw, coordRaw, err := BuildUnboundProfiles(UnboundProfileInput{
		Record:               rec,
		CairnBinary:          "/usr/local/bin/cairn",
		ClaudeCLI:            "/usr/local/bin/claude",
		ExistingMemory:       existingMem,
		ExistingCoordination: existingCoord,
	})
	if err != nil {
		t.Fatalf("BuildUnboundProfiles: %v", err)
	}
	if !strings.Contains(string(memRaw), `"big_int":900719925474099312345`) || !strings.Contains(string(memRaw), `"ratio":1.25`) {
		t.Fatalf("memory profile did not preserve exact numbers: %s", memRaw)
	}
	if !strings.Contains(string(coordRaw), `"large_counter":900719925474099399999`) {
		t.Fatalf("coordination profile did not preserve exact numbers: %s", coordRaw)
	}

	var memMap, coordMap map[string]any
	if err := json.Unmarshal(memRaw, &memMap); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(coordRaw, &coordMap); err != nil {
		t.Fatal(err)
	}
	if _, hasBinding := memMap["inbox_recall_binding"]; hasBinding {
		t.Fatal("unbound memory profile must strip inbox_recall_binding")
	}
	if _, hasBinding := coordMap["inbox_recall_binding"]; hasBinding {
		t.Fatal("unbound coordination profile must strip inbox_recall_binding")
	}
	if memMap["preview_model"] != "claude-haiku-4-5" || memMap["recall_model"] != "claude-sonnet-4-6" ||
		memMap["recall_mode"] != "agent_tools" || memMap["capture_observations"] != false ||
		memMap["state_dir"] != "/srv/cairn/old-mem-state" || memMap["claude"] != "/usr/local/bin/claude" {
		t.Fatalf("memory profile lost preserved fields: %+v", memMap)
	}
	if coordMap["compact_inbox_version"] != float64(1) || coordMap["notice_digest_window_seconds"] != float64(120) ||
		coordMap["repo"] != "orchard" {
		t.Fatalf("coordination profile lost preserved fields: %+v", coordMap)
	}

	memOnlyNil, _, err := BuildUnboundProfiles(UnboundProfileInput{
		Record:               rec,
		CairnBinary:          "/usr/local/bin/cairn",
		ExistingCoordination: existingCoord,
		MemoryAbsent:         true,
	})
	if err != nil || memOnlyNil != nil {
		t.Fatalf("MemoryAbsent failed: mem=%v err=%v", memOnlyNil, err)
	}

	if _, _, err := BuildUnboundProfiles(UnboundProfileInput{
		Record:         rec,
		CairnBinary:    "/usr/local/bin/cairn",
		MemoryStateDir: "/srv/cairn/same",
		CoordStateDir:  "/srv/cairn/same",
	}); err == nil {
		t.Fatal("equal memory and coordination state_dir must be refused")
	}
}

func unboundTestFixture(t *testing.T) (base string, rec Record, memRaw, coordRaw []byte, binSrc string) {
	t.Helper()
	base = privateTestDir(t)
	binSrc = filepath.Join(base, "cairn-lifecycle-src")
	if err := os.WriteFile(binSrc, []byte("#!/bin/sh\necho fake-lifecycle-v1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	rec = Record{
		Schema:  RecordSchema,
		ID:      "codex-3f9a2c",
		Harness: HarnessCodex,
		Home:    filepath.Join(base, "codex-home"),
		State:   StatePending,
		Connection: Connection{
			Socket:      filepath.Join(base, "api.sock"),
			TokenFile:   filepath.Join(base, "codex.token"),
			Collection:  "orchard",
			Destination: "hosted",
		},
		Access:   AccessMessaging,
		Roles:    Roles{Recall: true, Inbox: true, Capture: true},
		Binding:  "codex-a",
		StateDir: filepath.Join(base, "coord-state"),
		Packages: map[string]Package{
			"cairn":       {Version: "0.2.0", SHA256: strings.Repeat("a", 64)},
			"cairn-skill": {Version: "0.2.0", SHA256: strings.Repeat("b", 64)},
		},
	}
	var err error
	memRaw, coordRaw, err = BuildUnboundProfiles(UnboundProfileInput{
		Record:         rec,
		CairnBinary:    "/usr/local/bin/cairn",
		MemoryStateDir: filepath.Join(base, "mem-state"),
		CoordStateDir:  rec.StateDir,
		RecallMode:     "agent_tools",
	})
	if err != nil {
		t.Fatal(err)
	}
	return base, rec, memRaw, coordRaw, binSrc
}

func buildRealBoundGeneration(t *testing.T, base, lifecycleBin, socket, tokenFile string) Pin {
	t.Helper()
	ctx := context.Background()
	stagerBin := filepath.Join(base, "cairn-stage-lifecycle")
	buildCmd := exec.CommandContext(ctx, "go", "build", "-o", stagerBin, "../../cmd/cairn-stage-lifecycle")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("build cairn-stage-lifecycle: %v\n%s", err, out)
	}
	boundRoot := filepath.Join(base, "bound-real")
	if err := os.Mkdir(boundRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	repoRoot, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	pyScript := `
import hashlib, json, sys
from pathlib import Path
sys.path.insert(0, sys.argv[1])
import coordination_config as cc
mem = dict(cairn="/usr/local/bin/cairn", socket=sys.argv[4], token_file=sys.argv[5], repo="orchard", harness="claude", state_dir=sys.argv[6], recall_mode="agent_tools", context_bytes=6000)
coord = dict(cairn="/usr/local/bin/cairn", socket=sys.argv[4], token_file=sys.argv[5], repo="orchard", harness="claude", binding="claude-bound", state_dir=sys.argv[7], native_delivery=True)
cc.stage_bound_go_lifecycle(sys.argv[2], sys.argv[3], sys.argv[8], mem, coord)
manifest = next((Path(sys.argv[8]) / "generations").glob("selection-*")) / "manifest.json"
print(json.dumps(dict(path=str(manifest), sha256=hashlib.sha256(manifest.read_bytes()).hexdigest())))
`
	pyCmd := exec.CommandContext(ctx, "python3", "-B", "-c", pyScript,
		filepath.Join(repoRoot, "scripts"), stagerBin, lifecycleBin,
		socket, tokenFile, filepath.Join(base, "bound-mem-state"), filepath.Join(base, "bound-coord-state"), boundRoot)
	pyOut, err := pyCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("stage_bound_go_lifecycle failed: %v\n%s", err, pyOut)
	}
	var manifest Pin
	if err := json.Unmarshal(pyOut, &manifest); err != nil {
		t.Fatalf("parse stage_bound_go_lifecycle output %q: %v", pyOut, err)
	}
	return manifest
}

func TestStageUnboundGenerationAndVerify(t *testing.T) {
	ctx := context.Background()
	base, rec, memRaw, coordRaw, binSrc := unboundTestFixture(t)
	installRoot := filepath.Join(base, "lifecycle")

	gen, err := StageUnboundGeneration(ctx, UnboundGenerationOptions{
		InstallRoot:         installRoot,
		LifecycleBinaryPath: binSrc,
		MemoryConfig:        memRaw,
		CoordinationConfig:  coordRaw,
	})
	if err != nil {
		t.Fatalf("StageUnboundGeneration: %v", err)
	}
	if err := VerifyGeneration(ctx, gen); err != nil {
		t.Fatalf("VerifyGeneration: %v", err)
	}

	store, err := NewStore(filepath.Join(base, "installations"))
	if err != nil {
		t.Fatal(err)
	}
	rec.Generation = &gen
	rec.State = StateActive
	if err := store.Create(rec); err != nil {
		t.Fatal(err)
	}
	binSrcV2 := filepath.Join(base, "cairn-lifecycle-v2")
	if err := os.WriteFile(binSrcV2, []byte("#!/bin/sh\necho fake-lifecycle-v2\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	upgraded, err := UpgradeUnboundGeneration(ctx, store, rec.ID, UpgradeUnboundOptions{
		InstallRoot:         installRoot,
		LifecycleBinaryPath: binSrcV2,
	})
	if err != nil {
		t.Fatalf("UpgradeUnboundGeneration: %v", err)
	}
	if upgraded.Previous == nil || upgraded.Previous.Receipt != gen.Receipt || upgraded.Generation.Receipt == gen.Receipt {
		t.Fatalf("upgrade did not retain previous or advance generation: %+v", upgraded)
	}
	if err := VerifyGeneration(ctx, *upgraded.Generation); err != nil {
		t.Fatalf("VerifyGeneration upgraded: %v", err)
	}
	rolled, err := store.RollbackGeneration(rec.ID)
	if err != nil || rolled.Previous != nil || rolled.Generation.Receipt != gen.Receipt {
		t.Fatalf("RollbackGeneration mismatch: %+v %v", rolled, err)
	}

	for _, kind := range []string{"receipt-pin", "launcher-mode", "launcher-bytes"} {
		t.Run("tamper-"+kind, func(t *testing.T) {
			subBase, _, subMem, subCoord, subBin := unboundTestFixture(t)
			subGen, err := StageUnboundGeneration(ctx, UnboundGenerationOptions{
				InstallRoot:         filepath.Join(subBase, "lifecycle"),
				LifecycleBinaryPath: subBin,
				MemoryConfig:        subMem,
				CoordinationConfig:  subCoord,
			})
			if err != nil {
				t.Fatalf("StageUnboundGeneration: %v", err)
			}
			switch kind {
			case "receipt-pin":
				subGen.Receipt.SHA256 = strings.Repeat("0", 64)
			case "launcher-mode":
				if err := os.Chmod(subGen.Launchers.Coordination15.Path, 0o600); err != nil {
					t.Fatal(err)
				}
			case "launcher-bytes":
				p := subGen.Launchers.Memory.Path
				if err := os.Chmod(p, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte("#!/bin/sh\nexec /tampered\n"), 0o500); err != nil {
					t.Fatal(err)
				}
			}
			if err := VerifyGeneration(ctx, subGen); err == nil {
				t.Fatalf("%s: expected VerifyGeneration to fail", kind)
			}
		})
	}
}

func TestVerifyGenerationRejectsOtherGenerationLaunchers(t *testing.T) {
	ctx := context.Background()
	base, _, memRaw, coordRaw, binSrc := unboundTestFixture(t)
	installRoot := filepath.Join(base, "lifecycle")
	binSrcV2 := filepath.Join(base, "cairn-lifecycle-v2")
	if err := os.WriteFile(binSrcV2, []byte("#!/bin/sh\necho fake-lifecycle-v2\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	genA, err := StageUnboundGeneration(ctx, UnboundGenerationOptions{
		InstallRoot:         installRoot,
		LifecycleBinaryPath: binSrc,
		MemoryConfig:        memRaw,
		CoordinationConfig:  coordRaw,
	})
	if err != nil {
		t.Fatalf("StageUnboundGeneration A: %v", err)
	}
	genB, err := StageUnboundGeneration(ctx, UnboundGenerationOptions{
		InstallRoot:         installRoot,
		LifecycleBinaryPath: binSrcV2,
		MemoryConfig:        memRaw,
		CoordinationConfig:  coordRaw,
	})
	if err != nil {
		t.Fatalf("StageUnboundGeneration B: %v", err)
	}

	swapped := genA
	swapped.Launchers.Memory = genB.Launchers.Memory
	if err := VerifyGeneration(ctx, swapped); err == nil {
		t.Fatal("VerifyGeneration must refuse launcher from another generation")
	}
}

func TestAdoptBoundGenerationFromRealInstaller(t *testing.T) {
	ctx := context.Background()
	base, rec, _, _, binSrc := unboundTestFixture(t)
	manifest := buildRealBoundGeneration(t, base, binSrc, rec.Connection.Socket, rec.Connection.TokenFile)

	adopted, info, err := AdoptBoundGeneration(ctx, AdoptBoundOptions{Manifest: manifest})
	if err != nil {
		t.Fatalf("AdoptBoundGeneration on real installer output: %v", err)
	}
	if !adopted.Bound || !info.Bound || info.Binding != "claude-bound" || info.Harness != HarnessClaude ||
		adopted.Launchers.Memory == nil || adopted.Launchers.MemoryCapture == nil || adopted.Launchers.Coordination15 == nil {
		t.Fatalf("unexpected adopted bound result: gen=%+v info=%+v", adopted, info)
	}
	if err := VerifyGeneration(ctx, adopted); err != nil {
		t.Fatalf("VerifyGeneration on adopted bound generation: %v", err)
	}
}

func TestUpgradeUnboundGenerationRefusesConcurrentChangeToBound(t *testing.T) {
	ctx := context.Background()
	base, rec, memRaw, coordRaw, binSrc := unboundTestFixture(t)
	installRoot := filepath.Join(base, "lifecycle")
	binSrcV2 := filepath.Join(base, "cairn-lifecycle-v2")
	if err := os.WriteFile(binSrcV2, []byte("#!/bin/sh\necho fake-lifecycle-v2\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	genA, err := StageUnboundGeneration(ctx, UnboundGenerationOptions{
		InstallRoot:         installRoot,
		LifecycleBinaryPath: binSrc,
		MemoryConfig:        memRaw,
		CoordinationConfig:  coordRaw,
	})
	if err != nil {
		t.Fatalf("StageUnboundGeneration A: %v", err)
	}

	manifest := buildRealBoundGeneration(t, base, binSrc, rec.Connection.Socket, rec.Connection.TokenFile)
	adopted, _, err := AdoptBoundGeneration(ctx, AdoptBoundOptions{Manifest: manifest})
	if err != nil {
		t.Fatalf("AdoptBoundGeneration: %v", err)
	}

	store, err := NewStore(filepath.Join(base, "installations"))
	if err != nil {
		t.Fatal(err)
	}
	rec.Generation = &genA
	rec.State = StateActive
	if err := store.Create(rec); err != nil {
		t.Fatal(err)
	}

	if _, err := upgradeUnboundGeneration(ctx, store, rec.ID, UpgradeUnboundOptions{
		InstallRoot:         installRoot,
		LifecycleBinaryPath: binSrcV2,
	}, func(at string) error {
		if at == "before:save" {
			_, err := store.Update(rec.ID, func(cur *Record) error {
				b := adopted
				cur.Generation = &b
				return nil
			})
			return err
		}
		return nil
	}); err == nil {
		t.Fatal("upgradeUnboundGeneration must refuse when generation changed to bound before save")
	}

	afterRace, err := store.Load(rec.ID)
	if err != nil || afterRace.Generation == nil || !afterRace.Generation.Bound {
		t.Fatalf("concurrent bound generation was overwritten: %+v %v", afterRace, err)
	}
}

func TestProfileOutputObservationOptOut(t *testing.T) {
	for _, tc := range []struct {
		coord, mem string
		disabled   bool
	}{
		{`{}`, "", false},
		{`{}`, `{"recall_observations":false}`, true},
		{`{"delivery_observations":false}`, `{"recall_observations":true}`, true},
		{`{"delivery_observations":true}`, `{}`, false},
	} {
		got, err := profileInfoFromBytes([]byte(tc.coord), []byte(tc.mem), false)
		if err != nil || got.OutputObservationsDisabled != tc.disabled {
			t.Errorf("profile %v: disabled=%v err=%v", tc, got.OutputObservationsDisabled, err)
		}
	}
}
