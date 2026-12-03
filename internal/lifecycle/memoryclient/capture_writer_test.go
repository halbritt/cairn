package memoryclient_test

import (
	"context"
	"io"
	"net/http"
	"reflect"
	"testing"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/internal/lifecycle/memoryclient"
	"github.com/halbritt/cairn/localapi"
)

// A capture that names its conversation sends the writer on mutations only and
// keeps the workstream on the checkpoint operation.
func TestCaptureNamesItsWriter(t *testing.T) {
	writer := core.MemoryWriter{NativeSessionID: "conversation-1"}
	input := func(t *testing.T) memoryclient.CaptureInput {
		in := captureUpdates(t, "old")
		in.ProjectBase = "p"
		in.Selection = captureSelection(t, "cp", "T", captureNote("old", "decision", "", "a"))
		in.Handoffs = []memoryclient.CaptureRecord{{RecordID: "handoff", Version: 3, Body: "Handoff: p / T\n\nold"}}
		return in
	}
	t.Run("WriterAndCheckpointOperation", func(t *testing.T) {
		api, seen := fixture(t, func(w http.ResponseWriter, _ *http.Request, call requestCapture) {
			switch call.operation {
			case "revise":
				// The store saved the worker's note as a proposal; the record is unchanged.
				success(t, w, map[string]any{"record_id": "old", "version": 7, "documentarian": map[string]any{"campaign": "c", "disposition": "pending"}})
			case "workstream-checkpoint":
				success(t, w, map[string]any{"record_id": "handoff", "version": 4})
			default:
				t.Errorf("unexpected capture operation %q", call.operation)
			}
		})
		c := client(t, api, memoryclient.Options{Scope: scope, Writer: &writer})
		result, err := c.CommitCaptureSelection(context.Background(), input(t))
		if err != nil || !reflect.DeepEqual(result.Saved, []string{"old", "handoff"}) || result.Workstream == nil || *result.Workstream != "Handoff: p / T" {
			t.Fatalf("capture: %+v, %v", result, err)
		}
		captureOps(t, seen, "revise", "workstream-checkpoint")
		calls := seen.snapshot()
		for _, call := range calls {
			if got := call.header.Values(localapi.WriterHeader); len(got) != 1 || got[0] != localapi.EncodeWriter(writer) {
				t.Fatalf("%s writer header %q", call.operation, got)
			}
		}
		body := decode(t, calls[1].body).(map[string]any)
		previous, _ := body["previous"].(map[string]any)
		if body["repo"] != scope.Repo || body["body"] != "Handoff: p / T\n\ncp" || body["sensitivity"] != "shareable" ||
			previous["record_id"] != "handoff" || previous["version"].(interface{ String() string }).String() != "3" {
			t.Fatalf("checkpoint request: %s", calls[1].body)
		}
		if _, err := uuid.Parse(body["request_id"].(string)); err != nil {
			t.Fatalf("checkpoint request identity: %s", calls[1].body)
		}
	})
	t.Run("ReadsCarryNoWriter", func(t *testing.T) {
		api, seen := captureAPI(t, nil, nil)
		c := client(t, api, memoryclient.Options{Scope: scope, Writer: &writer})
		if _, err := c.Checkpoint(context.Background(), "Handoff: p / T"); err != nil {
			t.Fatal(err)
		}
		for _, call := range seen.snapshot() {
			if len(call.header.Values(localapi.WriterHeader)) != 0 {
				t.Fatalf("%s carried a writer", call.operation)
			}
		}
	})
	t.Run("OlderServerKeepsTheOrdinaryWrite", func(t *testing.T) {
		api, seen := fixture(t, func(w http.ResponseWriter, _ *http.Request, call requestCapture) {
			switch call.operation {
			case "workstream-checkpoint":
				w.WriteHeader(http.StatusNotFound)
				if _, err := io.WriteString(w, `{"schema":"cairn.response/1","ok":false,"status":"NOT_FOUND","message":"unknown endpoint"}`); err != nil {
					t.Error(err)
				}
			case "revise":
				success(t, w, map[string]string{"record_id": recordID})
			default:
				t.Errorf("unexpected capture operation %q", call.operation)
			}
		})
		c := client(t, api, memoryclient.Options{Scope: scope, Writer: &writer})
		result, err := c.CommitCaptureSelection(context.Background(), input(t))
		if err != nil || len(result.Saved) != 2 || result.Workstream == nil {
			t.Fatalf("capture on an older server: %+v, %v", result, err)
		}
		captureOps(t, seen, "revise", "workstream-checkpoint", "revise")
		requestBody(t, seen.snapshot()[2], map[string]any{"request_id": decode(t, seen.snapshot()[1].body).(map[string]any)["request_id"],
			"record_id": "handoff", "expected_version": 3, "repo": scope.Repo, "body": "Handoff: p / T\n\ncp"})
	})
	t.Run("CheckpointRefusalIsNotRetriedAsAnOrdinaryWrite", func(t *testing.T) {
		api, seen := fixture(t, func(w http.ResponseWriter, _ *http.Request, call requestCapture) {
			if call.operation == "revise" {
				success(t, w, map[string]string{"record_id": "old"})
				return
			}
			w.WriteHeader(http.StatusNotFound)
			if _, err := io.WriteString(w, `{"schema":"cairn.response/1","ok":false,"status":"NOT_FOUND","message":"record not found"}`); err != nil {
				t.Error(err)
			}
		})
		c := client(t, api, memoryclient.Options{Scope: scope, Writer: &writer})
		result, err := c.CommitCaptureSelection(context.Background(), input(t))
		if err == nil || !reflect.DeepEqual(result.Saved, []string{"old"}) || result.Workstream != nil {
			t.Fatalf("refused checkpoint: %+v, %v", result, err)
		}
		captureOps(t, seen, "revise", "workstream-checkpoint")
	})
}
