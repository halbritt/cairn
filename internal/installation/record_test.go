package installation

import (
	"encoding/json"
	"strings"
	"testing"
)

func testRecordFixture() Record {
	digest := strings.Repeat("a", 64)
	gen := &Generation{
		Manifest:           Pin{Path: "/srv/cairn/generations/selection-11111111-2222-3333-4444-555555555555/manifest.json", SHA256: digest},
		Receipt:            Pin{Path: "/srv/cairn/generations/selection-11111111-2222-3333-4444-555555555555/receipt.json", SHA256: digest},
		Binary:             Pin{Path: "/srv/cairn/bin/" + digest + "/cairn", SHA256: digest},
		Binding:            Pin{Path: "/srv/cairn/generations/selection-11111111-2222-3333-4444-555555555555/binding.json", SHA256: digest},
		Bound:              false,
		MemoryConfig:       &Pin{Path: "/srv/cairn/generations/selection-11111111-2222-3333-4444-555555555555/memory.json", SHA256: digest},
		CoordinationConfig: Pin{Path: "/srv/cairn/generations/selection-11111111-2222-3333-4444-555555555555/coordination-0.json", SHA256: digest},
		Launchers: Launchers{
			Memory:         &Pin{Path: "/srv/cairn/launch/" + digest + "/inbox", SHA256: digest},
			MemoryCapture:  &Pin{Path: "/srv/cairn/launch/" + strings.Repeat("b", 64) + "/inbox", SHA256: strings.Repeat("b", 64)},
			Coordination2:  &Pin{Path: "/srv/cairn/launch/" + strings.Repeat("c", 64) + "/inbox", SHA256: strings.Repeat("c", 64)},
			Coordination15: &Pin{Path: "/srv/cairn/launch/" + strings.Repeat("d", 64) + "/inbox", SHA256: strings.Repeat("d", 64)},
		},
	}
	return Record{
		Schema:  RecordSchema,
		ID:      "codex-3f9a2c",
		Harness: HarnessCodex,
		Home:    "/srv/homes/codex-a",
		State:   StateActive,
		Connection: Connection{
			Socket:      "/srv/cairn/api.sock",
			TokenFile:   "/srv/cairn/event-profiles/codex.token",
			Collection:  "orchard",
			Destination: "hosted",
		},
		Access:     AccessMessaging,
		Roles:      Roles{Recall: true, Inbox: true, Capture: true},
		Generation: gen,
		Binding:    "codex-a",
		StateDir:   "/srv/cairn/coordination/state/codex-a",
		Packages: map[string]Package{
			"cairn":       {Version: "0.2.0", SHA256: strings.Repeat("e", 64)},
			"cairn-skill": {Version: "0.2.0", SHA256: strings.Repeat("f", 64)},
		},
	}
}

func TestRecordValidAndRoundTrip(t *testing.T) {
	for _, h := range []Harness{HarnessClaude, HarnessCodex, HarnessMuse, HarnessAgy, HarnessOpenCode, HarnessHermes} {
		id, err := NewID(h)
		if err != nil || !ValidID(id) {
			t.Fatalf("NewID(%s): id=%q err=%v", h, id, err)
		}
		rec := testRecordFixture()
		rec.ID = id
		rec.Harness = h
		raw, err := EncodeRecord(rec)
		if err != nil {
			t.Fatalf("EncodeRecord(%s): %v", h, err)
		}
		got, err := DecodeRecord(raw)
		if err != nil {
			t.Fatalf("DecodeRecord(%s): %v", h, err)
		}
		if got.ID != rec.ID || got.Harness != h || !got.IsActive() || !got.MessagingEnabled() {
			t.Fatalf("round-trip mismatch for %s: %+v", h, got)
		}
	}

	readOnly := testRecordFixture()
	readOnly.Access = AccessReadOnly
	readOnly.Roles = Roles{}
	readOnly.Generation = nil
	readOnly.Binding = ""
	readOnly.StateDir = ""
	if _, err := EncodeRecord(readOnly); err != nil {
		t.Fatalf("read-only record without generation failed: %v", err)
	}
}

func TestDecodeRecordRefusesUnknownDuplicatesAndInvalidInvariants(t *testing.T) {
	baseRaw, err := EncodeRecord(testRecordFixture())
	if err != nil {
		t.Fatal(err)
	}

	mutateMap := func(fn func(map[string]any)) []byte {
		var m map[string]any
		if err := json.Unmarshal(baseRaw, &m); err != nil {
			t.Fatal(err)
		}
		fn(m)
		raw, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}

	cases := map[string][]byte{
		"unknown top field": mutateMap(func(m map[string]any) { m["extra"] = true }),
		"unknown connection field": mutateMap(func(m map[string]any) {
			m["connection"].(map[string]any)["token"] = "secret"
		}),
		"unknown launcher field": mutateMap(func(m map[string]any) {
			m["generation"].(map[string]any)["launchers"].(map[string]any)["extra"] = map[string]any{"path": "/a", "sha256": strings.Repeat("a", 64)}
		}),
		"unknown package key": mutateMap(func(m map[string]any) {
			m["packages"].(map[string]any)["other"] = map[string]any{"version": "1", "sha256": strings.Repeat("a", 64)}
		}),
		"null roles":            mutateMap(func(m map[string]any) { m["roles"] = nil }),
		"null connection":       mutateMap(func(m map[string]any) { m["connection"] = nil }),
		"missing state":         mutateMap(func(m map[string]any) { delete(m, "state") }),
		"invalid id traversal":  mutateMap(func(m map[string]any) { m["id"] = "../escape" }),
		"invalid id uppercase":  mutateMap(func(m map[string]any) { m["id"] = "Codex-1" }),
		"unsupported harness":   mutateMap(func(m map[string]any) { m["harness"] = "other" }),
		"invalid state":         mutateMap(func(m map[string]any) { m["state"] = "unknown" }),
		"invalid destination":   mutateMap(func(m map[string]any) { m["connection"].(map[string]any)["destination"] = "remote" }),
		"inbox without message": mutateMap(func(m map[string]any) { m["access"] = "memory" }),
		"readonly with recall": mutateMap(func(m map[string]any) {
			m["access"] = "read-only"
			m["roles"] = map[string]any{"recall": true, "inbox": false, "capture": false}
		}),
		"roles without gen":  mutateMap(func(m map[string]any) { delete(m, "generation") }),
		"duplicate key":      []byte(strings.Replace(string(baseRaw), `"id": "codex-3f9a2c",`, `"id": "codex-3f9a2c", "id": "codex-3f9a2c",`, 1)),
		"trailing json":      append(append([]byte(nil), baseRaw...), []byte("{}")...),
		"unpaired surrogate": []byte(strings.Replace(string(baseRaw), `"orchard"`, `"orchard\ud800"`, 1)),
		"non-object json":    []byte(`[]`),
	}

	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := DecodeRecord(raw); err == nil {
				t.Fatalf("%s: expected DecodeRecord to refuse", name)
			}
		})
	}
}

func TestRecordHelpersAndAccessWidening(t *testing.T) {
	rec := testRecordFixture()
	for _, st := range []State{StatePending, StateOff} {
		rec.State = st
		if rec.IsActive() || rec.MessagingEnabled() {
			t.Fatalf("state %s must not be active or allow messaging", st)
		}
	}

	if err := CheckAccessNotWidened(AccessMessaging, AccessMemory, "orchard", "orchard", "hosted", "hosted"); err != nil {
		t.Fatalf("narrowing should be allowed: %v", err)
	}
	if err := CheckAccessNotWidened(AccessMemory, AccessReadOnly, "orchard", "orchard", "local", "local"); err != nil {
		t.Fatalf("narrowing to read-only should be allowed: %v", err)
	}
	for _, tc := range []struct {
		name           string
		oldAcc, newAcc Access
		oldCol, newCol string
		oldDst, newDst string
	}{
		{"read-only to memory", AccessReadOnly, AccessMemory, "orchard", "orchard", "hosted", "hosted"},
		{"memory to messaging", AccessMemory, AccessMessaging, "orchard", "orchard", "hosted", "hosted"},
		{"collection change", AccessMessaging, AccessMessaging, "orchard", "other", "hosted", "hosted"},
		{"local to hosted", AccessMemory, AccessMemory, "orchard", "orchard", "local", "hosted"},
		{"hosted to local", AccessMemory, AccessMemory, "orchard", "orchard", "hosted", "local"},
	} {
		if err := CheckAccessNotWidened(tc.oldAcc, tc.newAcc, tc.oldCol, tc.newCol, tc.oldDst, tc.newDst); err == nil {
			t.Fatalf("%s: expected widening conflict", tc.name)
		}
	}
}

func TestGenerationLauncherSelection(t *testing.T) {
	rec := testRecordFixture()
	if p, timeout, ok := rec.Generation.CoordinationLauncher("SessionEnd"); !ok || timeout != 2 || p.Path != rec.Generation.Launchers.Coordination2.Path {
		t.Fatalf("SessionEnd coordination launcher: ok=%v timeout=%d p=%v", ok, timeout, p)
	}
	if p, timeout, ok := rec.Generation.CoordinationLauncher("SessionStart"); !ok || timeout != 15 || p.Path != rec.Generation.Launchers.Coordination15.Path {
		t.Fatalf("SessionStart coordination launcher: ok=%v timeout=%d p=%v", ok, timeout, p)
	}
	if p, op, timeout, ok := rec.Generation.MemoryLauncher("PreCompact"); !ok || op != "memory-capture" || timeout != 150 || p.Path != rec.Generation.Launchers.MemoryCapture.Path {
		t.Fatalf("PreCompact memory launcher: ok=%v op=%s timeout=%d p=%v", ok, op, timeout, p)
	}
	if p, op, timeout, ok := rec.Generation.MemoryLauncher("UserPromptSubmit"); !ok || op != "memory" || timeout != 13 || p.Path != rec.Generation.Launchers.Memory.Path {
		t.Fatalf("UserPromptSubmit memory launcher: ok=%v op=%s timeout=%d p=%v", ok, op, timeout, p)
	}
}
