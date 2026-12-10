package localapi

import (
	"encoding/json"
	"testing"
)

func TestRecallWindowCapabilitiesDeclaration(t *testing.T) {
	current := CurrentRecallWindowCapabilities()
	raw, err := json.Marshal(current)
	if err != nil {
		t.Fatal(err)
	}
	parsed, ok := ParseRecallWindowCapabilities(raw)
	if !ok || !parsed.SharedWindowV1 || parsed.Schema != RecallWindowCapabilitiesSchema {
		t.Fatalf("current declaration must parse: %+v %v", parsed, ok)
	}
	if _, ok := ParseRecallWindowCapabilities([]byte(`{"schema":"cairn.recall-window-capabilities/1","shared_window_v1":false}`)); !ok {
		t.Fatal("explicit false support must parse as a declaration")
	}
	for _, bad := range []string{
		``,
		`{"schema":"cairn.recall-window-capabilities/1"}`,
		`{"schema":"cairn.recall-window-capabilities/2","shared_window_v1":true}`,
		`{"schema":"cairn.recall-window-capabilities/1","shared_window_v1":true,"extra":true}`,
		`{"schema":"cairn.recall-window-capabilities/1","shared_window_v1":"true"}`,
	} {
		if _, ok := ParseRecallWindowCapabilities([]byte(bad)); ok {
			t.Fatalf("malformed declaration accepted: %s", bad)
		}
	}
	var version VersionResponse
	version.RecallWindowCapabilities = current
	encoded, err := json.Marshal(version)
	if err != nil {
		t.Fatal(err)
	}
	var back VersionResponse
	if err = json.Unmarshal(encoded, &back); err != nil || back.RecallWindowCapabilities == nil || !back.RecallWindowCapabilities.SharedWindowV1 {
		t.Fatalf("version round trip: %+v %v", back.RecallWindowCapabilities, err)
	}
}
