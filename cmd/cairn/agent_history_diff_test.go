package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/localapi"
	"github.com/jackc/pgx/v5"
	"golang.org/x/sys/unix"
)

func testHistoryVersionPayload(version int, repo, taskID, writer, body string, withBody bool) core.HistoricalVersion {
	var bodyPtr *string
	if withBody {
		b := body
		bodyPtr = &b
	}
	return core.HistoricalVersion{
		Version:          version,
		Class:            "A",
		Kind:             "decision",
		Scope:            core.Scope{Repo: repo, TaskID: taskID, RunID: "*"},
		ObservedWriter:   writer,
		Witness:          "testimony",
		WrittenAt:        time.Date(2026, 12, 13, 12, version, 0, 0, time.UTC),
		PayloadAvailable: true,
		BodySHA256:       bodySHA256Hex(body),
		BodyBytes:        len(body),
		Body:             bodyPtr,
	}
}

func assertUniformDiffRefusal(t *testing.T, res any, err error) {
	t.Helper()
	if res != nil {
		t.Fatalf("refused call returned non-nil result: %#v", res)
	}
	if core.Code(err) != "NOT_FOUND" || err == nil || err.Error() != "NOT_FOUND: version pair unavailable" {
		t.Fatalf("unexpected refusal: %v (code=%s)", err, core.Code(err))
	}
}

func TestHistoryDiffHelpAndInputValidation(t *testing.T) {
	t.Setenv("HOME", "")
	t.Setenv("CAIRN_HOME", "")
	out, err := run(context.Background(), []string{"agent", "--socket", "/absent/s", "--token-file", "/absent/t", "history-diff", "--help"}, strings.NewReader(""))
	if err != nil || !strings.Contains(fmt.Sprint(out), "cairn agent history-diff") {
		t.Fatalf("offline help: %v %v", out, err)
	}
	var calls atomic.Int32
	args := agentCaptureAPI(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	})
	id := uuid.NewString()
	badArgs := [][]string{
		{"history-diff"},
		{"history-diff", "--record", "not-a-uuid", "--from", "1", "--to", "2"},
		{"history-diff", "--record", strings.ToUpper(id) + " ", "--from", "1", "--to", "2"},
		{"history-diff", "--record", id, "--from", "0", "--to", "2"},
		{"history-diff", "--record", id, "--from", "-1", "--to", "2"},
		{"history-diff", "--record", id, "--from", "1", "--to", "2147483647"},
		{"history-diff", "--record", id, "--from", "2", "--to", "2"},
		{"history-diff", "--record", id, "--from", "1", "--to", "2", "--max-bytes", "100"},
		{"history-diff", "--record", id, "--from", "1", "--to", "2", "--max-bytes", "300000"},
		{"history-diff", id, "1"},
		{"history-diff", "--record", id, "--from", "1", "--to", "2", id, "1", "2"},
	}
	for _, argv := range badArgs {
		res, err := run(context.Background(), append(append([]string{}, args...), argv...), strings.NewReader(""))
		if res != nil || core.Code(err) != "INVALID_REQUEST" {
			t.Fatalf("%v: res=%v err=%v", argv, res, err)
		}
	}
	badJSON := []string{"", "{", `{"record_id":"` + id + `","from_version":1,"to_version":2,"extra":1}`, `{"record_id":"` + id + `","from_version":1,"to_version":2}{}`, `{"record_id":"bad","from_version":1,"to_version":2}`}
	for _, body := range badJSON {
		res, err := run(context.Background(), append(append([]string{}, args...), "history-diff"), strings.NewReader(body))
		if res != nil || core.Code(err) != "INVALID_REQUEST" {
			t.Fatalf("stdin %q: res=%v err=%v", body, res, err)
		}
	}
	res, err := run(context.Background(), append(append([]string{}, args...), "history-diff", "--record", id, "--from", "1", "--to", "2"), strings.NewReader(`{"record_id":"`+id+`","from_version":1,"to_version":2}`))
	if res != nil || core.Code(err) != "INVALID_REQUEST" {
		t.Fatalf("mixed args+stdin: res=%v err=%v", res, err)
	}
	if calls.Load() != 0 {
		t.Fatalf("invalid inputs made %d API calls", calls.Load())
	}
}

func TestHistoryDiffTerminalAndRedirectedInput(t *testing.T) {
	args := []string{"--record", uuid.NewString(), "--from", "1", "--to", "2"}
	for _, input := range []string{strings.Repeat(" ", 64) + "{}", strings.Repeat(" ", int(localapi.RequestBodyLimit("history"))+1)} {
		if _, err := parseHistoryDiffRequest(args, strings.NewReader(input)); core.Code(err) != "INVALID_REQUEST" {
			t.Errorf("accepted mixed or oversized input of %d bytes: %v", len(input), err)
		}
	}
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	fd := int(master.Fd())
	if err := unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	n, err := unix.IoctlGetInt(fd, unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	tty, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDONLY|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer tty.Close()
	done := make(chan error, 1)
	go func() { _, err := parseHistoryDiffRequest(args, tty); done <- err }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		master.Close()
		t.Fatal("history-diff waited for terminal input with complete flags")
	}
}

func TestHistoryDiffDoubleSequenceMidReadWithdrawalAndBounds(t *testing.T) {
	id := uuid.NewString()
	repo := "/repo/a"
	v1Body := "line1\nold\nline3\n"
	v2Body := "line1\nnew\nline3\n"
	v1Full := testHistoryVersionPayload(1, repo, "task-a", "writer-a", v1Body, true)
	v2Full := testHistoryVersionPayload(2, repo, "task-a", "writer-b", v2Body, true)
	v1Meta := testHistoryVersionPayload(1, repo, "task-a", "writer-a", v1Body, false)
	v2Meta := testHistoryVersionPayload(2, repo, "task-a", "writer-b", v2Body, false)

	mode := "good"
	var callNum int
	args := agentCaptureAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/history" {
			t.Fatalf("unexpected endpoint %s; only /v1/history permitted", r.URL.Path)
		}
		var req core.RecordHistoryRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatal(err)
		}
		callNum++
		reply := core.RecordHistory{
			Historical:       true,
			RecordID:         id,
			CurrentVersion:   2,
			CurrentClass:     "A",
			CurrentLifecycle: "active",
		}
		switch {
		case req.Version == 1:
			reply.Versions = []core.HistoricalVersion{v1Full}
		case req.Version == 2:
			v := v2Full
			if mode == "unchanged" {
				v = testHistoryVersionPayload(2, repo, "task-a", "writer-b", v1Body, true)
				reply.CurrentLifecycle = "superseded"
			} else if mode == "envelope" {
				v.Scope.TaskID = "coordination-result/" + uuid.NewString()
			} else if mode == "cross-repo" {
				v.Scope.Repo = "/repo/other"
			} else if mode == "corrupt-sha" {
				v.BodySHA256 = strings.Repeat("0", 64)
			}
			reply.Versions = []core.HistoricalVersion{v}
		case req.BeforeVersion == 2 && req.Limit == 1:
			m := v1Meta
			if mode == "withdraw-recheck-a" {
				m.PayloadAvailable = false
			} else if mode == "witness-changed" {
				m.Witness = "changed"
			} else if mode == "recheck-unexpected-body" {
				b := v1Body
				m.Body = &b
			}
			reply.Versions = []core.HistoricalVersion{m}
		case req.BeforeVersion == 3 && req.Limit == 1:
			m := v2Meta
			if mode == "unchanged" {
				m = testHistoryVersionPayload(2, repo, "task-a", "writer-b", v1Body, false)
				reply.CurrentLifecycle = "superseded"
			} else if mode == "tombstone-recheck-b" {
				reply.CurrentLifecycle = "tombstoned"
			} else if mode == "digest-changed-b" {
				m.BodySHA256 = strings.Repeat("f", 64)
			} else if mode == "missing-recheck-b" {
				reply.Versions = []core.HistoricalVersion{}
				json.NewEncoder(w).Encode(map[string]any{"schema": "cairn.response/1", "ok": true, "status": "OK", "data": reply})
				return
			}
			reply.Versions = []core.HistoricalVersion{m}
		default:
			t.Fatalf("unexpected history call %+v", req)
		}
		json.NewEncoder(w).Encode(map[string]any{"schema": "cairn.response/1", "ok": true, "status": "OK", "data": reply})
	})

	// 1. Flag mode: 4 calls, exact unified diff hunks.
	res, err := run(context.Background(), append(append([]string{}, args...), "history-diff", "--record", id, "--from", "1", "--to", "2"), strings.NewReader(""))
	if err != nil {
		t.Fatalf("good flag history-diff failed: %v", err)
	}
	got, ok := res.(historyDiffResult)
	if !ok || !got.SeparateSnapshots || !got.Historical || !got.TextChanged || callNum != 4 || len(got.Hunks) != 1 {
		t.Fatalf("unexpected diff result: calls=%d res=%+v", callNum, res)
	}
	if got.From.ObservedWriter != "writer-a" || got.To.ObservedWriter != "writer-b" {
		t.Fatalf("writers mismatch: %+v", got)
	}

	// 2. JSON stdin unchanged text (superseded copy).
	mode, callNum = "unchanged", 0
	res, err = run(context.Background(), append(append([]string{}, args...), "history-diff"), strings.NewReader(`{"record_id":"`+id+`","from_version":1,"to_version":2}`))
	if err != nil {
		t.Fatalf("unchanged stdin failed: %v", err)
	}
	got = res.(historyDiffResult)
	if got.TextChanged || got.Note != "no text change" || got.CurrentLifecycle != "superseded" || len(got.Hunks) != 0 {
		t.Fatalf("unchanged diff wrong: %+v", got)
	}

	// 3. Uniform refusal on every injected mid-read withdrawal, envelope, cross-repo, or tampering case.
	for _, tc := range []string{"witness-changed", "withdraw-recheck-a", "tombstone-recheck-b", "digest-changed-b", "missing-recheck-b", "recheck-unexpected-body", "envelope", "cross-repo", "corrupt-sha"} {
		mode, callNum = tc, 0
		res, err = run(context.Background(), append(append([]string{}, args...), "history-diff", "--record", id, "--from", "1", "--to", "2"), strings.NewReader(""))
		assertUniformDiffRefusal(t, res, err)
	}

	// 4. Tight output byte cap triggers BUDGET_REFUSED with empty result.
	mode = "good"
	res, err = run(context.Background(), append(append([]string{}, args...), "history-diff", "--record", id, "--from", "1", "--to", "2", "--max-bytes", "512"), strings.NewReader(""))
	if res != nil || core.Code(err) != "BUDGET_REFUSED" {
		t.Fatalf("tiny budget expected BUDGET_REFUSED, got res=%v err=%v", res, err)
	}
	mode = "unchanged"
	for _, n := range []int{historyDiffMaxLinesPerSide, historyDiffMaxLinesPerSide + 1} {
		v1Body = strings.Repeat("a\n", n-1) + "a"
		v1Full = testHistoryVersionPayload(1, repo, "task-a", "writer-a", v1Body, true)
		v1Meta = testHistoryVersionPayload(1, repo, "task-a", "writer-a", v1Body, false)
		res, err = run(context.Background(), append(append([]string{}, args...), "history-diff", id, "1", "2"), strings.NewReader(""))
		if n == historyDiffMaxLinesPerSide {
			if err != nil || res.(historyDiffResult).TextChanged {
				t.Fatalf("unchanged at limit: %v", err)
			}
		} else if res != nil || core.Code(err) != "BUDGET_REFUSED" {
			t.Fatalf("unchanged above line limit: %v", err)
		}
	}

}

func TestHistoryDiffWorkBoundsRefuseHugeLineOrEditCount(t *testing.T) {
	manyLines := strings.Repeat("x\n", historyDiffMaxLinesPerSide+5)
	if _, err := buildBoundedLineDiff(manyLines, "x\n"); core.Code(err) != "BUDGET_REFUSED" {
		t.Fatalf("line overflow expected BUDGET_REFUSED, got %v", err)
	}
	var a, b strings.Builder
	for i := 0; i < 2500; i++ {
		a.WriteString("old\n")
		b.WriteString("new\n")
	}
	if _, err := buildBoundedLineDiff(a.String(), b.String()); core.Code(err) != "BUDGET_REFUSED" {
		t.Fatalf("edit overflow expected BUDGET_REFUSED, got %v", err)
	}
}

type historyDiffLiveEnv struct {
	dsn         string
	repo        string
	foreignRepo string
	admin       *core.Store
	socket      string
	hostedToken string
	localToken  string
	remoteToken string
}

func newHistoryDiffLiveEnv(t *testing.T) *historyDiffLiveEnv {
	t.Helper()
	dsn := disposableDatabase(t)
	ctx := context.Background()
	repo, foreign := "/repo/orchard", "/repo/foreign"
	admin, err := core.Open(ctx, dsn, core.Channel{Principal: "operator:c04-test", Operator: true, Repo: repo})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	if err := admin.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeTok := func(name, secret string) (string, string) {
		sum := sha256.Sum256([]byte(secret))
		p := filepath.Join(dir, name+".token")
		if err := os.WriteFile(p, []byte(secret), 0o600); err != nil {
			t.Fatal(err)
		}
		return p, hex.EncodeToString(sum[:])
	}
	hostedPath, hostedSum := writeTok("hosted", "tok-hosted-c04")
	localPath, localSum := writeTok("local", "tok-local-c04")
	remotePath, remoteSum := writeTok("remote", "tok-remote-c04")

	api, err := localapi.New(ctx, dsn, []localapi.Identity{
		{TokenSHA256: hostedSum, Principal: "agent:hosted", Repo: repo, Role: "agent", Destination: "hosted"},
		{TokenSHA256: localSum, Principal: "agent:local", Repo: repo, Role: "agent", Destination: "local"},
		{TokenSHA256: remoteSum, Principal: "machine:m1/observer", MachineID: "m1", Repo: repo, Role: "observer", Destination: "hosted", Remote: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(api.Close)
	sockDir, err := os.MkdirTemp("/tmp", "cairn-c04-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sock := filepath.Join(sockDir, "api.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: api}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		if err := <-done; err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Error(err)
		}
	})
	return &historyDiffLiveEnv{
		dsn: dsn, repo: repo, foreignRepo: foreign, admin: admin,
		socket: sock, hostedToken: hostedPath, localToken: localPath, remoteToken: remotePath,
	}
}

func (e *historyDiffLiveEnv) diff(token, recordID string, from, to int) (any, error) {
	return run(context.Background(), []string{
		"agent", "--socket", e.socket, "--token-file", token,
		"history-diff", "--record", recordID,
		"--from", strconv.Itoa(from), "--to", strconv.Itoa(to),
	}, strings.NewReader(""))
}

func TestHistoryDiffIntegrationOrchardAndRefusalEquivalence(t *testing.T) {
	env := newHistoryDiffLiveEnv(t)
	ctx := context.Background()

	// 1. Orchard v1 -> revised v2 -> superseded v3 (replacement narrower local policy).
	orchard, err := env.admin.Create(ctx, core.CreateRequest{
		RequestID: uuid.NewString(),
		Draft: core.Draft{
			Kind: "decision", Body: "Orchard line 1\nUse legacy policy.\n",
			ClaimType: "self", Sensitivity: "shareable",
			Scope: core.Scope{Repo: env.repo, TaskID: "*", RunID: "*"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.admin.Revise(ctx, core.ReviseRequest{
		RequestID: uuid.NewString(), RecordID: orchard.RecordID, ExpectedVersion: 1,
		Repo: env.repo, Body: "Orchard line 1\nUse updated policy v2.\n",
	}); err != nil {
		t.Fatal(err)
	}
	narrow, err := env.admin.Create(ctx, core.CreateRequest{
		RequestID: uuid.NewString(),
		Draft: core.Draft{
			Kind: "decision", Body: "Narrow local replacement policy",
			ClaimType: "self", Sensitivity: "local",
			Scope: core.Scope{Repo: env.repo, TaskID: "*", RunID: "*"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	// The API stores every note shareable (CAIRN-1152). Read paths still honor
	// a row that an older binary stored local, so these cases start from one.
	markLocal := func(recordID string) {
		t.Helper()
		db, err := pgx.Connect(ctx, env.dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close(ctx)
		if _, err = db.Exec(ctx, `UPDATE cairn.memory_record SET sensitivity='local' WHERE record_id=$1`, recordID); err != nil {
			t.Fatal(err)
		}
	}
	markLocal(narrow.RecordID)
	preview, err := env.admin.PreviewRetraction(ctx, orchard.RecordID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.admin.Supersede(ctx, core.SupersedeRequest{
		RequestID: uuid.NewString(), RecordID: orchard.RecordID, ExpectedVersion: 2,
		Replacement: core.RecordVersionRef{RecordID: narrow.RecordID, Version: 1},
		PreviewID:   preview.PreviewID, Reason: "Narrowed into local replacement",
	}); err != nil {
		t.Fatal(err)
	}

	res12, err := env.diff(env.hostedToken, orchard.RecordID, 1, 2)
	if err != nil {
		t.Fatalf("Orchard v1..v2 failed: %v", err)
	}
	d12 := res12.(historyDiffResult)
	if !d12.TextChanged || !d12.SeparateSnapshots || d12.CurrentLifecycle != "superseded" || len(d12.Hunks) == 0 {
		t.Fatalf("Orchard v1..v2 unexpected: %+v", d12)
	}
	res23, err := env.diff(env.hostedToken, orchard.RecordID, 2, 3)
	if err != nil {
		t.Fatalf("Orchard v2..v3 failed: %v", err)
	}
	d23 := res23.(historyDiffResult)
	encoded23, _ := json.Marshal(d23)
	if d23.TextChanged || d23.Note != "no text change" || d23.CurrentLifecycle != "superseded" ||
		strings.Contains(string(encoded23), narrow.RecordID) || strings.Contains(string(encoded23), "Narrow local replacement") {
		t.Fatalf("Orchard v2..v3 leaked or misreported: %s", encoded23)
	}

	// Browser remains current-only and unaffected.
	if mems, err := env.admin.SwarmMemories(ctx, env.repo, true, "", "", 20, 0, func(core.SwarmMemory) bool { return true }); err != nil || len(mems.Records) == 0 {
		t.Fatalf("browser view check failed: %v", err)
	}

	// 2. Local-only record with revision: local sees diff; hosted sees uniform refusal.
	if _, err := env.admin.Revise(ctx, core.ReviseRequest{
		RequestID: uuid.NewString(), RecordID: narrow.RecordID, ExpectedVersion: 1,
		Repo: env.repo, Body: "Narrow local replacement policy v2",
	}); err != nil {
		t.Fatal(err)
	}
	if res, err := env.diff(env.localToken, narrow.RecordID, 1, 2); err != nil || !res.(historyDiffResult).TextChanged {
		t.Fatalf("local agent cannot diff local record: %v %v", res, err)
	}
	resHostedLocal, errHostedLocal := env.diff(env.hostedToken, narrow.RecordID, 1, 2)
	assertUniformDiffRefusal(t, resHostedLocal, errHostedLocal)

	// 3. Conflict member with hidden local counterpart: diffs shareable member only without conflict leaks; hidden member refused uniformly.
	pubConflict, err := env.admin.Create(ctx, core.CreateRequest{
		RequestID: uuid.NewString(),
		Draft: core.Draft{
			Kind: "note", Body: "Conflict A v1", ClaimType: "self", Sensitivity: "shareable",
			Scope: core.Scope{Repo: env.repo, TaskID: "*", RunID: "*"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.admin.Revise(ctx, core.ReviseRequest{
		RequestID: uuid.NewString(), RecordID: pubConflict.RecordID, ExpectedVersion: 1,
		Repo: env.repo, Body: "Conflict A v2",
	}); err != nil {
		t.Fatal(err)
	}
	privConflict, err := env.admin.Create(ctx, core.CreateRequest{
		RequestID: uuid.NewString(),
		Draft: core.Draft{
			Kind: "note", Body: "Hidden member body", ClaimType: "self", Sensitivity: "local",
			Scope: core.Scope{Repo: env.repo, TaskID: "*", RunID: "*"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	markLocal(privConflict.RecordID)
	dispute, err := env.admin.Dispute(ctx, core.DisputeRequest{
		RequestID: uuid.NewString(), RecordIDs: []string{pubConflict.RecordID, privConflict.RecordID}, Reason: "Two positions",
	})
	if err != nil {
		t.Fatal(err)
	}
	resConf, err := env.diff(env.hostedToken, pubConflict.RecordID, 1, 2)
	if err != nil {
		t.Fatalf("conflict shareable diff failed: %v", err)
	}
	encodedConf, _ := json.Marshal(resConf)
	if strings.Contains(string(encodedConf), dispute.ID) || strings.Contains(string(encodedConf), privConflict.RecordID) || strings.Contains(string(encodedConf), "Hidden member") {
		t.Fatalf("conflict metadata leaked: %s", encodedConf)
	}

	// 4. Foreign-repo, random UUID, above-current, forgotten, single-version excluded, coordination envelope, remote observer.
	foreignAdmin, err := core.Open(ctx, env.dsn, core.Channel{Principal: "operator:foreign", Operator: true, Repo: env.foreignRepo})
	if err != nil {
		t.Fatal(err)
	}
	defer foreignAdmin.Close()
	foreignRec, err := foreignAdmin.Create(ctx, core.CreateRequest{
		RequestID: uuid.NewString(),
		Draft: core.Draft{
			Kind: "note", Body: "foreign v1", ClaimType: "self", Sensitivity: "shareable",
			Scope: core.Scope{Repo: env.foreignRepo, TaskID: "*", RunID: "*"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := foreignAdmin.Revise(ctx, core.ReviseRequest{
		RequestID: uuid.NewString(), RecordID: foreignRec.RecordID, ExpectedVersion: 1,
		Repo: env.foreignRepo, Body: "foreign v2",
	}); err != nil {
		t.Fatal(err)
	}

	// Forgotten record.
	forgotten, err := env.admin.Create(ctx, core.CreateRequest{
		RequestID: uuid.NewString(),
		Draft: core.Draft{
			Kind: "note", Body: "forget v1", ClaimType: "self", Sensitivity: "shareable",
			Scope: core.Scope{Repo: env.repo, TaskID: "*", RunID: "*"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.admin.Revise(ctx, core.ReviseRequest{
		RequestID: uuid.NewString(), RecordID: forgotten.RecordID, ExpectedVersion: 1,
		Repo: env.repo, Body: "forget v2",
	}); err != nil {
		t.Fatal(err)
	}
	root, err := env.admin.Bootstrap(ctx, core.BootstrapRequest{
		RequestID: uuid.NewString(), Reason: "Bootstrap C04 test operator root",
	})
	if err != nil {
		t.Fatal(err)
	}
	delPrev, err := env.admin.PreviewDeletion(ctx, forgotten.RecordID)
	if err != nil {
		t.Fatal(err)
	}
	delRes, err := env.admin.Forget(ctx, core.ForgetRequest{
		RequestID: uuid.NewString(), RecordID: forgotten.RecordID, ExpectedVersion: 2,
		GrantID: root.ID, PreviewID: delPrev.PreviewID,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Excluded v1 on an otherwise valid two-version record.
	excl, err := env.admin.Create(ctx, core.CreateRequest{
		RequestID: uuid.NewString(),
		Draft: core.Draft{
			Kind: "note", Body: "excl v1", ClaimType: "self", Sensitivity: "shareable",
			Scope: core.Scope{Repo: env.repo, TaskID: "*", RunID: "*"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.admin.Revise(ctx, core.ReviseRequest{
		RequestID: uuid.NewString(), RecordID: excl.RecordID, ExpectedVersion: 1,
		Repo: env.repo, Body: "excl v2",
	}); err != nil {
		t.Fatal(err)
	}
	db, err := pgx.Connect(ctx, env.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	if _, err := db.Exec(ctx, `UPDATE cairn.record_version SET payload_deleted_by=$2 WHERE record_id=$1 AND version=1`, excl.RecordID, delRes.DeletionID); err != nil {
		t.Fatal(err)
	}

	// Coordination envelope record by task scope.
	coord, err := env.admin.Create(ctx, core.CreateRequest{
		RequestID: uuid.NewString(),
		Draft: core.Draft{
			Kind: "note", Body: "coord v1", ClaimType: "self", Sensitivity: "shareable",
			Scope: core.Scope{Repo: env.repo, TaskID: "coordination-result/" + uuid.NewString(), RunID: "*"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.admin.Revise(ctx, core.ReviseRequest{
		RequestID: uuid.NewString(), RecordID: coord.RecordID, ExpectedVersion: 1,
		Repo: env.repo, Body: "coord v2",
	}); err != nil {
		t.Fatal(err)
	}

	refusalCases := map[string]struct {
		tok, id  string
		from, to int
	}{
		"foreign-repo":    {env.hostedToken, foreignRec.RecordID, 1, 2},
		"random-uuid":     {env.hostedToken, uuid.NewString(), 1, 2},
		"hosted-on-local": {env.hostedToken, narrow.RecordID, 1, 2},
		"excluded-v1":     {env.hostedToken, excl.RecordID, 1, 2},
		"forgotten":       {env.hostedToken, forgotten.RecordID, 1, 2},
		"above-current":   {env.hostedToken, orchard.RecordID, 1, 99},
		"coord-envelope":  {env.localToken, coord.RecordID, 1, 2},
		"remote-observer": {env.remoteToken, orchard.RecordID, 1, 2},
	}
	var firstMsg string
	for name, tc := range refusalCases {
		r, e := env.diff(tc.tok, tc.id, tc.from, tc.to)
		assertUniformDiffRefusal(t, r, e)
		if firstMsg == "" {
			firstMsg = e.Error()
		} else if e.Error() != firstMsg {
			t.Fatalf("%s error %q differs from %q", name, e.Error(), firstMsg)
		}
	}
}
