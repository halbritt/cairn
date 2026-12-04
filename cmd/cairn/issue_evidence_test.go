package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
)

func TestIssueEvidenceHTTPAndProducer(t *testing.T) {
	dsn := os.Getenv("CAIRN_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("run the disposable PostgreSQL fixture")
	}
	ctx := context.Background()
	repo := uuid.NewString()
	open := func(name string, op bool) *core.Store {
		t.Helper()
		s, err := core.Open(ctx, dsn, core.Channel{Principal: name, Operator: op, Repo: repo})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(s.Close)
		return s
	}
	owner := "local-uid:" + strconv.Itoa(os.Geteuid())
	op := open(owner, true)
	if err := op.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	a, b, c := open("producer-a", false), open("producer-b", false), open("producer-c", false)
	dest := core.Destination{Name: "hosted"}
	publish := func(p *core.Store, body, kind, cause string, correlation ...string) (core.AgentEvent, core.Record) {
		t.Helper()
		r, err := p.Create(ctx, core.CreateRequest{RequestID: uuid.NewString(), Draft: core.Draft{Scope: core.Scope{Repo: repo, TaskID: "issue", RunID: "*"}, Kind: "note", ClaimType: "self", Sensitivity: "shareable", Body: body}})
		if err != nil {
			t.Fatal(err)
		}
		e := core.PublishEventRequest{RequestID: uuid.NewString(), Repo: repo, Kind: kind, Destination: core.EventDestination{Type: "agent", Name: owner}, Summary: "decision evidence", Ref: core.RecordVersionRef{RecordID: r.RecordID, Version: r.Version}, CausationID: cause}
		if len(correlation) == 1 {
			e.CorrelationID = correlation[0]
		}
		if kind == "notice" {
			e.Action = "none"
		}
		event, err := p.PublishEvent(ctx, e, dest)
		if err != nil {
			t.Fatal(err)
		}
		return event, r
	}
	anchor, _ := publish(a, "Hold the candidate?", "request", "")
	// A third station's shareable notice is eligible only through operator association.
	external, _ := publish(c, "Station comparison", "notice", "")
	publish(b, "Verifier online", "notice", "")
	id := func(e core.AgentEvent) string {
		t.Helper()
		st, err := op.AgentEventStatus(ctx, core.EventStatusRequest{EventID: e.EventID}, dest)
		if err != nil || len(st.Deliveries) != 1 {
			t.Fatalf("bad delivery: %v %+v", err, st)
		}
		return st.Deliveries[0].DeliveryID
	}
	anchorID := id(anchor)
	scope := core.IssueScope{Objective: "archive", Artifact: "archive A", ArtifactRevision: "record:" + anchor.Ref.RecordID + "@1", Operation: "hold", Condition: "segment present", Verifier: "producer-b"}
	mutation := func(name string, v any) core.IssueReference {
		t.Helper()
		body, _ := json.Marshal(v)
		got, err := dispatchStore(ctx, op, []string{"swarm", name}, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		return got.(core.IssueReference)
	}
	bound := mutation("issue-bind", core.BindIssueRequest{Repo: repo, DeliveryID: anchorID, RequestID: uuid.NewString(), IssueScope: scope})
	mutation("issue-link", core.LinkIssueRequest{Repo: repo, RequestID: uuid.NewString(), DeliveryID: anchorID, ExpectedRevision: bound.Revision, EventID: external.EventID, Reason: "same segment"})
	for i := 0; i < 22; i++ {
		writer := a
		if i%2 == 1 {
			writer = b
		}
		publish(writer, "Observation "+strconv.Itoa(i), "notice", "", bound.IssueID)
	}
	export, _ := publish(a, "Hold the candidate?", "request", "")
	scope.Artifact = "export"
	scope.ArtifactRevision = "record:" + export.Ref.RecordID + "@1"
	mutation("issue-bind", core.BindIssueRequest{Repo: repo, DeliveryID: id(export), RequestID: uuid.NewString(), IssueScope: scope})
	server := newSwarmTestServer(t, op, repo, swarmNoPanes)
	path := "/api/swarm/issue-evidence"
	detail := path + "?key=sent:" + anchorID
	if resp, _ := server.do(http.MethodGet, detail, nil, nil); resp.StatusCode != 401 {
		t.Fatalf("unsigned read: %d", resp.StatusCode)
	}
	server.login()
	read := func(path string, v any) []byte {
		t.Helper()
		resp, raw := server.do(http.MethodGet, path, nil, nil)
		if resp.StatusCode != 200 || json.Unmarshal(raw, v) != nil {
			t.Fatalf("GET %s: %d %s", path, resp.StatusCode, raw)
		}
		return raw
	}
	var issue core.IssueEvidence
	raw := read(detail, &issue)
	if len(issue.Members) != 23 || issue.State != "open" || issue.IssueID != bound.IssueID || strings.Contains(string(raw), "Station comparison") {
		t.Fatalf("issue detail: %s", raw)
	}
	var inventory struct {
		Issues []core.IssueSummary `json:"issues"`
	}
	read(path, &inventory)
	if len(inventory.Issues) != 2 {
		t.Fatalf("inventory: %+v", inventory)
	}
	var source struct {
		Body     string
		Withheld bool
	}
	read(path+"/source?key=sent:"+anchorID+"&event="+external.EventID, &source)
	if source.Body != "Station comparison" {
		t.Fatalf("exact source: %+v", source)
	}
	// Use the same masking policy for report fields, source expansion and counts.
	secret, _ := publish(a, "Fixture marker "+swarmTestToken, "notice", anchor.EventID)
	issue = core.IssueEvidence{}
	raw = read(detail, &issue)
	if len(issue.Members) != 23 || issue.Coverage != "partial" || bytes.Contains(raw, []byte(secret.EventID)) {
		t.Fatalf("withheld member: %s", raw)
	}
	source.Body = ""
	read(path+"/source?key=sent:"+anchorID+"&event="+secret.EventID, &source)
	if !source.Withheld || source.Body != "" {
		t.Fatalf("withheld source: %+v", source)
	}
}
