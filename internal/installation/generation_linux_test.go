package installation

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/halbritt/cairn/internal/lifecycle/install"
)

func TestBuildUnboundProfilesPreservesSettingsAndStripsBinding(t *testing.T) {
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

func TestStageUnboundGenerationAdoptBoundVerifyUpgradeAndTamper(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	installRoot := filepath.Join(base, "lifecycle")
	storeDir := filepath.Join(base, "installations")
	binSrc := filepath.Join(base, "cairn-lifecycle-src")
	if err := os.WriteFile(binSrc, []byte("#!/bin/sh\necho fake-lifecycle-v1\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	rec := Record{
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

	memRaw, coordRaw, err := BuildUnboundProfiles(UnboundProfileInput{
		Record:         rec,
		CairnBinary:    "/usr/local/bin/cairn",
		MemoryStateDir: filepath.Join(base, "mem-state"),
		CoordStateDir:  rec.StateDir,
		RecallMode:     "agent_tools",
	})
	if err != nil {
		t.Fatal(err)
	}

	gen, err := StageUnboundGeneration(ctx, UnboundGenerationOptions{
		InstallRoot:         installRoot,
		LifecycleBinaryPath: binSrc,
		MemoryConfig:        memRaw,
		CoordinationConfig:  coordRaw,
	})
	if err != nil {
		t.Fatalf("StageUnboundGeneration: %v", err)
	}

	if gen.Bound || gen.MemoryConfig == nil || gen.Launchers.Memory == nil || gen.Launchers.MemoryCapture == nil || gen.Launchers.Coordination2 == nil || gen.Launchers.Coordination15 == nil {
		t.Fatalf("incomplete unbound generation: %+v", gen)
	}
	if err := VerifyGeneration(ctx, gen); err != nil {
		t.Fatalf("VerifyGeneration: %v", err)
	}

	store, err := NewStore(storeDir)
	if err != nil {
		t.Fatal(err)
	}
	rec.Generation = &gen
	rec.State = StateActive
	if err := store.Create(rec); err != nil {
		t.Fatal(err)
	}

	// Upgrade with a new binary and verify Previous + untouched Packages.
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
	if upgraded.Packages["cairn"] != rec.Packages["cairn"] || upgraded.Packages["cairn-skill"] != rec.Packages["cairn-skill"] {
		t.Fatal("upgrade modified package pins")
	}

	// Tamper checks: modifying receipt, launcher, mode, or binary must fail VerifyGeneration.
	for _, kind := range []string{"launcher-bytes", "launcher-mode", "receipt-pin"} {
		t.Run("tamper-"+kind, func(t *testing.T) {
			tampered := *upgraded.Generation
			switch kind {
			case "launcher-bytes":
				p := tampered.Launchers.Memory.Path
				if err := os.Chmod(p, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte("#!/bin/sh\nexec /tampered\n"), 0o500); err != nil {
					t.Fatal(err)
				}
			case "launcher-mode":
				if err := os.Chmod(tampered.Launchers.Coordination15.Path, 0o600); err != nil {
					t.Fatal(err)
				}
			case "receipt-pin":
				tampered.Receipt.SHA256 = strings.Repeat("0", 64)
			}
			if err := VerifyGeneration(ctx, tampered); err == nil {
				t.Fatalf("%s: expected VerifyGeneration to fail", kind)
			}
		})
	}

	// Bound generation adoption test: stage a bound generation (enabled: true)
	// and verify AdoptBoundGeneration adopts it unchanged.
	boundRoot := filepath.Join(base, "bound-root")
	if unlock, err := prepareAndLockInstallRoot(boundRoot); err != nil {
		t.Fatal(err)
	} else {
		unlock()
	}
	boundBinSHA, err := hashRegularFile(binSrc)
	if err != nil {
		t.Fatal(err)
	}
	stagedBoundBin, err := install.StageBinary(ctx, filepath.Join(boundRoot, "bin"), binSrc, boundBinSHA)
	if err != nil {
		t.Fatal(err)
	}
	boundGenID := "22222222-3333-4444-5555-666666666666"
	boundGenDir := filepath.Join(boundRoot, "generations", "selection-"+boundGenID)
	bindingPath := filepath.Join(boundGenDir, "binding.json")
	boundMemRaw := []byte(`{"cairn":"/usr/local/bin/cairn","socket":"` + rec.Connection.Socket + `","token_file":"` + rec.Connection.TokenFile + `","repo":"orchard","harness":"claude","state_dir":"` + filepath.Join(base, "bound-mem") + `","recall_mode":"agent_tools","inbox_recall_binding":"` + bindingPath + `"}` + "\n")
	boundCoordRaw := []byte(`{"cairn":"/usr/local/bin/cairn","socket":"` + rec.Connection.Socket + `","token_file":"` + rec.Connection.TokenFile + `","repo":"orchard","harness":"claude","binding":"claude-bound","state_dir":"` + filepath.Join(base, "bound-coord") + `","native_delivery":true,"inbox_recall_binding":"` + bindingPath + `"}` + "\n")
	boundBinPin := Pin{Path: stagedBoundBin.Path, SHA256: stagedBoundBin.SHA256}
	boundMemPin := Pin{Path: filepath.Join(boundGenDir, "memory.json"), SHA256: sha256Hex(boundMemRaw)}
	boundCoordPin := Pin{Path: filepath.Join(boundGenDir, "coordination-0.json"), SHA256: sha256Hex(boundCoordRaw)}
	boundBindingRaw, err := canonicalASCIIJSON(map[string]any{
		"schema": binaryBindingSchema, "enabled": true, "binary": boundBinPin,
		"memory_config": boundMemPin, "coordination_configs": []Pin{boundCoordPin},
	})
	if err != nil {
		t.Fatal(err)
	}
	boundBindingPin := Pin{Path: bindingPath, SHA256: sha256Hex(boundBindingRaw)}
	boundReceiptRaw, err := canonicalASCIIJSON(map[string]any{
		"schema": goOnlyCompatibilitySchema, "source_revision": "bound-test",
		"binary": boundBinPin, "binding": map[string]string{"path": boundBindingPin.Path, "sha256": boundBindingPin.SHA256, "schema": binaryBindingSchema},
		"memory_config": boundMemPin, "coordination_configs": []Pin{boundCoordPin},
	})
	if err != nil {
		t.Fatal(err)
	}
	boundReceiptPin := Pin{Path: filepath.Join(boundGenDir, "receipt.json"), SHA256: sha256Hex(boundReceiptRaw)}
	boundLaunchRoot := filepath.Join(boundRoot, "launch")
	boundAnchors := map[string]any{}
	for _, row := range []struct {
		label, role, cfg string
		timeout          string
	}{
		{"memory:0:13", "memory", boundMemPin.Path, "13"},
		{"memory:0:150", "memory", boundMemPin.Path, "150"},
		{"coordination:1:2", "coordination", boundCoordPin.Path, "2"},
		{"coordination:1:15", "coordination", boundCoordPin.Path, "15"},
	} {
		vec := []string{boundBinPin.Path, row.role, "--receipt", boundReceiptPin.Path, "--receipt-sha256", boundReceiptPin.SHA256, "--role", row.role, "--entrypoint", row.role + ".py", "--config", row.cfg, "--hook-timeout", row.timeout, "--launch-root", boundLaunchRoot, "--shell", defaultShell}
		vr, _ := canonicalASCIIJSON(vec)
		boundAnchors[row.label] = map[string]any{"vector": vec, "vector_sha256": sha256Hex(vr), "shell": defaultShell}
	}
	boundSelectionRaw, err := canonicalASCIIJSON(map[string]any{
		"schema": selectionSchema, "generation_id": boundGenID, "receipt": boundReceiptPin,
		"components": []any{}, "launchers": map[string]any{}, "anchors": boundAnchors,
	})
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := stagePayloadFiles(ctx, filepath.Join(boundRoot, "generations"), boundRoot, boundGenID, map[string][]byte{
		"binding.json": boundBindingRaw, "coordination-0.json": boundCoordRaw, "memory.json": boundMemRaw,
		"receipt.json": boundReceiptRaw, "selection.json": boundSelectionRaw,
	})
	if err != nil {
		t.Fatal(err)
	}

	adopted, info, err := AdoptBoundGeneration(ctx, AdoptBoundOptions{
		Manifest:              Pin{Path: manifest.Path, SHA256: manifest.SHA256},
		StageMissingLaunchers: true,
	})
	if err != nil {
		t.Fatalf("AdoptBoundGeneration: %v", err)
	}
	if !adopted.Bound || !info.Bound || info.Binding != "claude-bound" || info.Harness != HarnessClaude {
		t.Fatalf("unexpected adopted bound result: gen=%+v info=%+v", adopted, info)
	}
	// Verify binding.json remains enabled: true and untouched.
	afterBinding, err := os.ReadFile(bindingPath)
	if err != nil || string(afterBinding) != string(boundBindingRaw) {
		t.Fatalf("AdoptBoundGeneration altered binding.json: %v", err)
	}
	boundRec := rec
	boundRec.ID = "claude-bound1"
	boundRec.Harness = HarnessClaude
	boundRec.Generation = &adopted
	boundRec.Previous = nil
	if err := store.Create(boundRec); err != nil {
		t.Fatal(err)
	}
	if _, err := UpgradeUnboundGeneration(ctx, store, boundRec.ID, UpgradeUnboundOptions{
		InstallRoot: boundRoot, LifecycleBinaryPath: binSrcV2,
	}); err == nil {
		t.Fatal("UpgradeUnboundGeneration must refuse to overwrite a bound generation")
	}
}
