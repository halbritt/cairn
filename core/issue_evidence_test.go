package core

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestIssueEvidenceLifecycle(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	op := swarmActionOperator(t)
	worker, checker := f.sender, f.receiver
	safe := func(s string) bool { return !strings.Contains(s, "private-fixture") }
	note := func(store *Store, body string) Record {
		t.Helper()
		d := projectNote(f.repo)
		d.Body = body
		d.Sensitivity = "shareable"
		r, err := store.Create(ctx, CreateRequest{uuid.NewString(), d})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	notice := func(store *Store, r Record) AgentEvent {
		t.Helper()
		return swarmActionPublish(t, store, r, f.dest, PublishEventRequest{Destination: EventDestination{"agent", op.channel.Principal}, Kind: "notice", Action: "none", Summary: "Issue observation"})
	}
	status := func(e AgentEvent) AgentDelivery {
		t.Helper()
		s, err := op.AgentEventStatus(ctx, EventStatusRequest{EventID: e.EventID}, f.dest)
		if err != nil || len(s.Deliveries) != 1 {
			t.Fatalf("delivery: %+v %v", s, err)
		}
		return s.Deliveries[0]
	}
	anchor := swarmActionPublish(t, worker, f.source, f.dest, PublishEventRequest{Destination: EventDestination{"agent", op.channel.Principal}, Kind: "request", Summary: "Choose A"})
	id := status(anchor).DeliveryID
	pre := notice(checker, note(checker, "independent observation"))
	req := BindIssueRequest{Repo: f.repo, RequestID: uuid.NewString(), DeliveryID: id, IssueScope: IssueScope{Objective: "archive", Artifact: "segment 17", ArtifactRevision: "record:" + anchor.Ref.RecordID + "@1", Operation: "hold", Condition: "checksum matches", Verifier: checker.channel.Principal}}
	if _, err := checker.BindIssue(ctx, req); err == nil {
		t.Fatal("nonoperator bound scope")
	}
	ref, err := op.BindIssue(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := op.BindIssue(ctx, req); err != nil || again != ref {
		t.Fatalf("bind retry: %+v %v", again, err)
	}
	link := func(e AgentEvent, reason string, unlink bool) {
		t.Helper()
		l := LinkIssueRequest{Repo: f.repo, RequestID: uuid.NewString(), DeliveryID: id, ExpectedRevision: ref.Revision, EventID: e.EventID, Reason: reason, Unlink: unlink}
		r, err := op.LinkIssue(ctx, l)
		if err != nil {
			t.Fatal(err)
		}
		again, err := op.LinkIssue(ctx, l)
		if err != nil || again != r {
			t.Fatalf("link retry: %+v %v", again, err)
		}
		ref = r
	}
	read := func(want string, count int) IssueEvidence {
		t.Helper()
		v, err := op.ReadIssueEvidence(ctx, f.repo, id, safe)
		if err != nil || v.State != want || len(v.Members) != count || (v.Coverage == "complete" && v.Revision != ref.Revision || v.Coverage == "partial" && v.Revision != 0) {
			t.Fatalf("read state=%s count=%d: %+v %v", want, count, v, err)
		}
		return v
	}
	link(pre, "manifest", false)
	read("open", 1)
	reply := SwarmReplyRequest{SwarmActionRequest: SwarmActionRequest{Repo: f.repo, RequestID: uuid.NewString()}, DeliveryID: id, Summary: "Hold A", Body: "Hold A.1 for the checksum.", Issue: &IssueSelection{ref.IssueID, 1}}
	if _, err = op.ReplySwarmRequest(ctx, reply); Code(err) != "VERSION_CONFLICT" {
		t.Fatalf("stale preview: %v", err)
	}
	reply.Issue.Revision = ref.Revision
	instruction, err := op.ReplySwarmRequest(ctx, reply)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := op.ReplySwarmRequest(ctx, reply); err != nil || got != instruction {
		t.Fatalf("lost response: %+v %v", got, err)
	}
	v := read("instructed", 1)
	if v.Instruction.EventID != instruction.ResponseEventID || v.Custody.State != "pending" {
		t.Fatalf("instruction: %+v", v)
	}
	delivery := nextFixture(t, worker, f.dest)
	if delivery.Event.EventID != instruction.ResponseEventID {
		t.Fatal("wrong instruction claimed")
	}
	if read("instructed", 1).Custody.State != "leased" {
		t.Fatal("leased instruction missing")
	}
	report := func(store *Store, kind, artifact, after, result string, at time.Time) AgentEvent {
		t.Helper()
		r := IssueReport{Schema: "cairn.issue-report/1", Kind: kind, Artifact: artifact, ArtifactRevision: req.ArtifactRevision, Operation: req.Operation, Condition: req.Condition, After: after, Result: result, ObservedAt: &at, Method: "manifest"}
		b, _ := json.Marshal(r)
		return notice(store, note(store, string(b)))
	}
	done := report(worker, "execution", req.Artifact, instruction.ResponseEventID, "applied", time.Now().UTC())
	link(done, "executor report", false)
	read("executed", 2)
	wrong := report(checker, "check", "B", done.EventID, "pass", time.Now().UTC())
	link(wrong, "similar object", false)
	read("executed", 3)
	biased := report(worker, "check", req.Artifact, done.EventID, "pass", time.Now().UTC())
	link(biased, "executor checked", false)
	read("executed", 4)
	early := report(checker, "check", req.Artifact, done.EventID, "pass", v.Request.RecordedAt)
	link(early, "old check", false)
	read("executed", 5)
	ok := report(checker, "check", req.Artifact, done.EventID, "pass", time.Now().UTC())
	link(ok, "verified", false)
	read("verified", 6)
	bad := report(checker, "check", req.Artifact, done.EventID, "fail", time.Now().UTC())
	link(bad, "failed", false)
	read("reopened", 7)
	if got, err := op.ReplySwarmRequest(ctx, reply); err != nil || got != instruction {
		t.Fatalf("retry after new evidence: %+v %v", got, err)
	}
	changed := reply
	changed.Body = "Changed instruction"
	if _, err := op.ReplySwarmRequest(ctx, changed); Code(err) != "IDEMPOTENCY_CONFLICT" {
		t.Fatalf("changed retry: %v", err)
	}
	hidden := notice(worker, note(worker, "private-fixture"))
	link(hidden, "private", false)
	read("unknown", 7)
	if _, err := op.IssueSource(ctx, f.repo, id, hidden.EventID, safe); Code(err) != "NOT_FOUND" {
		t.Fatalf("unsafe body: %v", err)
	}
	link(hidden, "remove mistaken association", true)
	read("reopened", 7)
	if body, err := op.IssueSource(ctx, f.repo, id, pre.EventID, safe); err != nil || body != "independent observation" {
		t.Fatalf("exact source: %s %v", body, err)
	}
	if _, err := op.IssueSource(ctx, f.repo, id, uuid.NewString(), safe); Code(err) != "NOT_FOUND" {
		t.Fatalf("foreign source: %v", err)
	}
	if _, err := worker.ReadIssueEvidence(ctx, f.repo, id, safe); err == nil {
		t.Fatal("nonoperator read issue")
	}
	lease, err := op.NextEvent(ctx, NextEventRequest{Repo: f.repo}, f.dest)
	if err != nil || lease.Delivery.DeliveryID != id {
		t.Fatalf("anchor claim: %+v %v", lease, err)
	}
	_, err = op.CompleteEvent(ctx, CompleteEventRequest{RequestID: uuid.NewString(), DeliveryID: id, LeaseID: lease.Delivery.LeaseID, Disposition: "handled"}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := op.IssueSource(ctx, f.repo, id, anchor.EventID, safe); Code(err) != "NOT_FOUND" {
		t.Fatalf("ended raw body: %v", err)
	}
	inv, err := op.IssueInventory(ctx, f.repo, safe)
	if err != nil || len(inv) != 1 || inv[0].State != "reopened" {
		t.Fatalf("post-ack inventory: %+v %v", inv, err)
	}
}

func TestIssueEvidenceCompositeCondition(t *testing.T) {
	base := time.Date(2026, time.March, 20, 1, 0, 0, 0, time.UTC)
	it := IssueEvidence{IssueScope: IssueScope{Artifact: "B", ArtifactRevision: "git:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Operation: "publish", Condition: "snapshot present", AdditionalConditions: []string{"gap disclosed"}, Verifier: "checker"}, Executor: "worker", Request: IssueMember{Current: true}, Instruction: &IssueMember{EventID: uuid.NewString(), Current: true, RecordedAt: base}}
	add := func(kind, producer, condition, result, after string, minute int) string {
		at := base.Add(time.Duration(minute) * time.Minute)
		m := IssueMember{EventID: uuid.NewString(), Current: true, Producer: producer, RecordedAt: at, SourceWrittenAt: at, IssueReport: IssueReport{Kind: kind, Result: result, After: after, Artifact: it.Artifact, ArtifactRevision: it.ArtifactRevision, Condition: condition, Operation: it.Operation, ObservedAt: &at}}
		it.Members = append(it.Members, m)
		return m.EventID
	}
	state := func(want string) {
		t.Helper()
		it.evaluate(true, false)
		if it.State != want {
			t.Fatalf("got %s want %s", it.State, want)
		}
	}
	execution := add("execution", "worker", "snapshot present", "applied", it.Instruction.EventID, 1)
	add("check", "checker", "snapshot present", "pass", execution, 2)
	state("executed")
	fail := add("check", "checker", "gap disclosed", "fail", execution, 3)
	state("reopened")
	claim := add("claim", "worker", "gap disclosed", "pass", "", 4)
	state("reopened")
	if it.Conflict == nil || it.Conflict.ClaimEvent != claim || it.Conflict.CheckEvent != fail {
		t.Fatalf("conflicting sources: %+v", it.Conflict)
	}
	add("check", "checker", "gap disclosed", "pass", execution, 5)
	state("verified")
	add("claim", "worker", "snapshot present", "pass", "", 6)
	state("executed")
	add("check", "checker", "snapshot present", "pass", execution, 7)
	state("verified")
}

func TestIssueEvidenceSupersededSourceInvalidatesInstruction(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	op := swarmActionOperator(t)
	verifier := f.register(nativeAgent{})
	request := swarmActionPublish(t, f.sender, f.source, f.dest, PublishEventRequest{Kind: "request", Destination: EventDestination{Type: "agent", Name: op.channel.Principal}})
	st, err := op.AgentEventStatus(ctx, EventStatusRequest{EventID: request.EventID}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	id := st.Deliveries[0].DeliveryID
	req := BindIssueRequest{Repo: f.repo, RequestID: uuid.NewString(), DeliveryID: id, IssueScope: IssueScope{Objective: "archive", Artifact: "candidate", ArtifactRevision: "latest", Operation: "hold", Condition: "manifest matches", Verifier: verifier.Inbox}}
	_, err = op.BindIssue(ctx, req)
	requireCode(t, err, "INVALID_REQUEST")
	req.ArtifactRevision = "record:" + f.source.RecordID + "@1"
	req.Verifier = f.sender.channel.Principal
	_, err = op.BindIssue(ctx, req)
	requireCode(t, err, "INVALID_REQUEST")
	req.Verifier = verifier.Inbox
	ref, err := op.BindIssue(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	other := testStore(t, Channel{Principal: "other-owner", Operator: true, Repo: f.repo})
	_, err = other.ReadIssueEvidence(ctx, f.repo, id, func(string) bool { return true })
	requireCode(t, err, "NOT_FOUND")
	if _, err = op.IssueAssociationRevision(ctx, f.repo, id); err != nil {
		t.Fatal(err)
	}
	draft := projectNote(f.repo)
	draft.Scope = f.source.Scope
	draft.Sensitivity = "shareable"
	draft.Body = "Updated manifest premise"
	_, err = f.sender.Edit(ctx, EditRequest{RequestID: uuid.NewString(), RecordID: f.source.RecordID, ExpectedVersion: 1, Draft: draft})
	if err != nil {
		t.Fatal(err)
	}
	_, err = op.ReplySwarmRequest(ctx, SwarmReplyRequest{SwarmActionRequest: SwarmActionRequest{Repo: f.repo, RequestID: uuid.NewString()}, DeliveryID: id, Summary: "Hold candidate", Body: "Hold original candidate", Issue: &IssueSelection{ref.IssueID, ref.Revision}})
	requireCode(t, err, "VERSION_CONFLICT")
	got, err := op.ReadIssueEvidence(ctx, f.repo, id, func(string) bool { return true })
	if err != nil || got.State != "unknown" || got.Instruction != nil || got.Request.Current || got.Request.Record.Version != 1 {
		t.Fatalf("stale premise: %+v %v", got, err)
	}
}
