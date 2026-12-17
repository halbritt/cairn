package installation

import (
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
	raw, err := EncodeRecord(readOnly)
	if err != nil {
		t.Fatalf("read-only record without generation failed: %v", err)
	}
	if _, err := DecodeRecord(raw); err != nil {
		t.Fatalf("DecodeRecord read-only failed: %v", err)
	}
}

func TestDecodeRecordRefusesUnknownCaseVariantDuplicatesAndInvariants(t *testing.T) {
	baseRaw, err := EncodeRecord(testRecordFixture())
	if err != nil {
		t.Fatal(err)
	}
	s := string(baseRaw)
	replace := func(old, next string) []byte {
		if !strings.Contains(s, old) {
			t.Fatalf("fixture missing %q", old)
		}
		return []byte(strings.Replace(s, old, next, 1))
	}

	cases := map[string][]byte{
		"case-variant override": replace(`"state":"active",`, `"state":"pending","State":"active",`),
		"wrong-case key":        replace(`"state":"active",`, `"State":"active",`),
		"nested case-variant":   replace(`"recall":true,`, `"recall":false,"Recall":true,`),
		"unknown top field":     replace(`"schema":"cairn.installation/1",`, `"schema":"cairn.installation/1","extra":true,`),
		"unknown nested field":  replace(`"collection":"orchard",`, `"collection":"orchard","token":"secret",`),
		"unknown package key":   replace(`"cairn-skill":{`, `"other":{"version":"1","sha256":"`+strings.Repeat("a", 64)+`"},"cairn-skill":{`),
		"null roles":            replace(`"roles":{"recall":true,"inbox":true,"capture":true}`, `"roles":null`),
		"missing state":         replace(`"state":"active",`, ``),
		"invalid id traversal":  replace(`"id":"codex-3f9a2c"`, `"id":"../escape"`),
		"invalid id uppercase":  replace(`"id":"codex-3f9a2c"`, `"id":"Codex-1"`),
		"unsupported harness":   replace(`"harness":"codex"`, `"harness":"other"`),
		"invalid destination":   replace(`"destination":"hosted"`, `"destination":"remote"`),
		"inbox without message": replace(`"access":"messaging"`, `"access":"memory"`),
		"readonly with recall":  replace(`"access":"messaging"`, `"access":"read-only"`),
		"duplicate key":         replace(`"id":"codex-3f9a2c",`, `"id":"codex-3f9a2c","id":"codex-3f9a2c",`),
		"trailing json":         append(append([]byte(nil), baseRaw...), []byte("{}")...),
		"unpaired surrogate":    replace(`"orchard"`, `"orchard\ud800"`),
		"non-object json":       []byte(`[]`),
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
