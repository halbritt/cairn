package localapi

import (
	"testing"

	"github.com/halbritt/cairn/core"
)

// Only the absence of the declaration selects the ordinary write. A known
// declaration is believed; an unknown one is an error.
func TestWriteCapabilitiesAreReadStrictly(t *testing.T) {
	for name, tc := range map[string]struct {
		caps   *WriteCapabilities
		served bool
		code   string
	}{
		"older server":   {nil, false, ""},
		"current server": {CurrentWriteCapabilities(), true, ""},
		"not served":     {&WriteCapabilities{Schema: WriteCapabilitiesSchema}, false, ""},
		"future schema":  {&WriteCapabilities{Schema: "cairn.write-capabilities/2", WorkstreamCheckpoint: true}, false, "PROTOCOL_UNSUPPORTED"},
		"no schema":      {&WriteCapabilities{WorkstreamCheckpoint: true}, false, "PROTOCOL_UNSUPPORTED"},
	} {
		served, err := tc.caps.servesWorkstreamCheckpoint()
		if served != tc.served || core.Code(err) != tc.code && !(tc.code == "" && err == nil) {
			t.Fatalf("%s: served=%v err=%v", name, served, err)
		}
	}
	// The declaration describes the binary: it needs no store.
	if caps := CurrentWriteCapabilities(); caps.Schema != WriteCapabilitiesSchema || !caps.Writer || !caps.WorkstreamCheckpoint {
		t.Fatalf("declaration: %+v", caps)
	}
}
