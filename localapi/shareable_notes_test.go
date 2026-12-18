package localapi_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/localapi"
	"github.com/jackc/pgx/v5"
)

// CAIRN-1152 removes the local-only note label. These tests drive the API as
// an agent on a hosted profile and as one on a local profile.

const (
	shareableHostedToken = "synthetic-shareable-hosted-token"
	shareableLocalToken  = "synthetic-shareable-local-token"
)

type shareableAPI struct {
	t      *testing.T
	server *localapi.Server
}

func newShareableAPI(t *testing.T, ctx context.Context, dsn, repo string) shareableAPI {
	t.Helper()
	hosted, local := sha256.Sum256([]byte(shareableHostedToken)), sha256.Sum256([]byte(shareableLocalToken))
	server, err := localapi.New(ctx, dsn, []localapi.Identity{
		{TokenSHA256: hex.EncodeToString(hosted[:]), Principal: "agent:shareable-hosted", Repo: repo, Role: "agent", Destination: "hosted"},
		{TokenSHA256: hex.EncodeToString(local[:]), Principal: "agent:shareable-local", Repo: repo, Role: "agent", Destination: "local"},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Close)
	return shareableAPI{t, server}
}

// call returns the refusal code, or "" when the operation succeeded.
func (a shareableAPI) call(token, operation string, request, response any) string {
	a.t.Helper()
	encoded, err := json.Marshal(request)
	if err != nil {
		a.t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "/v1/"+operation, bytes.NewReader(encoded))
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	a.server.ServeHTTP(w, req)
	var envelope struct {
		OK     bool            `json:"ok"`
		Status string          `json:"status"`
		Data   json.RawMessage `json:"data"`
	}
	if err = json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
		a.t.Fatalf("%s: %v: %s", operation, err, w.Body.Bytes())
	}
	if !envelope.OK {
		return envelope.Status
	}
	if response != nil {
		if err = json.Unmarshal(envelope.Data, response); err != nil {
			a.t.Fatalf("%s: %v", operation, err)
		}
	}
	return ""
}

func (a shareableAPI) mustCall(token, operation string, request, response any) {
	a.t.Helper()
	if code := a.call(token, operation, request, response); code != "" {
		a.t.Fatalf("%s: %s", operation, code)
	}
}

func shareableNote(repo, body, sensitivity string) core.Draft {
	return core.Draft{Kind: "note", Body: body, ClaimType: "self", Sensitivity: sensitivity, Scope: core.Scope{Repo: repo, TaskID: "*", RunID: "*"}}
}

func shareableSearch(repo, query string) core.CompileRequest {
	return core.CompileRequest{RequestID: uuid.NewString(), Scope: core.Scope{Repo: repo, TaskID: "task", RunID: "run"}, Query: query, Purpose: "context", AvailableTokens: 32000}
}

// hostedSearch reports the handle a hosted search gives the record, or "".
func (a shareableAPI) hostedSearch(repo, query, recordID string) (core.IndexResult, string) {
	a.t.Helper()
	var index core.IndexResult
	a.mustCall(shareableHostedToken, "index", shareableSearch(repo, query), &index)
	for _, handle := range index.Handles {
		if handle.RecordID == recordID {
			return index, handle.Handle
		}
	}
	return index, ""
}

// requireHostedFinds checks that a hosted agent finds the note by search,
// reads it by pull and reads it by get.
func (a shareableAPI) requireHostedFinds(repo, query string, note core.Record) {
	a.t.Helper()
	index, handle := a.hostedSearch(repo, query, note.RecordID)
	if handle == "" {
		a.t.Fatalf("hosted search did not find note %s: %+v", note.RecordID, index.Handles)
	}
	var pulled core.Expansion
	a.mustCall(shareableHostedToken, "expand", core.ExpandRequest{RequestID: uuid.NewString(), ReceiptID: index.Package.ReceiptID, Handle: handle}, &pulled)
	if pulled.Selection.Record.RecordID != note.RecordID || pulled.Selection.Record.Body != note.Body {
		a.t.Fatalf("hosted pull returned %+v", pulled.Selection.Record)
	}
	var got core.Record
	a.mustCall(shareableHostedToken, "get", map[string]string{"record_id": note.RecordID}, &got)
	if got.Body != note.Body || got.Sensitivity != "shareable" {
		a.t.Fatalf("hosted get returned %+v", got)
	}
}

// olderSchema is the newest migration of the binaries that kept the label.
const olderSchema = 119

// olderDatabase builds a new database with every migration up to last, as an
// older binary left it, and returns its DSN. The database is dropped after the test.
func olderDatabase(t *testing.T, ctx context.Context, dsn string, last int) string {
	t.Helper()
	host, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { host.Close(context.Background()) })
	database := "cairn_shareable_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err = host.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{database}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := host.Exec(context.Background(), "DROP DATABASE "+pgx.Identifier{database}.Sanitize()+" WITH (FORCE)"); err != nil {
			t.Error(err)
		}
	})
	older := dsn + " dbname=" + database
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatal(err)
		}
		u.Path, u.RawPath = "/"+database, ""
		q := u.Query()
		q.Del("dbname")
		u.RawQuery = q.Encode()
		older = u.String()
	}
	conn, err := pgx.Connect(ctx, older)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err = conn.Exec(ctx, `CREATE TABLE public.cairn_migration(version integer PRIMARY KEY,digest bytea NOT NULL,applied_at timestamptz NOT NULL DEFAULT now())`); err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob("../core/schema/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	applied := 0
	for _, file := range files {
		version, err := strconv.Atoi(strings.SplitN(filepath.Base(file), "_", 2)[0])
		if err != nil {
			t.Fatal(err)
		}
		if version > last {
			continue
		}
		body, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = conn.Exec(ctx, string(body)); err != nil {
			t.Fatalf("apply %s: %v", file, err)
		}
		digest := sha256.Sum256(body)
		if _, err = conn.Exec(ctx, `INSERT INTO public.cairn_migration(version,digest) VALUES($1,$2)`, version, digest[:]); err != nil {
			t.Fatal(err)
		}
		applied++
	}
	if applied != last {
		t.Fatalf("applied %d migrations, want %d", applied, last)
	}
	return older
}

func TestFormerLocalNotesReachHostedAgentsAfterUpgrade(t *testing.T) {
	dsn := os.Getenv("CAIRN_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("run make test-integration")
	}
	ctx := context.Background()
	upgrade := olderDatabase(t, ctx, dsn, olderSchema)
	olderPolicy := core.CompatibilityPolicy{MaxMigrationVersion: olderSchema, SupportedWorkFeatures: core.DefaultCompatibilityPolicy().SupportedWorkFeatures}
	olderBinary, err := core.OpenWithCompatibility(ctx, upgrade, core.Channel{Principal: "older:binary"}, olderPolicy)
	if err != nil {
		t.Fatalf("an older binary refused its own schema: %v", err)
	}
	olderBinary.Close()

	repo := uuid.NewString()
	api := newShareableAPI(t, ctx, upgrade, repo)
	direct, err := pgx.Connect(ctx, upgrade)
	if err != nil {
		t.Fatal(err)
	}
	defer direct.Close(ctx)

	// Before the upgrade a local agent saved a local note and local evidence.
	// This binary stores them shareable; the older binary's label is set here.
	var note core.Record
	saveNote := core.CreateRequest{RequestID: uuid.NewString(), Draft: shareableNote(repo, "Formerly local guidance about the quartz gauge.", "local")}
	api.mustCall(shareableLocalToken, "create", saveNote, &note)
	var evidence core.Evidence
	saveEvidence := core.EvidenceRequest{RequestID: uuid.NewString(), Repo: repo, Body: "formerly local source", Source: "fixture", Sensitivity: "local"}
	api.mustCall(shareableLocalToken, "evidence", saveEvidence, &evidence)
	if _, err = direct.Exec(ctx, `UPDATE cairn.memory_record SET sensitivity='local' WHERE record_id=$1`, note.RecordID); err != nil {
		t.Fatal(err)
	}
	if _, err = direct.Exec(ctx, `UPDATE cairn.evidence SET sensitivity='local' WHERE evidence_id=$1`, evidence.ID); err != nil {
		t.Fatal(err)
	}
	// The local agent's receipt seals the local note.
	var receipt core.Package
	api.mustCall(shareableLocalToken, "compile", shareableSearch(repo, "quartz"), &receipt)
	if len(receipt.Semantic.Selected) != 1 || receipt.Semantic.Selected[0].Record.RecordID != note.RecordID || receipt.Semantic.Selected[0].Record.Sensitivity != "local" {
		t.Fatalf("local receipt did not seal the local note: %+v", receipt.Semantic.Selected)
	}
	// A hosted agent cannot see it yet.
	if _, handle := api.hostedSearch(repo, "quartz", note.RecordID); handle != "" {
		t.Fatal("hosted search found a local note before the upgrade")
	}
	if code := api.call(shareableHostedToken, "get", map[string]string{"record_id": note.RecordID}, nil); code != "NOT_FOUND" {
		t.Fatalf("hosted get before the upgrade: %q", code)
	}

	installer, err := core.Open(ctx, upgrade, core.Channel{Principal: "installer:shareable", Operator: true})
	if err != nil {
		t.Fatal(err)
	}
	defer installer.Close()
	// Never wake an old pending delivery as a side effect of relabelling.
	eventID := uuid.NewString()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := direct.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO cairn.agent_event(event_id,repo,publisher,kind,record_id,version,sensitivity,destination_type,destination_name)
      VALUES($1,$2,'fixture','notice',$3,1,'local','agent','fixture')`, eventID, repo, note.RecordID)
	exec(`INSERT INTO cairn.agent_delivery(delivery_id,event_id,consumer) VALUES($1,$2,'fixture')`, uuid.NewString(), eventID)
	refuse := func(why string) {
		t.Helper()
		if err := installer.Migrate(ctx); err == nil || !strings.Contains(err.Error(), why) {
			t.Fatalf("want %q, got %v", why, err)
		}
		var unchanged bool
		if err := direct.QueryRow(ctx, `SELECT sensitivity='local' AND NOT EXISTS (SELECT FROM public.cairn_migration WHERE version=120) FROM cairn.memory_record WHERE record_id=$1`, note.RecordID).Scan(&unchanged); err != nil || !unchanged {
			t.Fatalf("partial migration: %v", err)
		}
	}
	refuse("pending or leased")
	exec(`UPDATE cairn.agent_delivery SET state='leased',lease_id=$2,lease_until=now()+interval '1 minute' WHERE event_id=$1`, eventID, uuid.NewString())
	refuse("pending or leased")
	exec(`UPDATE cairn.agent_delivery SET state='handled',lease_id=NULL,lease_until=NULL,completed_at=now() WHERE event_id=$1`, eventID)
	agentID := uuid.NewString()
	exec(`INSERT INTO cairn.agent_session(agent_id,repo,owner,binding,native_session_id,visibility,execution_id,database_generation,metadata)
    VALUES ($1,$2,'fixture','fixture','fixture','local',$3,1,'{}')`, agentID, repo, uuid.NewString())
	exec(`INSERT INTO cairn.agent_organic_notice(repo,event_id,recipient_agent_id,recipient_inbox,publisher_principal,reserved_delivery_id,restore_generation,expires_at)
    VALUES($1,$2,$3,'fixture','fixture',$4,1,now()+interval '1 minute')`, repo, eventID, agentID, uuid.NewString())
	refuse("queued notices")
	exec(`UPDATE cairn.agent_organic_notice SET state='expired' WHERE event_id=$1`, eventID)
	exec(`INSERT INTO cairn.agent_team_campaign(repo,campaign,root_agent,sensitivity)
        VALUES ($1,'fixture','fixture','local')`, repo)
	exec(`INSERT INTO cairn.documentarian_provider_failure(repo,campaign,sensitivity,binding_revision,execution_id,kind,observed_at)
        VALUES ($1,'fixture','local',1,$2,'quota',now()),($1,'fixture','shareable',1,$2,'billing',now()-interval '1 minute')`, repo, uuid.NewString())
	var other core.Record
	api.mustCall(shareableLocalToken, "create", core.CreateRequest{RequestID: uuid.NewString(), Draft: shareableNote(repo, "Other document.", "shareable")}, &other)
	exec(`INSERT INTO cairn.documentarian_document(repo,sensitivity,doc_key,record_id) VALUES ($1,'local','key',$2),($1,'shareable','key',$3)`, repo, note.RecordID, other.RecordID)
	refuse("conflicting local")
	exec(`UPDATE cairn.documentarian_document SET doc_key='other' WHERE record_id=$1`, other.RecordID)
	if err = installer.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	var latest bool
	if err := direct.QueryRow(ctx, `SELECT count(*)=1 AND bool_and(kind='quota' AND sensitivity='shareable') FROM cairn.documentarian_provider_failure WHERE repo=$1`, repo).Scan(&latest); err != nil || !latest {
		t.Fatalf("lost latest provider failure: %v", err)
	}
	var intact bool
	if err := direct.QueryRow(ctx, `SELECT e.sensitivity='shareable' AND d.state='handled' AND doc.sensitivity='shareable'
        FROM cairn.agent_event e JOIN cairn.agent_delivery d USING(event_id)
        JOIN cairn.documentarian_document doc ON doc.record_id=e.record_id WHERE e.event_id=$1`, eventID).Scan(&intact); err != nil || !intact {
		t.Fatalf("lost document or changed delivery: %v", err)
	}
	api.requireHostedFinds(repo, "quartz", note)
	var sensitivity string
	var audited bool
	if err = direct.QueryRow(ctx, `SELECT sensitivity,EXISTS(SELECT FROM cairn.former_local_evidence WHERE evidence_id=$1) FROM cairn.evidence WHERE evidence_id=$1`, evidence.ID).Scan(&sensitivity, &audited); err != nil || sensitivity != "shareable" || !audited {
		t.Fatalf("evidence after upgrade: %q audited=%t %v", sensitivity, audited, err)
	}
	if err = direct.QueryRow(ctx, `SELECT EXISTS(SELECT FROM cairn.former_local_note WHERE record_id=$1)`, note.RecordID).Scan(&audited); err != nil || !audited {
		t.Fatalf("former local note id was not kept: %v", err)
	}

	// A retry of a request made before the upgrade, with its old arguments,
	// returns the original result rather than an idempotency conflict.
	var retried core.Record
	api.mustCall(shareableLocalToken, "create", saveNote, &retried)
	if retried.RecordID != note.RecordID || retried.Version != note.Version || retried.Sensitivity != "local" {
		t.Fatalf("create retry after the upgrade: %+v, want %+v", retried, note)
	}
	var retriedEvidence core.Evidence
	api.mustCall(shareableLocalToken, "evidence", saveEvidence, &retriedEvidence)
	if retriedEvidence.ID != evidence.ID || retriedEvidence.Digest != evidence.Digest {
		t.Fatalf("evidence retry after the upgrade: %+v, want %+v", retriedEvidence, evidence)
	}

	// The old receipt replays to its seal: the sealed record stays local.
	var replay struct {
		Historical bool         `json:"historical"`
		Package    core.Package `json:"package"`
	}
	api.mustCall(shareableLocalToken, "recompile", core.RecompileRequest{ReceiptID: receipt.ReceiptID, Query: "quartz"}, &replay)
	if !replay.Historical || replay.Package.Seal != receipt.Seal || !reflect.DeepEqual(replay.Package, receipt) {
		t.Fatalf("old receipt changed on replay:\n got %+v\nwant %+v", replay.Package, receipt)
	}

	// The older binary now refuses the database, as for every migration.
	if _, err = core.OpenWithCompatibility(ctx, upgrade, core.Channel{Principal: "older:binary"}, olderPolicy); core.Code(err) != "SCHEMA_MISMATCH" {
		t.Fatalf("older binary accepted the upgraded database: %v", err)
	}
}

func TestNotesSavedWithoutShareableReachHostedAgents(t *testing.T) {
	dsn := os.Getenv("CAIRN_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("run make test-integration")
	}
	ctx := context.Background()
	installer, err := core.Open(ctx, dsn, core.Channel{Principal: "installer:shareable", Operator: true})
	if err != nil {
		t.Fatal(err)
	}
	defer installer.Close()
	if err = installer.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	repo := uuid.NewString()
	api := newShareableAPI(t, ctx, dsn, repo)
	for _, save := range []struct {
		name, token, sensitivity, word string
	}{
		{"local profile, local", shareableLocalToken, "local", "amber"},
		{"local profile, unmarked", shareableLocalToken, "", "basalt"},
		{"hosted profile, local", shareableHostedToken, "local", "cobalt"},
		{"hosted profile, unmarked", shareableHostedToken, "", "dolomite"},
	} {
		t.Run(save.name, func(t *testing.T) {
			var note core.Record
			api.mustCall(save.token, "create", core.CreateRequest{RequestID: uuid.NewString(), Draft: shareableNote(repo, "Unmarked guidance about "+save.word+".", save.sensitivity)}, &note)
			// An older client compares the returned sensitivity with the one it sent.
			echoed := save.sensitivity
			if echoed == "" {
				echoed = "shareable"
			}
			if note.Sensitivity != echoed {
				t.Fatalf("create returned sensitivity %q, sent %q", note.Sensitivity, save.sensitivity)
			}
			api.requireHostedFinds(repo, save.word, note)
		})
	}
	// An edit that names the old label is accepted and changes nothing else.
	var note core.Record
	api.mustCall(shareableLocalToken, "create", core.CreateRequest{RequestID: uuid.NewString(), Draft: shareableNote(repo, "Edited guidance about epidote.", "local")}, &note)
	draft := note.Draft
	draft.Sensitivity, draft.Body = "local", "Edited guidance about epidote, revised."
	var edited core.Record
	api.mustCall(shareableLocalToken, "edit", core.EditRequest{RequestID: uuid.NewString(), RecordID: note.RecordID, ExpectedVersion: note.Version, Draft: draft}, &edited)
	if edited.Version != note.Version+1 || edited.Sensitivity != "shareable" {
		t.Fatalf("edit with the old label: %+v", edited)
	}
	api.requireHostedFinds(repo, "epidote", edited)
}
