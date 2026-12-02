package localapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
	"net/http/httptest"
	"os"
	"testing"
)

func TestAuthenticatedChannelOwnsIdentityAndScope(t *testing.T) {
	dsn := os.Getenv("CAIRN_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("run make test-integration")
	}
	ctx := context.Background()
	admin, err := core.Open(ctx, dsn, core.Channel{Principal: "local-api-test", Operator: true})
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	if err = admin.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	token := "synthetic-agent-token"
	digest := sha256.Sum256([]byte(token))
	localToken := "synthetic-local-agent-token"
	localDigest := sha256.Sum256([]byte(localToken))
	repo := uuid.NewString()
	server, err := New(ctx, dsn, []Identity{{TokenSHA256: hex.EncodeToString(digest[:]), Principal: "agent:api", Repo: repo, Role: "agent", Destination: "hosted"}, {TokenSHA256: hex.EncodeToString(localDigest[:]), Principal: "agent:api-local", Repo: repo, Role: "agent", Destination: "local"}})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	call := func(path, auth string, body any) (int, map[string]any) {
		t.Helper()
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest("POST", path, bytes.NewReader(encoded))
		req.Header.Set("Authorization", "Bearer "+auth)
		w := httptest.NewRecorder()
		server.ServeHTTP(w, req)
		var result map[string]any
		if err = json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return w.Code, result
	}
	draft := core.Draft{Kind: "note", Body: "API lesson", Scope: core.Scope{Repo: repo, TaskID: "*", RunID: "*"}, ClaimType: "self"}
	status, _ := call("/v1/create", "wrong", core.CreateRequest{RequestID: uuid.NewString(), Draft: draft})
	if status != 401 {
		t.Fatal("unauthenticated write")
	}
	status, result := call("/v1/create", token, core.CreateRequest{RequestID: uuid.NewString(), Draft: draft})
	if status != 200 {
		t.Fatalf("create: %v", result)
	}
	record := result["data"].(map[string]any)
	if record["observed_writer"] != "agent:api" || record["witness"] != "testimony" {
		t.Fatal("payload selected identity")
	}
	status, _ = call("/v1/get", token, map[string]any{"record_id": record["record_id"]})
	if status != 404 {
		t.Fatal("hosted profile read local content outside compiler")
	}
	status, _ = call("/v1/use-report", token, core.UseReportRequest{Repo: repo, Limit: 100})
	if status != 403 {
		t.Fatal("hosted profile read protected usage details")
	}
	draft.Scope.Repo = "outside"
	status, _ = call("/v1/create", token, core.CreateRequest{RequestID: uuid.NewString(), Draft: draft})
	if status != 403 {
		t.Fatal("cross-repo create")
	}
	status, _ = call("/v1/spawn", token, core.SpawnRequest{RequestID: uuid.NewString(), AttemptID: uuid.NewString(), Dispatcher: "spoof", Delegate: "spoof", Scope: core.Scope{Repo: repo, TaskID: "t", RunID: "r"}})
	if status != 403 {
		t.Fatal("agent asserted service observation")
	}
	status, _ = call("/v1/claim-run", token, map[string]any{"receipt_id": uuid.NewString()})
	if status != 403 {
		t.Fatal("agent claimed host launch authority")
	}
	status, _ = call("/v1/link-run-retrieval", token, core.RunRetrievalRequest{RequestID: uuid.NewString(),
		RunReceiptID: uuid.NewString(), RetrievalReceiptID: uuid.NewString(), ExpectedReader: "agent:api", Method: "spoof"})
	if status != 403 {
		t.Fatal("agent asserted a host retrieval association")
	}
	status, _ = call("/v1/run-report", token, core.RunReportRequest{Repo: repo, Limit: 100})
	if status != 403 {
		t.Fatal("hosted profile received protected run report")
	}
	for _, path := range []string{"/v1/conflict", "/v1/conflicts"} {
		status, _ = call(path, token, map[string]any{})
		if status != 403 {
			t.Fatalf("hosted profile accessed %s", path)
		}
	}
	status, _ = call("/v1/bootstrap", token, map[string]any{})
	if status != 404 {
		t.Fatal("operator path exposed")
	}
	status, _ = call("/v1/authorize-scope", localToken, map[string]any{})
	if status != 404 {
		t.Fatal("scope authority path exposed through agent API")
	}
	status, _ = call("/v1/policy-revise", localToken, map[string]any{})
	if status != 404 {
		t.Fatal("policy authority path exposed through agent API")
	}
	status, _ = call("/v1/compile", token, map[string]any{"principal": "operator", "request_id": uuid.NewString()})
	if status != 400 {
		t.Fatal("unknown caller field accepted")
	}
	status, result = call("/v1/compile", token, core.CompileRequest{RequestID: uuid.NewString(), Scope: core.Scope{Repo: repo, TaskID: "t", RunID: "r"}, Purpose: "context", AvailableTokens: 32000})
	if status != 200 {
		t.Fatal(result)
	}
	status, indexed := call("/v1/index", token, core.CompileRequest{RequestID: uuid.NewString(), Scope: core.Scope{Repo: repo, TaskID: "t", RunID: "r"}, Purpose: "context", AvailableTokens: 32000})
	if status != 200 {
		t.Fatal(indexed)
	}
	safeIndex, err := json.Marshal(indexed)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(safeIndex, []byte("API lesson")) || bytes.Contains(safeIndex, []byte(record["record_id"].(string))) {
		t.Fatal("hosted index disclosed local record")
	}
	encoded, _ := json.Marshal(result)
	if bytes.Contains(encoded, []byte("API lesson")) {
		t.Fatal("hosted profile leaked local content")
	}
	// Ordinary deletion uses the authenticated profile and returns metadata only.
	draft.Scope.Repo = repo
	draft.Scope.TaskID = "isolated-delete"
	status, fresh := call("/v1/create", token, core.CreateRequest{RequestID: uuid.NewString(), Draft: draft})
	if status != 200 {
		t.Fatal(fresh)
	}
	id := fresh["data"].(map[string]any)["record_id"].(string)
	deletion := core.DeleteRequest{RequestID: uuid.NewString(), RecordID: id, ExpectedVersion: 1}
	status, _ = call("/v1/delete", "wrong", deletion)
	if status != 401 {
		t.Fatal("unauthenticated deletion")
	}
	status, result = call("/v1/delete", token, deletion)
	if status != 200 {
		t.Fatal(result)
	}
	if _, err = admin.Get(ctx, id); core.Code(err) != "NOT_FOUND" {
		t.Fatalf("API deletion not applied: %v", err)
	}
	status, result = call("/v1/delete", token, deletion)
	if status != 200 {
		t.Fatalf("API deletion retry: %v", result)
	}
	other, err := admin.Create(ctx, core.CreateRequest{RequestID: uuid.NewString(), Draft: draft})
	if err != nil {
		t.Fatal(err)
	}
	dispute, err := admin.Dispute(ctx, core.DisputeRequest{RequestID: uuid.NewString(), RecordIDs: []string{record["record_id"].(string), other.RecordID}, Reason: "Inspect conflicting fixture positions through local API"})
	if err != nil {
		t.Fatal(err)
	}
	status, result = call("/v1/conflict", localToken, map[string]any{"conflict_id": dispute.ID})
	if status != 200 {
		t.Fatal(result)
	}
	detail := result["data"].(map[string]any)
	if detail["conflict_id"] != dispute.ID || len(detail["members"].([]any)) != 2 {
		t.Fatalf("local conflict detail: %+v", detail)
	}
	status, result = call("/v1/conflicts", localToken, core.ConflictsRequest{Repo: repo, RecordID: other.RecordID, Limit: 100})
	if status != 200 || len(result["data"].(map[string]any)["conflicts"].([]any)) != 1 {
		t.Fatalf("local conflict list: %+v", result)
	}
	// Local agents can retire ordinary notes, but cannot submit a grant to
	// expose privileged supersession through the ordinary endpoint.
	draft.Scope.TaskID = "supersession-api"
	old, err := admin.Create(ctx, core.CreateRequest{RequestID: uuid.NewString(), Draft: draft})
	if err != nil {
		t.Fatal(err)
	}
	draft.Body = "A replacement API note."
	replacement, err := admin.Create(ctx, core.CreateRequest{RequestID: uuid.NewString(), Draft: draft})
	if err != nil {
		t.Fatal(err)
	}
	status, result = call("/v1/preview-retract", localToken, map[string]any{"record_id": old.RecordID})
	if status != 200 {
		t.Fatal(result)
	}
	previewID := result["data"].(map[string]any)["preview_id"].(string)
	req := core.SupersedeRequest{RequestID: uuid.NewString(), RecordID: old.RecordID, ExpectedVersion: old.Version, Replacement: core.RecordVersionRef{RecordID: replacement.RecordID, Version: replacement.Version}, PreviewID: previewID, Reason: "Replace an ordinary API note after inspecting its impact"}
	req.GrantID = uuid.NewString()
	status, result = call("/v1/supersede", localToken, req)
	if status != 403 {
		t.Fatalf("API accepted grant-bearing supersession: %+v", result)
	}
	req.GrantID = ""
	status, result = call("/v1/supersede", localToken, req)
	if status != 200 {
		t.Fatal(result)
	}
	status, result = call("/v1/supersession", localToken, map[string]any{"record_id": old.RecordID})
	if status != 200 {
		t.Fatal(result)
	}
	transition := result["data"].(map[string]any)
	if transition["actor"] != "agent:api-local" || transition["replacement"].(map[string]any)["record_id"] != replacement.RecordID {
		t.Fatalf("bad replacement metadata: %+v", transition)
	}
	for _, path := range []string{"/v1/supersession", "/v1/preview-retract"} {
		status, _ = call(path, token, map[string]any{"record_id": old.RecordID})
		if status != 403 {
			t.Fatalf("hosted profile accessed %s", path)
		}
	}
}

func TestLocalAPIIndexOpenConflictFailsClosed(t *testing.T) {
	dsn := os.Getenv("CAIRN_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("run make test-integration")
	}
	ctx := context.Background()
	admin, err := core.Open(ctx, dsn, core.Channel{Principal: "operator:tests", Operator: true})
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	if err = admin.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	grant, err := admin.Bootstrap(ctx, core.BootstrapRequest{RequestID: "82bf5bce-dc6c-4d03-a49f-1677bdcc9a32", Reason: "Install synthetic test operator root"})
	if err != nil {
		t.Fatal(err)
	}
	repo := uuid.NewString()
	bodies := []string{"Conflicting mandatory threshold 24h.", "Conflicting mandatory threshold 48h."}
	for _, body := range bodies {
		if _, err = admin.Issue(ctx, core.IssueRequest{
			RequestID: uuid.NewString(),
			Draft: core.Draft{
				Kind: "instruction", Body: body, Sensitivity: "shareable", ClaimType: "self",
				Scope: core.Scope{Repo: repo, TaskID: "*", RunID: "*"},
			},
			GrantID: grant.ID, Mandatory: true, Category: "workflow",
			PolicyKey: "test-evacuation-threshold", Reason: "Issue mandatory conflict pair",
		}); err != nil {
			t.Fatal(err)
		}
	}
	token := "synthetic-conflict-agent-token"
	digest := sha256.Sum256([]byte(token))
	server, err := New(ctx, dsn, []Identity{{
		TokenSHA256: hex.EncodeToString(digest[:]), Principal: "agent:conflict-reader",
		Repo: repo, Role: "agent", Destination: "hosted",
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	payload, err := json.Marshal(core.CompileRequest{
		RequestID: uuid.NewString(), Scope: core.Scope{Repo: repo, TaskID: "t", RunID: "r"},
		Query: "evacuation threshold", Purpose: "context", AvailableTokens: 32000,
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "/v1/index", bytes.NewReader(payload))
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	server.ServeHTTP(w, req)
	var envelope struct {
		OK     bool            `json:"ok"`
		Status string          `json:"status"`
		Data   json.RawMessage `json:"data"`
	}
	if err = json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	if w.Code != 422 || envelope.OK || envelope.Status != "OPEN_CONFLICT" || (len(envelope.Data) > 0 && string(envelope.Data) != "null") {
		t.Fatalf("expected fail-closed OPEN_CONFLICT without data: code=%d body=%s", w.Code, w.Body.String())
	}
	for _, body := range bodies {
		if bytes.Contains(w.Body.Bytes(), []byte(body)) {
			t.Fatalf("OPEN_CONFLICT response leaked conflicting instruction body: %s", w.Body.String())
		}
	}
}
