package memoryclient_test

import (
	"context"
	"errors"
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
	writer := core.MemoryWriter{NativeSessionID: "conversation-1", Finalization: true}
	input := func(t *testing.T) memoryclient.CaptureInput {
		in := captureUpdates(t, "old")
		in.ProjectBase = "p"
		in.Selection = captureSelection(t, "cp", "T", captureNote("old", "decision", "", "a"))
		in.Handoffs = []memoryclient.CaptureRecord{{RecordID: "handoff", Version: 3, Body: "Handoff: p / T\n\nold"}}
		return in
	}
	// declares answers the version operation as a server with or without the
	// write capabilities declaration.
	declares := func(t *testing.T, w http.ResponseWriter, served bool) {
		reply := map[string]any{"preview_capabilities": localapi.PreviewCapabilities{Schema: localapi.PreviewCapabilitiesSchema, EntitiesOmitted: true}}
		if served {
			reply["write_capabilities"] = localapi.CurrentWriteCapabilities()
		}
		success(t, w, reply)
	}
	t.Run("WriterAndCheckpointOperation", func(t *testing.T) {
		api, seen := fixture(t, func(w http.ResponseWriter, _ *http.Request, call requestCapture) {
			switch call.operation {
			case "version":
				declares(t, w, true)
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
		captureOps(t, seen, "revise", "version", "workstream-checkpoint")
		calls := seen.snapshot()
		for _, call := range calls {
			got := call.header.Values(localapi.WriterHeader)
			if call.operation == "version" {
				if len(got) != 0 {
					t.Fatalf("version carried a writer: %q", got)
				}
			} else if len(got) != 1 || got[0] != localapi.EncodeWriter(writer) {
				t.Fatalf("%s writer header %q", call.operation, got)
			}
		}
		body := decode(t, calls[2].body).(map[string]any)
		previous, _ := body["previous"].(map[string]any)
		if body["repo"] != scope.Repo || body["body"] != "Handoff: p / T\n\ncp" || body["sensitivity"] != "shareable" ||
			previous["record_id"] != "handoff" || previous["version"].(interface{ String() string }).String() != "3" {
			t.Fatalf("checkpoint request: %s", calls[2].body)
		}
		if _, err := uuid.Parse(body["request_id"].(string)); err != nil {
			t.Fatalf("checkpoint request identity: %s", calls[2].body)
		}
		// The declaration is read once per client.
		if _, err = c.CommitCaptureSelection(context.Background(), input(t)); err != nil {
			t.Fatal(err)
		}
		captureOps(t, seen, "revise", "version", "workstream-checkpoint", "revise", "workstream-checkpoint")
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
	// Only the server's own declaration selects the checkpoint operation.
	t.Run("ServerWithoutTheDeclarationKeepsTheOrdinaryWrite", func(t *testing.T) {
		api, seen := fixture(t, func(w http.ResponseWriter, _ *http.Request, call requestCapture) {
			switch call.operation {
			case "version":
				declares(t, w, false)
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
		captureOps(t, seen, "revise", "version", "revise")
		calls := seen.snapshot()
		if _, err := uuid.Parse(decode(t, calls[2].body).(map[string]any)["request_id"].(string)); err != nil {
			t.Fatal(err)
		}
		requestBody(t, calls[2], map[string]any{"request_id": decode(t, calls[2].body).(map[string]any)["request_id"],
			"record_id": "handoff", "expected_version": 3, "repo": scope.Repo, "body": "Handoff: p / T\n\ncp"})
	})
	// A refusal of the checkpoint operation is the answer. It is never read as
	// a missing feature and never retried as an ordinary write.
	t.Run("CheckpointRefusalIsFinal", func(t *testing.T) {
		for status, refusal := range map[int]string{
			http.StatusNotFound:  `{"schema":"cairn.response/1","ok":false,"status":"NOT_FOUND","message":"unknown endpoint"}`,
			http.StatusForbidden: `{"schema":"cairn.response/1","ok":false,"status":"AUTHORITY_DENIED","message":"operation is unavailable to remote machine profiles"}`,
			http.StatusConflict:  `{"schema":"cairn.response/1","ok":false,"status":"STALE_SESSION","message":"writer session was replaced"}`,
		} {
			api, seen := fixture(t, func(w http.ResponseWriter, _ *http.Request, call requestCapture) {
				switch call.operation {
				case "version":
					declares(t, w, true)
				case "revise":
					success(t, w, map[string]string{"record_id": "old"})
				default:
					w.WriteHeader(status)
					if _, err := io.WriteString(w, refusal); err != nil {
						t.Error(err)
					}
				}
			})
			c := client(t, api, memoryclient.Options{Scope: scope, Writer: &writer})
			result, err := c.CommitCaptureSelection(context.Background(), input(t))
			if err == nil || !reflect.DeepEqual(result.Saved, []string{"old"}) || result.Workstream != nil {
				t.Fatalf("refused checkpoint (%d): %+v, %v", status, result, err)
			}
			captureOps(t, seen, "revise", "version", "workstream-checkpoint")
		}
	})
	// The declaration is evidence only when it can be read and understood.
	t.Run("UnreadDeclarationSelectsNoWrite", func(t *testing.T) {
		for name, answer := range map[string]func(http.ResponseWriter){
			"unknown schema": func(w http.ResponseWriter) {
				success(t, w, map[string]any{"write_capabilities": map[string]any{"schema": "cairn.write-capabilities/9", "workstream_checkpoint": false}})
			},
			"failed read": func(w http.ResponseWriter) {
				w.WriteHeader(http.StatusServiceUnavailable)
				if _, err := io.WriteString(w, `{"schema":"cairn.response/1","ok":false,"status":"STORE_UNAVAILABLE","message":"store unavailable"}`); err != nil {
					t.Error(err)
				}
			},
		} {
			api, seen := fixture(t, func(w http.ResponseWriter, _ *http.Request, call requestCapture) {
				switch call.operation {
				case "version":
					answer(w)
				case "revise":
					success(t, w, map[string]string{"record_id": "old"})
				default:
					t.Errorf("%s: unexpected capture operation %q", name, call.operation)
				}
			})
			c := client(t, api, memoryclient.Options{Scope: scope, Writer: &writer})
			result, err := c.CommitCaptureSelection(context.Background(), input(t))
			if !errors.Is(err, memoryclient.ErrCaptureWrite) || result.Workstream != nil {
				t.Fatalf("%s: %+v, %v", name, result, err)
			}
			calls := captureOperationNames(seen.snapshot())
			if calls[len(calls)-1] != "version" {
				t.Fatalf("%s: a write followed the unread declaration: %v", name, calls)
			}
		}
	})
	// A campaign refuses a note it will not propose. The workstream that
	// follows is still saved, and the refusal is still reported.
	t.Run("RefusedNoteDoesNotCostTheCheckpoint", func(t *testing.T) {
		api, seen := fixture(t, func(w http.ResponseWriter, _ *http.Request, call requestCapture) {
			switch call.operation {
			case "version":
				declares(t, w, true)
			case "revise":
				w.WriteHeader(http.StatusUnprocessableEntity)
				if _, err := io.WriteString(w, `{"schema":"cairn.response/1","ok":false,"status":"DESTINATION_PROHIBITED","message":"this text is local"}`); err != nil {
					t.Error(err)
				}
			case "workstream-checkpoint":
				success(t, w, map[string]any{"record_id": "handoff", "version": 4})
			default:
				t.Errorf("unexpected capture operation %q", call.operation)
			}
		})
		c := client(t, api, memoryclient.Options{Scope: scope, Writer: &writer})
		result, err := c.CommitCaptureSelection(context.Background(), input(t))
		if !errors.Is(err, memoryclient.ErrCaptureWrite) || !reflect.DeepEqual(result.Saved, []string{"handoff"}) || result.Workstream == nil {
			t.Fatalf("refused note: %+v, %v", result, err)
		}
		captureOps(t, seen, "revise", "version", "workstream-checkpoint")
	})
	// A reply that says the workstream went to an editor's queue is not a save.
	t.Run("RoutedWorkstreamIsNotSaved", func(t *testing.T) {
		api, _ := fixture(t, func(w http.ResponseWriter, _ *http.Request, call requestCapture) {
			switch call.operation {
			case "version":
				declares(t, w, false)
			default:
				success(t, w, map[string]any{"record_id": "proposal", "version": 1, "documentarian": map[string]any{"campaign": "c"}})
			}
		})
		c := client(t, api, memoryclient.Options{Scope: scope, Writer: &writer})
		result, err := c.CommitCaptureSelection(context.Background(), input(t))
		if !errors.Is(err, memoryclient.ErrCaptureWrite) || result.Workstream != nil || !reflect.DeepEqual(result.Saved, []string{"proposal"}) {
			t.Fatalf("routed workstream: %+v, %v", result, err)
		}
	})
	t.Run("SessionOptionBindsSearchAndInventoryWithoutChangingWriter", func(t *testing.T) {
		api, seen := fixture(t, func(w http.ResponseWriter, _ *http.Request, call requestCapture) {
			switch call.operation {
			case "version":
				declares(t, w, false)
			case "source-list":
				success(t, w, map[string]any{"available": true, "entries": []any{}})
			case "index":
				success(t, w, map[string]any{
					"package": map[string]any{
						"receipt_id": "11111111-1111-4111-8111-111111111111",
						"seal":       "seal",
						"semantic": map[string]any{
							"schema": "cairn.semantic/19", "mode": "index", "status": "READY",
							"purpose": "context", "destination": map[string]any{"name": "hosted", "allow_local": false},
							"scope": scope, "query": "sha256:q", "available_tokens": 32000,
							"selected": []any{}, "index": []any{}, "omitted": map[string]any{},
						},
					},
					"handles": []any{},
				})
			}
		})
		session := core.MemoryWriter{NativeSessionID: "native-read-session"}
		c := client(t, api, memoryclient.Options{Scope: scope, Writer: &writer, Session: &session})
		inv, err := c.SourceInventory(context.Background(), nil)
		if err != nil || !inv.Available {
			t.Fatalf("Session-bound SourceInventory(nil): %+v %v", inv, err)
		}
		if _, err := c.Search(context.Background(), "needle", memoryclient.SearchOptions{}); err != nil {
			t.Fatalf("Session-bound Search: %v", err)
		}
		captureOps(t, seen, "source-list", "version", "index")
		for _, call := range seen.snapshot() {
			if call.operation == "source-list" || call.operation == "index" {
				if got := call.header.Get(localapi.WriterHeader); got != localapi.EncodeWriter(session) {
					t.Fatalf("operation %s got writer %q want %q", call.operation, got, localapi.EncodeWriter(session))
				}
			}
		}
	})
}
