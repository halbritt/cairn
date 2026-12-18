package coordination

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/halbritt/cairn/internal/lifecycle/journal"
	"github.com/halbritt/cairn/internal/lifecycle/value"
)

func newTestWatchCLI(t *testing.T, root, procRoot string) (*CLI, *value.SourceReaderProfile, *[]string) {
	t.Helper()
	cli, prof := newTestHookCLI(t, root)
	prof.Definition.Readers[siteLastJSONLRecord] = value.ReaderRoute{
		Input:  "bytes-json",
		Domain: "synthetic",
	}
	cli.ProcRoot = procRoot
	cli.Engine = nil
	var ops []string
	cli.Host.Call = func(_ context.Context, _ *value.Value, op string, body *value.Value, _ NativeCallOptions) (*value.Value, error) {
		ops = append(ops, op)
		switch op {
		case "agent-register":
			return nativeMap(
				"agent_id", "301e246e-a3b7-498b-b6a7-3d84e592097f",
				"execution_id", "da3e0447-4f10-40f7-b64d-6b66de691ef2",
				"native_session_id", body.Get("native_session_id"),
				"display_name", "agent-1268",
				"context_revision", 1,
				"metadata", body.Get("metadata"),
			), nil
		case "agent-heartbeat":
			return nativeMap(
				"agent_id", body.Get("agent_id"),
				"execution_id", body.Get("execution_id"),
				"native_session_id", "11111111-1111-4111-8111-111111111111",
				"display_name", "agent-1268",
				"context_revision", 2,
				"metadata", nativeMap("state", "idle", "delivery_mode", "existing-session", "workspace", root),
			), nil
		case "session-inbox-ready":
			return nativeMap("delivery_id", nil), nil
		case "session-delivery-observe":
			return nativeMap("ok", true), nil
		case "agent-leave":
			return nativeMap("stopped", true), nil
		default:
			return nativeMap("ok", true), nil
		}
	}
	return cli, prof, &ops
}

func TestWatchOnceRegisterHeartbeatRetireAndQ10(t *testing.T) {
	root := t.TempDir()
	procRoot := procFixtureRoot(t)
	cli, _, ops := newTestWatchCLI(t, root, procRoot)
	liveRef := writeProcessFixture(t, procRoot, processFixture{pid: 2100, parent: 1, start: 500, state: "S", comm: "claude", exe: "/usr/bin/claude", argv: []string{"claude"}})
	stateDir := filepath.Join(root, "state")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cfgDir := filepath.Join(root, "configs")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := nativeMap("binding", "claude-test", "harness", "claude", "repo", "/repo", "cairn", "/bin/true", "state_dir", stateDir, "socket", filepath.Join(root, "api.sock"), "token_file", filepath.Join(root, "token"), "native_delivery", true, "idle_wakeup", "/bin/true")
	cfgPath := filepath.Join(cfgDir, "claude-test.json")
	writePrivateFile(t, cfgPath, encodeFixtureJSON(t, cfg), 0o600)

	s1Path := filepath.Join(stateDir, "s1.json")
	procVal := nativeMap("pid", liveRef.PID, "start", int64(liveRef.Start), "boot", liveRef.Boot)
	regVal := nativeMap("native_session_id", "11111111-1111-4111-8111-111111111111", "metadata", nativeMap("state", "idle", "delivery_mode", "existing-session", "workspace", root))
	writePrivateFile(t, s1Path, encodeFixtureJSON(t, nativeMap("native_session_id", "11111111-1111-4111-8111-111111111111", "workspace", root, "process", procVal, "registration", regVal)), 0o600)

	// 1. First WatchCommand --once registers the live session.
	var out, errOut bytes.Buffer
	code, err := cli.RunCLI(context.Background(), []string{"watch", "--config-dir", cfgDir, "--once"}, strings.NewReader(""), &out, &errOut)
	if err != nil || code != 0 || len(*ops) != 1 || (*ops)[0] != "agent-register" {
		t.Fatalf("register cycle failed: code=%d err=%v ops=%v errOut=%q", code, err, *ops, errOut.String())
	}

	// 2. Second WatchOnce heartbeats, checks inbox ready, and reports delivery observation.
	*ops = nil
	if err := cli.WatchOnce(context.Background(), cfg, &errOut); err != nil {
		t.Fatal(err)
	}
	if len(*ops) < 2 || (*ops)[0] != "agent-heartbeat" || (*ops)[1] != "session-inbox-ready" {
		t.Fatalf("heartbeat cycle unexpected ops: %v (errOut=%q)", *ops, errOut.String())
	}

	// 3. Dead process retires the registered session.
	deadProc := nativeMap("pid", 9999, "start", 500, "boot", liveRef.Boot)
	s1State, err := cli.read(s1Path, SiteSessionRead)
	if err != nil {
		t.Fatal(err)
	}
	s1State.Set("process", deadProc)
	if err := cli.writeState(s1Path, s1State); err != nil {
		t.Fatal(err)
	}
	*ops = nil
	if err := cli.WatchOnce(context.Background(), cfg, &errOut); err != nil {
		t.Fatal(err)
	}
	s1After, err := cli.read(s1Path, SiteSessionRead)
	if err != nil || !value.Truth(s1After.Get("retired")) {
		t.Fatalf("expected retired state after dead process, got %v (err=%v)", s1After, err)
	}

	// 4. Q10: NonObjectError (AttributeError) on non-object state (including falsy []) escapes WatchOnce.
	badPath := filepath.Join(stateDir, "s2.json")
	writePrivateFile(t, badPath, []byte("[]"), 0o600)
	err = cli.WatchOnce(context.Background(), cfg, &errOut)
	var nonObj *journal.NonObjectError
	if !errors.As(err, &nonObj) {
		t.Fatalf("expected NonObjectError to escape WatchOnce, got %v", err)
	}
}

func TestWatchRetiresStaleSessionAndSuppressesWake(t *testing.T) {
	root := t.TempDir()
	procRoot := procFixtureRoot(t)
	cli, _, _ := newTestWatchCLI(t, root, procRoot)
	liveRef := writeProcessFixture(t, procRoot, processFixture{pid: 2150, parent: 1, start: 510, state: "S", comm: "claude", exe: "/usr/bin/claude", argv: []string{"claude"}})
	stateDir := filepath.Join(root, "state")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := nativeMap("binding", "claude-two", "harness", "claude", "repo", "/repo", "cairn", "/bin/true", "state_dir", stateDir, "socket", filepath.Join(root, "api.sock"), "token_file", filepath.Join(root, "token"), "native_delivery", true, "idle_wakeup", "/bin/true")
	agentID := "aaaaaaaa-1111-4111-8111-111111111111"
	execID := "bbbbbbbb-1111-4111-8111-111111111111"
	agentVal := nativeMap("agent_id", agentID, "execution_id", execID, "native_session_id", "11111111-1111-4111-8111-111111111111", "display_name", "agent-99", "metadata", nativeMap("state", "idle", "delivery_mode", "existing-session", "workspace", root))
	sPath := filepath.Join(stateDir, "stale.json")
	writePrivateFile(t, sPath, encodeFixtureJSON(t, nativeMap(
		"native_session_id", "11111111-1111-4111-8111-111111111111",
		"workspace", root,
		"process", nativeMap("pid", liveRef.PID, "start", int64(liveRef.Start), "boot", liveRef.Boot),
		"agent", agentVal,
		"idle_wake", nativeMap("delivery_id", "cccccccc-1111-4111-8111-111111111111", "session", nativeMap("agent_id", agentID, "execution_id", execID)),
	)), 0o600)

	var ops []string
	cli.Host.Call = func(_ context.Context, _ *value.Value, op string, _ *value.Value, _ NativeCallOptions) (*value.Value, error) {
		ops = append(ops, op)
		switch op {
		case "agent-heartbeat":
			return nil, &CoordinationError{Code: "STALE_SESSION", Message: "session has left"}
		case "agent-directory":
			stopped := nativeClone(agentVal)
			stopped.Set("stopped", value.Boolean(true))
			return nativeMap("agents", nativeList(stopped)), nil
		default:
			t.Fatalf("retired session must not invoke %s", op)
			return nil, nil
		}
	}

	var errOut bytes.Buffer
	if err := cli.WatchOnce(context.Background(), cfg, &errOut); err != nil {
		t.Fatal(err)
	}
	if errOut.Len() != 0 || len(ops) != 2 || ops[0] != "agent-heartbeat" || ops[1] != "agent-directory" {
		t.Fatalf("unexpected stale retire behavior: ops=%v errOut=%q", ops, errOut.String())
	}
	after, err := cli.read(sPath, SiteSessionRead)
	if err != nil || !value.Truth(after.Get("retired")) || !value.Truth(after.Get("ending")) || after.Get("idle_wake") != nil {
		t.Fatalf("expected retired=true, ending=true, idle_wake cleared; got %v (err=%v)", after, err)
	}

	// Subsequent watch cycle skips the retired state completely with zero RPCs.
	ops = nil
	if err := cli.WatchOnce(context.Background(), cfg, &errOut); err != nil {
		t.Fatal(err)
	}
	if len(ops) != 0 || errOut.Len() != 0 {
		t.Fatalf("expected zero ops/errors on subsequent watch of retired session, got ops=%v errOut=%q", ops, errOut.String())
	}

	// Same live process firing a hook after watcher stale-retirement must still
	// refuse with STALE_SESSION rather than usurping a newer execution.
	ns := cli.newNativeSession(cfg, after, sPath)
	obs := nativeMap("native_session_id", "11111111-1111-4111-8111-111111111111", "phase", "busy", "workspace", root, "project", "repo")
	proc := nativeMap("pid", liveRef.PID, "start", int64(liveRef.Start), "boot", liveRef.Boot)
	hookErr := cli.ensureHookAgentSession(context.Background(), ns, cfg, obs, proc, nil, true)
	if nativeCode(hookErr) != "STALE_SESSION" {
		t.Fatalf("expected STALE_SESSION on same-process hook after watcher stale-retire, got %v", hookErr)
	}
}

func TestWatchCodexErrorWake(t *testing.T) {
	if cls, name := codexErrorClass(value.Text("server_overloaded")); cls != "transient" || name != "server_overloaded" {
		t.Fatalf("unexpected codexErrorClass: %s, %s", cls, name)
	}
	if cls, name := codexErrorClass(nativeMap("http_connection_failed", nativeMap("http_status_code", 401))); cls != "persistent" || name != "http_connection_failed_401" {
		t.Fatalf("unexpected codexErrorClass 401: %s, %s", cls, name)
	}
	if cls, name := codexErrorClass(nativeMap("http_connection_failed", nativeMap("http_status_code", 503))); cls != "transient" || name != "http_connection_failed" {
		t.Fatalf("unexpected codexErrorClass 503: %s, %s", cls, name)
	}

}

func TestWatchAgySubagentFinished(t *testing.T) {
	for _, tc := range []agySubagentWatchCase{
		{name: "live starter", wantRetired: true},
		{name: "retired starter", parentState: "retired", wantRetired: true},
		{name: "ending starter", parentState: "ending", wantRetired: true},
		{name: "starter process mismatch", parentState: "retired", differentProcess: true},
		{name: "local inbox intent", parentState: "retired", inboxGuard: "inbox_intent"},
		{name: "local inbox attempt", parentState: "retired", inboxGuard: "inbox_attempt"},
		{name: "local inbox journal", parentState: "retired", inboxGuard: "inbox_journals"},
		{name: "organic claim intent", parentState: "retired", inboxGuard: "organic_claim_intent"},
		{name: "organic advance intent", parentState: "retired", inboxGuard: "organic_advance_intent"},
		{name: "unindexed inbox journal", parentState: "retired", unindexedJournal: true},
		{name: "quiet ALIVE helper", parentState: "retired", quietFor: 2 * time.Hour, wantRetired: true},
		{name: "recent ALIVE helper", parentState: "retired", quietFor: time.Minute},
		{name: "store inbox occupied", parentState: "retired", storeInboxOccupied: true},
		{name: "lost leave response", parentState: "retired", loseLeaveResponse: true, wantRetired: true},
		{name: "lost leave response with replaced execution", parentState: "retired", loseLeaveResponse: true, directoryExecution: "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testWatchAgySubagentFinished(t, tc)
		})
	}
}

type agySubagentWatchCase struct {
	name, parentState, inboxGuard, directoryExecution                                      string
	quietFor                                                                               time.Duration
	differentProcess, storeInboxOccupied, loseLeaveResponse, unindexedJournal, wantRetired bool
}

func testWatchAgySubagentFinished(t *testing.T, tc agySubagentWatchCase) {
	t.Helper()
	root := t.TempDir()
	procRoot := procFixtureRoot(t)
	cli, _, _ := newTestWatchCLI(t, root, procRoot)
	now := time.Date(2026, 11, 11, 18, 0, 0, 0, time.UTC)
	cli.Now = func() time.Time { return now }

	liveRef := writeProcessFixture(t, procRoot, processFixture{pid: 2200, parent: 1, start: 600, state: "S", comm: "agy", exe: "/usr/bin/agy", argv: []string{"agy"}})
	procVal := nativeMap("pid", liveRef.PID, "start", int64(liveRef.Start), "boot", liveRef.Boot)
	stateDir := filepath.Join(root, "state")
	agyHomeDir := filepath.Join(root, "agy_home")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := nativeMap("binding", "agy-test", "harness", "agy", "state_dir", stateDir, "agy_home", agyHomeDir, "api_socket", filepath.Join(root, "api.sock"), "token_file", filepath.Join(root, "token"), "native_delivery", true, "idle_wakeup", true)

	parentID := "11111111-1111-4111-8111-111111111111"
	subID := "22222222-2222-4222-8222-222222222222"
	// The helper is scanned first so an ending starter remains ending during lookup.
	parentPath := filepath.Join(stateDir, "z-parent.json")
	subPath := filepath.Join(stateDir, "sub.json")
	parentAgent := nativeMap("agent_id", "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", "execution_id", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", "native_session_id", parentID, "display_name", "parent-agent", "metadata", nativeMap("state", "busy", "delivery_mode", "existing-session", "workspace", root))
	subAgent := nativeMap("agent_id", "cccccccc-cccc-4ccc-8ccc-cccccccccccc", "execution_id", "dddddddd-dddd-4ddd-8ddd-dddddddddddd", "native_session_id", subID, "display_name", "sub-agent", "metadata", nativeMap("state", "idle", "delivery_mode", "existing-session", "workspace", root))
	parent := nativeMap("native_session_id", parentID, "workspace", root, "process", procVal, "agent", parentAgent)
	if tc.parentState != "" {
		parent.Set(tc.parentState, value.Boolean(true))
	}
	if tc.differentProcess {
		parent.Set("process", nativeMap("pid", liveRef.PID, "start", int64(liveRef.Start)+1, "boot", liveRef.Boot))
	}
	writePrivateFile(t, parentPath, encodeFixtureJSON(t, parent), 0o600)
	child := nativeMap("native_session_id", subID, "workspace", root, "process", procVal, "agent", subAgent)
	const attemptID = "33333333-3333-4333-8333-333333333333"
	ref := nativeMap("agent_id", subAgent.Get("agent_id"), "execution_id", subAgent.Get("execution_id"))
	switch tc.inboxGuard {
	case "inbox_intent":
		child.Set(tc.inboxGuard, nativeMap("request_id", attemptID, "session", ref))
		// Leave the intent unresolved while testing retirement eligibility.
		cli.Host.Release = func(context.Context, *NativeSession, string, bool) (bool, error) { return true, nil }
	case "inbox_attempt":
		child.Set(tc.inboxGuard, nativeMap("attempt_id", attemptID))
	case "inbox_journals":
		child.Set(tc.inboxGuard, stringArray(attemptID))
	case "organic_claim_intent":
		child.Set(tc.inboxGuard, nativeMap("request_id", attemptID, "session", ref, "native_owner_turn_id", "organic-turn"))
	case "organic_advance_intent":
		// Only the saved advance remains in the local record.
		child.Set(tc.inboxGuard, nativeMap("request_id", "44444444-4444-4444-8444-444444444444", "session", ref, "attempt_id", attemptID, "version", 1, "root_id", "55555555-5555-4555-8555-555555555555"))
	}
	if tc.unindexedJournal {
		pending := nativeMap("schema", journal.Schema, "attempt_id", attemptID, "session", ref)
		writePrivateFile(t, filepath.Join(stateDir, "intents", attemptID+".json"), encodeFixtureJSON(t, pending), 0o600)
		lock, err := TryAcquireIntentLock(stateDir, attemptID)
		if err != nil {
			t.Fatal(err)
		}
		defer mustRelease(t, lock)
	}
	writePrivateFile(t, subPath, encodeFixtureJSON(t, child), 0o600)

	subMetaDir := filepath.Join(agyHomeDir, "brain", parentID, ".system_generated", "subagents")
	if err := os.MkdirAll(subMetaDir, 0o700); err != nil {
		t.Fatal(err)
	}
	registryState := "SUBAGENT_STATE_KILLED"
	if tc.quietFor != 0 {
		registryState = "SUBAGENT_STATE_ALIVE"
		endedAt := now.Add(-tc.quietFor)
		transcript := filepath.Join(agyHomeDir, "brain", subID, ".system_generated", "logs", "transcript.jsonl")
		writePrivateFile(t, transcript, append(encodeFixtureJSON(t, nativeMap("type", "PLANNER_RESPONSE", "source", "MODEL", "status", "DONE", "created_at", endedAt.Format(time.RFC3339))), '\n'), 0o600)
		if err := os.Chtimes(transcript, endedAt, endedAt); err != nil {
			t.Fatal(err)
		}
	}
	registryPath := filepath.Join(subMetaDir, subID+".json")
	writePrivateFile(t, registryPath, encodeFixtureJSON(t, nativeMap("conversationId", subID, "state", registryState)), 0o600)

	var childLeaves, childHeartbeats, directoryLookups int
	baseCall := cli.Host.Call
	cli.Host.Call = func(ctx context.Context, config *value.Value, op string, body *value.Value, opts NativeCallOptions) (*value.Value, error) {
		if nativeEqual(body.Get("agent_id"), subAgent.Get("agent_id")) {
			switch op {
			case "agent-leave":
				childLeaves++
				if !value.Truth(body.Get("if_inbox_empty")) {
					t.Fatal("helper leave must guard store inbox custody")
				}
				if tc.loseLeaveResponse && childLeaves == 1 {
					return nil, &CoordinationError{Code: "API_UNAVAILABLE", Message: "response lost after store leave"}
				}
				return nativeMap("stopped", !tc.storeInboxOccupied), nil
			case "agent-heartbeat":
				childHeartbeats++
				if tc.directoryExecution != "" {
					return nil, &CoordinationError{Code: "STALE_SESSION", Message: "execution replaced"}
				}
				return subAgent, nil
			case "agent-directory":
				directoryLookups++
				stopped := nativeClone(subAgent)
				stopped.Set("stopped", value.Boolean(true))
				if tc.directoryExecution != "" {
					stopped.Set("execution_id", value.Text(tc.directoryExecution))
				}
				return nativeMap("agents", nativeList(stopped)), nil
			}
		}
		if op == "session-organic-notice-claim" && nativeEqual(body.Get("session"), ref) {
			return nil, &CoordinationError{Code: "API_UNAVAILABLE", Message: "organic claim remains uncertain"}
		}
		return baseCall(ctx, config, op, body, opts)
	}

	var errOut bytes.Buffer
	if err := cli.WatchOnce(context.Background(), cfg, &errOut); err != nil {
		t.Fatal(err)
	}
	subAfter, err := cli.read(subPath, SiteSessionRead)
	if tc.loseLeaveResponse {
		if err != nil || value.Truth(subAfter.Get("ending")) || value.Truth(subAfter.Get("retired")) {
			t.Fatalf("an uncertain leave cannot publish ending or retired (read error=%v, stderr=%q)", err, errOut.String())
		}
		if err := os.Remove(registryPath); err != nil {
			t.Fatal(err)
		}
		if err := cli.WatchOnce(context.Background(), cfg, &errOut); err != nil {
			t.Fatal(err)
		}
		if directoryLookups != 1 {
			t.Fatalf("expected one directory lookup to reconcile the lost reply, got %d", directoryLookups)
		}
		subAfter, err = cli.read(subPath, SiteSessionRead)
	}
	if err != nil || value.Truth(subAfter.Get("retired")) != tc.wantRetired {
		t.Fatalf("helper retired=%v, want %v (read error=%v, stderr=%q)", value.Truth(subAfter.Get("retired")), tc.wantRetired, err, errOut.String())
	}
	if tc.directoryExecution == "" && subAfter.Get(agySubagentLeavePending) != nil {
		t.Fatal("a resolved leave should clear its pending record")
	}
	if tc.wantRetired {
		evidence := subAfter.Get("ending_evidence")
		if childLeaves != 1 || childHeartbeats != 0 || !value.SameText(subAfter.Get("ending_reason"), "agy_subagent_finished") ||
			!value.SameText(evidence.Get("registry_state"), registryState) || !value.SameText(evidence.Get("parent_native_session_id"), parentID) {
			t.Fatalf("unexpected retirement evidence %v, leaves=%d, heartbeats=%d", evidence, childLeaves, childHeartbeats)
		}
		return
	}
	wantLeaves := 0
	if tc.storeInboxOccupied || tc.loseLeaveResponse {
		wantLeaves = 1
	}
	if childLeaves != wantLeaves || childHeartbeats != 1 || value.Truth(subAfter.Get("ending")) || subAfter.Get("ending_evidence") != nil {
		t.Fatalf("expected helper to stay online, leaves=%d (want %d), heartbeats=%d, ending=%v, evidence=%v, stderr=%q",
			childLeaves, wantLeaves, childHeartbeats, value.Truth(subAfter.Get("ending")), subAfter.Get("ending_evidence"), errOut.String())
	}
}

func TestWatchIdleWakeInboxAndOpenCodeCancel(t *testing.T) {
	root := t.TempDir()
	procRoot := procFixtureRoot(t)
	cli, _, ops := newTestWatchCLI(t, root, procRoot)
	now := time.Date(2026, 11, 11, 18, 30, 0, 0, time.UTC)
	cli.Now = func() time.Time { return now }

	liveRef := writeProcessFixture(t, procRoot, processFixture{pid: 2300, parent: 1, start: 700, state: "S", comm: "agy", exe: "/usr/bin/agy", argv: []string{"agy"}, environ: []byte("HERDR_SOCKET=/tmp/herdr.sock\x00HERDR_PANE_ID=w4V:p9\x00")})
	procVal := nativeMap("pid", liveRef.PID, "start", int64(liveRef.Start), "boot", liveRef.Boot)
	stateDir := filepath.Join(root, "state")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	deliveryID := "33333333-3333-4333-8333-333333333333"
	attemptID := "44444444-4444-4444-8444-444444444444"
	leaseID := "55555555-5555-4555-8555-555555555555"

	baseCall := cli.Host.Call
	cli.Host.Call = func(ctx context.Context, cfg *value.Value, op string, body *value.Value, opts NativeCallOptions) (*value.Value, error) {
		switch op {
		case "session-inbox-ready":
			return nativeMap("delivery_id", deliveryID), nil
		case "session-inbox-reconcile":
			if value.SameText(body.Get("reason"), "delivery_completed") {
				return nil, &CoordinationError{Code: "DELIVERY_ACTIVE", Message: "delivery is still active"}
			}
			return nativeMap("released", true), nil
		case "event-renew":
			*ops = append(*ops, op)
			return nativeMap("delivery_id", deliveryID, "lease_id", leaseID, "state", "leased", "event", nativeMap("event_id", deliveryID, "kind", "request")), nil
		default:
			return baseCall(ctx, cfg, op, body, opts)
		}
	}

	cfg := nativeMap("binding", "agy-wake", "harness", "agy", "repo", "/repo", "cairn", "/bin/true", "state_dir", stateDir, "socket", filepath.Join(root, "api.sock"), "token_file", filepath.Join(root, "token"), "native_delivery", true, "idle_wakeup", "/bin/true")
	sPath := filepath.Join(stateDir, "s1.json")
	agentVal := nativeMap("agent_id", "301e246e-a3b7-498b-b6a7-3d84e592097f", "execution_id", "da3e0447-4f10-40f7-b64d-6b66de691ef2", "native_session_id", "11111111-1111-4111-8111-111111111111", "display_name", "agent-1268", "metadata", nativeMap("state", "idle", "delivery_mode", "existing-session", "workspace", root))
	writePrivateFile(t, sPath, encodeFixtureJSON(t, nativeMap("native_session_id", "11111111-1111-4111-8111-111111111111", "workspace", root, "process", procVal, "agent", agentVal)), 0o600)

	var errOut bytes.Buffer
	if err := cli.WatchOnce(context.Background(), cfg, &errOut); err != nil {
		t.Fatal(err)
	}
	afterWake, err := cli.read(sPath, SiteSessionRead)
	if err != nil || nativeText(afterWake.Get("wake_refusal").Get("delivery_id")) != deliveryID || nativeText(afterWake.Get("delivery_observation").Get("value").Get("condition")) != "terminal_host_unavailable" {
		t.Fatalf("expected wake_refusal and terminal_host_unavailable delivery_observation for delivery_id %s, got %v (errOut=%q)", deliveryID, afterWake, errOut.String())
	}

	// Active inbox_intent without turn end renews lease during watchInbox.
	sessRef := nativeMap("agent_id", "301e246e-a3b7-498b-b6a7-3d84e592097f", "execution_id", "da3e0447-4f10-40f7-b64d-6b66de691ef2")
	afterWake.Set("inbox_intent", nativeMap("request_id", attemptID, "session", sessRef))
	afterWake.Set("inbox_attempt", nativeMap("attempt_id", attemptID, "session", sessRef, "delivery", nativeMap("delivery_id", deliveryID, "lease_id", leaseID, "event", nativeMap("kind", "request"))))
	if err := cli.writeState(sPath, afterWake); err != nil {
		t.Fatal(err)
	}
	*ops = nil
	if err := cli.WatchOnce(context.Background(), cfg, &errOut); err != nil {
		t.Fatal(err)
	}
	if !nativeContains(*ops, "event-renew") {
		t.Fatalf("expected event-renew in watchInbox, got ops=%v", *ops)
	}
}

func TestWatchInboxFlushAttemptScope(t *testing.T) {
	root := t.TempDir()
	procRoot := procFixtureRoot(t)
	cli, _, ops := newTestWatchCLI(t, root, procRoot)
	stateDir := filepath.Join(root, "state")
	if err := os.MkdirAll(filepath.Join(stateDir, "intents"), 0o700); err != nil {
		t.Fatal(err)
	}
	deliveryID := "33333333-3333-4333-8333-333333333333"
	oldAttempt := "66666666-6666-4666-8666-666666666666"
	attemptID := "44444444-4444-4444-8444-444444444444"
	leaseID := "55555555-5555-4555-8555-555555555555"

	baseCall := cli.Host.Call
	cli.Host.Call = func(ctx context.Context, cfg *value.Value, op string, body *value.Value, opts NativeCallOptions) (*value.Value, error) {
		switch op {
		case "session-inbox-reconcile":
			*ops = append(*ops, op)
			if value.SameText(body.Get("reason"), "delivery_completed") {
				return nil, &CoordinationError{Code: "DELIVERY_ACTIVE", Message: "delivery is still active"}
			}
			return nativeMap("released", true), nil
		case "event-renew":
			*ops = append(*ops, op)
			return nativeMap("delivery_id", deliveryID, "lease_id", leaseID, "state", "leased", "event", nativeMap("event_id", deliveryID, "kind", "request")), nil
		default:
			return baseCall(ctx, cfg, op, body, opts)
		}
	}

	cfg := nativeMap("binding", "claude-scope", "harness", "claude", "repo", "/repo", "cairn", "/bin/true", "state_dir", stateDir, "socket", filepath.Join(root, "api.sock"), "token_file", filepath.Join(root, "token"), "native_delivery", true)
	sessRef := nativeMap("agent_id", "301e246e-a3b7-498b-b6a7-3d84e592097f", "execution_id", "da3e0447-4f10-40f7-b64d-6b66de691ef2")
	agentVal := nativeMap("agent_id", "301e246e-a3b7-498b-b6a7-3d84e592097f", "execution_id", "da3e0447-4f10-40f7-b64d-6b66de691ef2", "native_session_id", "11111111-1111-4111-8111-111111111111", "display_name", "agent-1268", "metadata", nativeMap("state", "busy", "delivery_mode", "existing-session", "workspace", root))
	state := nativeMap(
		"native_session_id", "11111111-1111-4111-8111-111111111111",
		"workspace", root,
		"agent", agentVal,
		"inbox_intent", nativeMap("request_id", attemptID, "session", sessRef),
		"inbox_attempt", nativeMap("attempt_id", attemptID, "session", sessRef, "delivery", nativeMap("delivery_id", deliveryID, "lease_id", leaseID, "event", nativeMap("kind", "request"))),
		"inbox_journals", stringArray(oldAttempt, attemptID),
	)
	writePrivateFile(t, filepath.Join(stateDir, "intents", oldAttempt+".json"), []byte("{}"), 0o600)
	oldLock, err := AcquireIntentLock(context.Background(), stateDir, oldAttempt, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = oldLock.Release() }()

	sPath := filepath.Join(stateDir, "s1.json")
	writePrivateFile(t, sPath, encodeFixtureJSON(t, state), 0o600)
	if _, err := cli.watchInbox(context.Background(), cfg, state, sPath); err != nil || !nativeContains(*ops, "event-renew") {
		t.Fatalf("expected old busy journal not to block active attempt renew, got err=%v ops=%v", err, *ops)
	}

	// Busy journal of the ACTIVE attempt blocks SettleInbox and Renew.
	writePrivateFile(t, filepath.Join(stateDir, "intents", attemptID+".json"), []byte("{}"), 0o600)
	activeLock, err := AcquireIntentLock(context.Background(), stateDir, attemptID, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = activeLock.Release() }()
	*ops = nil
	if _, err := cli.watchInbox(context.Background(), cfg, state, sPath); err != nil || len(*ops) != 0 {
		t.Fatalf("expected busy active journal to block settle/renew, got err=%v ops=%v", err, *ops)
	}
}

func TestWatchOpenCodeCancelPass(t *testing.T) {
	root := t.TempDir()
	procRoot := procFixtureRoot(t)
	cli, _, ops := newTestWatchCLI(t, root, procRoot)
	liveRef := writeProcessFixture(t, procRoot, processFixture{pid: 2400, parent: 1, start: 800, state: "S", comm: "opencode", exe: "/usr/bin/opencode", argv: []string{"opencode"}})
	procVal := nativeMap("pid", liveRef.PID, "start", int64(liveRef.Start), "boot", liveRef.Boot)
	stateDir := filepath.Join(root, "state")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	deliveryID := "33333333-3333-4333-8333-333333333333"
	attemptID := "44444444-4444-4444-8444-444444444444"
	leaseID := "55555555-5555-4555-8555-555555555555"

	baseCall := cli.Host.Call
	cli.Host.Call = func(ctx context.Context, cfg *value.Value, op string, body *value.Value, opts NativeCallOptions) (*value.Value, error) {
		switch op {
		case "session-inbox-control":
			*ops = append(*ops, op)
			sessRef := nativeMap("agent_id", "301e246e-a3b7-498b-b6a7-3d84e592097f", "execution_id", "da3e0447-4f10-40f7-b64d-6b66de691ef2")
			return nativeMap(
				"attempt", nativeMap(
					"attempt_id", attemptID,
					"session", sessRef,
					"turn_exclusive", true,
					"native_turn_id", "turn-1",
					"cancel", nativeMap("requested_at", "2026-11-11T18:00:00Z"),
					"delivery", nativeMap("delivery_id", deliveryID, "lease_id", leaseID, "event", nativeMap("kind", "request")),
				),
			), nil
		default:
			return baseCall(ctx, cfg, op, body, opts)
		}
	}

	cfg := nativeMap("binding", "oc-test", "harness", "opencode", "repo", "/repo", "cairn", "/bin/true", "state_dir", stateDir, "socket", filepath.Join(root, "api.sock"), "token_file", filepath.Join(root, "token"), "native_delivery", true, "opencode_cancel_enabled", true)
	sessRef := nativeMap("agent_id", "301e246e-a3b7-498b-b6a7-3d84e592097f", "execution_id", "da3e0447-4f10-40f7-b64d-6b66de691ef2")
	agentVal := nativeMap("agent_id", "301e246e-a3b7-498b-b6a7-3d84e592097f", "execution_id", "da3e0447-4f10-40f7-b64d-6b66de691ef2", "native_session_id", "11111111-1111-4111-8111-111111111111", "display_name", "agent-1268", "metadata", nativeMap("state", "busy", "delivery_mode", "existing-session", "workspace", root))
	state := nativeMap(
		"native_session_id", "11111111-1111-4111-8111-111111111111",
		"workspace", root,
		"process", procVal,
		"agent", agentVal,
		"opencode_request_endpoint", filepath.Join(root, "missing-opencode.sock"),
		"inbox_intent", nativeMap("request_id", attemptID, "session", sessRef),
		"inbox_attempt", nativeMap("attempt_id", attemptID, "session", sessRef, "turn_exclusive", true, "native_turn_id", "turn-1", "cancel", nativeMap("requested_at", "2026-11-11T18:00:00Z"), "delivery", nativeMap("delivery_id", deliveryID, "lease_id", leaseID, "event", nativeMap("kind", "request"))),
	)
	sPath := filepath.Join(stateDir, "s1.json")
	writePrivateFile(t, sPath, encodeFixtureJSON(t, state), 0o600)

	pending, err := cli.pendingCancelConfigs([]*value.Value{cfg})
	if err != nil || len(pending) != 1 {
		t.Fatalf("expected 1 pendingCancelConfig, got %d (err=%v)", len(pending), err)
	}
	var errOut bytes.Buffer
	if stillPending, err := cli.watchPendingCancels(context.Background(), pending[0], &errOut); err != nil || !stillPending {
		t.Fatalf("watchPendingCancels failed: stillPending=%v err=%v", stillPending, err)
	}
	if !nativeContains(*ops, "session-inbox-control") {
		t.Fatalf("expected session-inbox-control in watchPendingCancels, got ops=%v", *ops)
	}
	afterCancel, err := cli.read(sPath, SiteSessionRead)
	if err != nil || nativeText(afterCancel.Get("cancel_submission").Get("status")) != "refused:unavailable" {
		t.Fatalf("expected cancel_submission status refused:unavailable after missing socket submit, got %v (err=%v)", afterCancel, err)
	}
}

type stubCodexEvidence struct{ end, loc *value.Value }

func (s stubCodexEvidence) Read(_ context.Context, k EvidenceKind, _ EvidenceRequest) (*value.Value, error) {
	if k != EvidenceCodexLatest {
		return nil, &value.ProfileUnavailable{}
	}
	return nativeList(s.end, s.loc), nil
}

func TestWatchCodexErrorWakeAlgorithmAndClaudeChannelIdentity(t *testing.T) {
	root := t.TempDir()
	cli, _ := newTestHookCLI(t, root)
	cfg := nativeMap("binding", "codex-test", "harness", "codex")
	agentVal := nativeMap("agent_id", "301e246e-a3b7-498b-b6a7-3d84e592097f", "execution_id", "da3e0447-4f10-40f7-b64d-6b66de691ef2", "native_session_id", "11111111-1111-4111-8111-111111111111", "display_name", "agent-1268")
	sessRef := nativeMap("agent_id", "301e246e-a3b7-498b-b6a7-3d84e592097f", "execution_id", "da3e0447-4f10-40f7-b64d-6b66de691ef2")

	// 1. Assistant message present -> unverified (not persistent).
	endMsg := nativeMap("timestamp", "2026-11-11T18:00:00.000Z", "payload", nativeMap("turn_id", "t1", "last_agent_message", "done", "error", nativeMap("codex_error_info", "server_overloaded")))
	loc1 := nativeMap("offset", 0, "length", 10, "sha256", strings.Repeat("a", 64))
	cli.Engine = &RecoveryEngine{Host: cli.Host, Evidence: stubCodexEvidence{endMsg, loc1}}
	st1 := nativeMap("agent", agentVal)
	var errOut bytes.Buffer
	rec1, err := cli.codexErrorWake(context.Background(), cfg, st1, 1762884000, &errOut)
	if err != nil || nativeText(rec1.Get("decision")) != "unverified" {
		t.Fatalf("expected unverified when last_agent_message present, got %v (err=%v)", rec1, err)
	}

	// 2. Same error with wakes=1 and last_wake_at=ended+200 -> due = max(ended+300, last+600) = ended+800 (backoff at ended+600).
	endErr := nativeMap("timestamp", "2026-11-11T18:00:00.000Z", "payload", nativeMap("turn_id", "t2", "error", nativeMap("codex_error_info", "server_overloaded")))
	endedEpoch := float64(time.Date(2026, 11, 11, 18, 0, 0, 0, time.UTC).Unix())
	cli.Engine = &RecoveryEngine{Host: cli.Host, Evidence: stubCodexEvidence{endErr, loc1}}
	st2 := nativeMap("agent", agentVal, "codex_error_wake", nativeMap("session", sessRef, "wakes", 1, "last_wake_at", endedEpoch+200, "error", nativeMap("record", loc1)))
	rec2, err := cli.codexErrorWake(context.Background(), cfg, st2, endedEpoch+600, &errOut)
	if err != nil || nativeText(rec2.Get("decision")) != "backoff" || rec2.Get("next_eligible_at") == nil {
		t.Fatalf("expected backoff with next_eligible_at at ended+600 for wakes=1, got %v (err=%v)", rec2, err)
	}

	// 3. Unrelated later error outside [last, last+3600] resets wakes to 0 -> wake_allowed at ended2+301.
	endErr2 := nativeMap("timestamp", "2026-11-11T20:00:00.000Z", "payload", nativeMap("turn_id", "t3", "error", nativeMap("codex_error_info", "server_overloaded")))
	ended2Epoch := float64(time.Date(2026, 11, 11, 20, 0, 0, 0, time.UTC).Unix())
	loc2 := nativeMap("offset", 10, "length", 10, "sha256", strings.Repeat("b", 64))
	cli.Engine = &RecoveryEngine{Host: cli.Host, Evidence: stubCodexEvidence{endErr2, loc2}}
	st3 := nativeMap("agent", agentVal, "codex_error_wake", nativeMap("session", sessRef, "wakes", 3, "last_wake_at", endedEpoch, "delivery_id", "d1", "error", nativeMap("record", loc1)))
	rec3, err := cli.codexErrorWake(context.Background(), cfg, st3, ended2Epoch+301, &errOut)
	if err != nil || nativeText(rec3.Get("decision")) != "wake_allowed" || rec3.Get("wakes").Integer != "0" || rec3.Get("last_wake_at") != nil {
		t.Fatalf("expected chain reset to wakes=0 and wake_allowed, got %v (err=%v)", rec3, err)
	}

	// 3b. Fractional .002Z end timestamp computes exact Python UnixMicro/1e6 float (1762899899.002).
	endErr002 := nativeMap("timestamp", "2025-11-11T22:19:59.002Z", "payload", nativeMap("turn_id", "t4", "error", nativeMap("codex_error_info", "server_overloaded")))
	cli.Engine = &RecoveryEngine{Host: cli.Host, Evidence: stubCodexEvidence{endErr002, loc2}}
	st4 := nativeMap("agent", agentVal)
	rec4, err := cli.codexErrorWake(context.Background(), cfg, st4, 1762899900, &errOut)
	if err != nil || rec4.Get("next_eligible_epoch") == nil || rec4.Get("next_eligible_epoch").Number != 1762899899.002 {
		t.Fatalf("expected exact next_eligible_epoch 1762899899.002 for .002Z timestamp, got %v (err=%v)", rec4.Get("next_eligible_epoch"), err)
	}

	// 4. claudeChannelEndpoint with a live bridge accepts valid int identity and rejects float start, missing boot, and mismatched start.
	procRoot := procFixtureRoot(t)
	cli.ProcRoot = procRoot
	cli.Engine = nil
	parentRef := writeProcessFixture(t, procRoot, processFixture{pid: 4100, parent: 1, start: 13203067, comm: "claude", exe: "/usr/bin/claude", argv: []string{"claude"}})
	bridgeRef := writeProcessFixture(t, procRoot, processFixture{pid: 4101, parent: 4100, start: 13203100, comm: "cairn", exe: "/usr/bin/cairn", argv: []string{"cairn", "claude-channel"}})
	chDir := filepath.Join(root, "channels")
	if err := os.MkdirAll(chDir, 0o700); err != nil {
		t.Fatal(err)
	}
	chCfg := nativeMap("harness", "claude", "claude_channel_dir", chDir)
	proc := nativeMap("pid", parentRef.PID, "start", int64(parentRef.Start), "boot", parentRef.Boot)
	for _, tc := range []struct {
		name, parent string
		want         bool
	}{
		{"valid_int_identity", `{"pid":4100,"start":13203067,"boot":"` + parentRef.Boot + `"}`, true},
		{"float_start", `{"pid":4100,"start":13203067.0,"boot":"` + parentRef.Boot + `"}`, false},
		{"missing_boot", `{"pid":4100,"start":13203067}`, false},
		{"other_start", `{"pid":4100,"start":13203068,"boot":"` + parentRef.Boot + `"}`, false},
	} {
		body := `{"schema":"cairn.claude-channel/1","socket":"/tmp/ch.sock","process":{"pid":4101,"start":13203100,"boot":"` + bridgeRef.Boot + `"},"parent":` + tc.parent + `}`
		writePrivateFile(t, filepath.Join(chDir, "4100.json"), []byte(body), 0o600)
		ep, err := cli.claudeChannelEndpoint(chCfg, proc)
		if err != nil || (ep != nil) != tc.want {
			t.Fatalf("%s: want endpoint=%v, got endpoint=%v err=%v", tc.name, tc.want, ep != nil, err)
		}
	}
}

func TestFlushJournalStderrDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		name     string
		code     string
		exitCode int
		wantSub  string
	}{
		{name: "uncertain_pending", code: "API_UNAVAILABLE", exitCode: 7, wantSub: "API_UNAVAILABLE"},
		{name: "final_refused", code: "STALE_LEASE", exitCode: 4, wantSub: "STALE_LEASE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			goDir := filepath.Join(t.TempDir(), "state")
			attemptID := "11111111-1111-4111-8111-111111111111"
			fakeCairn := filepath.Join(t.TempDir(), "fake-cairn.sh")
			script := "#!/bin/sh\nprintf '{\"schema\":\"cairn.response/1\",\"ok\":false,\"status\":\"%s\",\"message\":\"synthetic\"}\\n'\nexit %d\n"
			writePrivateFile(t, fakeCairn, []byte(strings.Replace(strings.Replace(script, "%s", tc.code, 1), "%d", string(rune('0'+tc.exitCode)), 1)), 0o700)

			intentPath := filepath.Join(goDir, "intents", attemptID+".json")
			body := `{"schema":"cairn.inbox-intent/1","attempt_id":"` + attemptID + `","delivery_id":"22222222-2222-4222-8222-222222222222","kind":"request","session":{"agent_id":"301e246e-a3b7-498b-b6a7-3d84e592097f","execution_id":"da3e0447-4f10-40f7-b64d-6b66de691ef2"},"completion":{"kind":"complete","status":"pending","code":"` + tc.code + `","request_id":"33333333-3333-4333-8333-333333333333","argv":["` + fakeCairn + `"],"input":"ok"}}`
			writePrivateFile(t, intentPath, []byte(body), 0o600)

			var goLines []string
			adapter := &SessionJournalAdapter{
				Log: func(msg string) error {
					goLines = append(goLines, msg+"\n")
					return nil
				},
			}
			goCfg := nativeMap("binding", "b1", "state_dir", goDir)
			goState := nativeMap(
				"agent", nativeMap("agent_id", "301e246e-a3b7-498b-b6a7-3d84e592097f", "execution_id", "da3e0447-4f10-40f7-b64d-6b66de691ef2"),
				"inbox_journals", stringArray(attemptID),
			)
			if _, err := adapter.FlushInboxIntents(context.Background(), goCfg, goState, FlushAttempt); err != nil {
				t.Fatalf("go FlushInboxIntents failed: %v", err)
			}
			gotGo := strings.Join(goLines, "")
			if !strings.Contains(gotGo, tc.wantSub) || !strings.Contains(gotGo, attemptID) {
				t.Fatalf("flush_journal stderr missing expected diagnostic (%s / %s): %q", tc.wantSub, attemptID, gotGo)
			}
		})
	}
}

func TestCodexIdleWakeStaleBusyDecisionsAndObservation(t *testing.T) {
	root := t.TempDir()
	procRoot := procFixtureRoot(t)
	procRef := writeProcessFixture(t, procRoot, processFixture{
		pid: 5200, parent: 1, start: 98765, comm: "codex", exe: "/usr/bin/codex",
		argv: []string{"codex", "app-server", "--listen", "unix://" + filepath.Join(root, "q.sock")},
	})
	procVal := nativeMap("pid", procRef.PID, "start", int64(procRef.Start), "boot", procRef.Boot)
	agentVal := nativeMap(
		"agent_id", "00000000-0000-4000-8000-000000000004",
		"execution_id", "00000000-0000-4000-8000-000000000005",
		"native_session_id", "00000000-0000-7000-8000-000000000007",
		"display_name", "agent-17",
		"context_revision", 69,
		"metadata", nativeMap("harness", "codex", "state", "busy", "delivery_mode", "existing-session", "workspace", root),
	)
	sessRef := nativeMap("agent_id", "00000000-0000-4000-8000-000000000004", "execution_id", "00000000-0000-4000-8000-000000000005")
	endedEpoch := float64(time.Date(2026, 11, 6, 21, 29, 44, 0, time.UTC).Unix())
	endClean := nativeMap("timestamp", "2026-11-06T21:29:44.000Z", "payload", nativeMap("turn_id", "t-clean", "error", nil))
	loc := nativeMap("offset", 100, "length", 50, "sha256", strings.Repeat("c", 64))

	hookStatus := "untrusted"
	cli := &CLI{
		Host:     NewFileHost(FileHostOptions{}),
		ProcRoot: procRoot,
		Now:      func() time.Time { return time.Unix(int64(endedEpoch)+30, 0) },
		CodexHooksInspector: func(context.Context, *value.Value, *value.Value, *value.Value, *value.Value) (*value.Value, error) {
			if hookStatus == "untrusted" {
				return nativeMap("status", "untrusted", "missing_events", &value.Value{Kind: value.Array}, "untrusted_events", stringArray("stop"), "reason", "required Cairn lifecycle hooks untrusted or disabled for stop"), nil
			}
			return nativeMap("status", "ready", "missing_events", &value.Value{Kind: value.Array}, "untrusted_events", &value.Value{Kind: value.Array}, "reason", nil), nil
		},
	}
	cli.Engine = &RecoveryEngine{Host: cli.Host, Evidence: stubCodexEvidence{endClean, loc}}
	cfg := nativeMap("binding", "codex-demo", "harness", "codex", "native_delivery", true, "idle_wakeup", true, "state_dir", root)
	healthVal := nativeMap("session", sessRef, "native_session_id", "00000000-0000-7000-8000-000000000007", "process", procVal, "process_alive", true, "status_type", "idle", "queue_count", 0, "queued_present", nil, "observed_at_epoch", endedEpoch+25, "peer", procVal)
	st := nativeMap("agent", agentVal, "process", procVal, "workspace", root, "native_health", healthVal, "delivered_since_idle", true)

	// 1. Untrusted Stop hook blocks reconciliation and surfaces lifecycle_hooks_untrusted.
	var errOut bytes.Buffer
	recUntrusted, err := cli.codexIdleWake(context.Background(), cfg, st, endedEpoch+30, &errOut)
	if err != nil || nativeText(recUntrusted.Get("decision")) != "hooks_untrusted" {
		t.Fatalf("want hooks_untrusted, got %v err=%v", recUntrusted, err)
	}
	obsUntrusted, err := cli.deliveryObservation(cfg, st, nil, nativeMap())
	if err != nil || nativeText(obsUntrusted.Get("condition")) != "lifecycle_hooks_untrusted" {
		t.Fatalf("want lifecycle_hooks_untrusted observation, got %v err=%v", obsUntrusted, err)
	}

	// 2. Grace period (<5s after turn end) reports native_idle_stale_busy without racing Stop.
	hookStatus = "ready"
	recGrace, err := cli.codexIdleWake(context.Background(), cfg, st, endedEpoch+2, &errOut)
	if err != nil || nativeText(recGrace.Get("decision")) != "grace_period" {
		t.Fatalf("want grace_period, got %v err=%v", recGrace, err)
	}
	obsGrace, err := cli.deliveryObservation(cfg, st, nil, nativeMap())
	if err != nil || nativeText(obsGrace.Get("condition")) != "native_idle_stale_busy" {
		t.Fatalf("want native_idle_stale_busy observation, got %v err=%v", obsGrace, err)
	}

	// 3. Past grace period with ready hooks -> wake_allowed.
	recAllowed, err := cli.codexIdleWake(context.Background(), cfg, st, endedEpoch+6, &errOut)
	if err != nil || nativeText(recAllowed.Get("decision")) != "wake_allowed" || nativeText(recAllowed.Get("turn").Get("turn_id")) != "t-clean" {
		t.Fatalf("want wake_allowed with t-clean, got %v err=%v", recAllowed, err)
	}

	// 4. End-to-end prepareIdleWake: grace deferral + sendDeliveryObservation INVALID_REQUEST fallback,
	// followed by post-grace fresh re-probe, agent-context busy->idle update, and delivered_since_idle clear.
	nowSec := int64(endedEpoch) + 2
	rejectNewCond := true
	contextUpdated := false
	statePath := filepath.Join(root, "session.json")
	cli.Now = func() time.Time { return time.Unix(nowSec, 0) }
	cli.CodexInspector = func(context.Context, *value.Value, *value.Value, *value.Value, *value.Value) (*value.Value, error) {
		return nativeMap("status_type", "idle", "updated_at", int64(endedEpoch), "queue_count", 0, "queued_ids", &value.Value{Kind: value.Array}, "queued_present", nil, "peer", procVal), nil
	}
	cli.Host = NewFileHost(FileHostOptions{
		Profile: stage2ServicesProfile(),
		Call: func(_ context.Context, _ *value.Value, op string, body *value.Value, _ NativeCallOptions) (*value.Value, error) {
			switch op {
			case "session-inbox-ready":
				return nativeMap("delivery_id", "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"), nil
			case "session-delivery-observe":
				cnd := nativeText(body.Get("condition"))
				if rejectNewCond && (cnd == "native_idle_stale_busy" || cnd == "lifecycle_hooks_untrusted") {
					return nil, &CoordinationError{Code: "INVALID_REQUEST", Message: "unknown condition"}
				}
				return nativeMap("applied", true), nil
			case "agent-context":
				contextUpdated = true
				updated := nativeClone(st.Get("agent"))
				updated.Set("metadata", body.Get("metadata"))
				updated.Set("context_revision", value.IntegerText("70"))
				return updated, nil
			}
			return nativeMap(), nil
		},
	})
	cli.Engine = &RecoveryEngine{Host: cli.Host, Evidence: stubCodexEvidence{endClean, loc}}
	nativePop(st, "codex_idle_wake")
	nativePop(st, "native_health")
	// A render whose hook has not confirmed it yet (CAIRN-1153).
	st.Set(inboxRender, nativeMap("attempt_id", "a1", "delivery_id", "d1", "render_id", "r-late", "phase", "pending"))
	if err := cli.writeState(statePath, st); err != nil {
		t.Fatal(err)
	}
	cycle1 := nativeMap()
	prep1, err := cli.prepareIdleWake(context.Background(), cfg, st, statePath, cycle1, &errOut)
	if err != nil || prep1 != nil || contextUpdated {
		t.Fatalf("grace prepareIdleWake should defer without agent-context: prep=%v updated=%v err=%v", prep1, contextUpdated, err)
	}
	sentObs, _, sent, err := cli.sendDeliveryObservation(context.Background(), cfg, st, prep1, cycle1)
	if err != nil || !sent || nativeText(sentObs.Get("condition")) != "native_transport_unavailable" {
		t.Fatalf("want pre-migration fallback native_transport_unavailable, got %v sent=%v err=%v", sentObs, sent, err)
	}

	rejectNewCond = false
	nowSec = int64(endedEpoch) + 6
	cycle2 := nativeMap()
	prep2, err := cli.prepareIdleWake(context.Background(), cfg, st, statePath, cycle2, &errOut)
	if err != nil || prep2 == nil || !contextUpdated {
		t.Fatalf("post-grace prepareIdleWake should reconcile busy->idle and prepare wake: prep=%v updated=%v err=%v", prep2, contextUpdated, err)
	}
	if nativeText(st.Get("agent").Get("metadata").Get("state")) != "idle" || value.Truth(st.Get("delivered_since_idle")) {
		t.Fatalf("expected state=idle and delivered_since_idle=false, got %v", st)
	}
	// The reset drops the render marker with the latch, so the late hook's
	// confirmation cannot set the latch again.
	if st.Get(inboxRender) != nil || !value.SameText(st.Get("codex_idle_wake").Get("latch"), "cleared") {
		t.Fatalf("the watcher reset kept the render marker %v or did not record the latch %v", st.Get(inboxRender), st.Get("codex_idle_wake"))
	}
	cli.confirmRender(statePath, value.Text("r-late"), "", "written")
	if saved, err := cli.Host.Load(statePath); err != nil || value.Truth(saved.Get("delivered_since_idle")) || saved.Get(inboxRender) != nil {
		t.Fatalf("a late confirmation after the watcher reset changed state: %v %v", saved, err)
	}
}

func TestWatchOnceHealsDriftedCodexWrapper(t *testing.T) {
	root := t.TempDir()
	procRoot := procFixtureRoot(t)
	cli, _, _ := newTestWatchCLI(t, root, procRoot)
	cfgDir := filepath.Join(root, "configs")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}

	wrapper := filepath.Join(root, "bin", "codex")
	binary := filepath.Join(root, "real", "codex")
	launcher := filepath.Join(root, "bin", "cairn-codex-launch")
	if err := os.MkdirAll(filepath.Dir(wrapper), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(binary), 0o700); err != nil {
		t.Fatal(err)
	}
	sentinel := []byte("#!/bin/sh\n# untouched-real-codex\n")
	writePrivateFile(t, binary, sentinel, 0o700)
	writePrivateFile(t, launcher, []byte("#!/bin/sh\nexit 0\n"), 0o700)

	// 1. Without --codex-* flags, watch --once does not create or modify wrapper.
	var out, errOut bytes.Buffer
	code, err := cli.RunCLI(context.Background(), []string{"watch", "--config-dir", cfgDir, "--once"}, strings.NewReader(""), &out, &errOut)
	if err != nil || code != 0 {
		t.Fatalf("watch --once without codex flags failed: code=%d err=%v errOut=%q", code, err, errOut.String())
	}
	if _, statErr := os.Lstat(wrapper); !os.IsNotExist(statErr) {
		t.Fatalf("wrapper should not exist without --codex-* flags, got err=%v", statErr)
	}

	// 2. Partial --codex-* flags fail with exit 2.
	out.Reset()
	errOut.Reset()
	code, err = cli.RunCLI(context.Background(), []string{"watch", "--config-dir", cfgDir, "--once", "--codex-wrapper", wrapper}, strings.NewReader(""), &out, &errOut)
	if err != nil || code != 2 || !strings.Contains(errOut.String(), "--codex-wrapper, --codex-binary and --codex-launcher") {
		t.Fatalf("expected exit 2 for partial codex flags, got code=%d err=%v errOut=%q", code, err, errOut.String())
	}

	// 3. Symlink drift is atomically replaced with 0700 regular wrapper without touching binary.
	if err := os.Symlink(binary, wrapper); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errOut.Reset()
	code, err = cli.RunCLI(context.Background(), []string{
		"watch", "--config-dir", cfgDir, "--once",
		"--codex-wrapper", wrapper,
		"--codex-binary", binary,
		"--codex-launcher", launcher,
	}, strings.NewReader(""), &out, &errOut)
	if err != nil || code != 0 {
		t.Fatalf("watch --once with codex flags failed: code=%d err=%v errOut=%q", code, err, errOut.String())
	}
	if !strings.Contains(errOut.String(), "repaired drifted Codex wrapper") {
		t.Fatalf("expected repair log in errOut, got %q", errOut.String())
	}
	info, statErr := os.Lstat(wrapper)
	if statErr != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Mode().Perm() != 0o700 {
		t.Fatalf("expected 0700 regular wrapper, got info=%v err=%v", info, statErr)
	}
	gotBinary, readErr := os.ReadFile(binary)
	if readErr != nil || !bytes.Equal(gotBinary, sentinel) {
		t.Fatalf("binary modified during wrapper repair: err=%v", readErr)
	}

	// 4. Subsequent tick is a silent no-op.
	out.Reset()
	errOut.Reset()
	code, err = cli.RunCLI(context.Background(), []string{
		"watch", "--config-dir", cfgDir, "--once",
		"--codex-wrapper", wrapper,
		"--codex-binary", binary,
		"--codex-launcher", launcher,
	}, strings.NewReader(""), &out, &errOut)
	if err != nil || code != 0 || errOut.Len() != 0 {
		t.Fatalf("expected silent no-op on second tick, got code=%d err=%v errOut=%q", code, err, errOut.String())
	}
}

func TestWatchOnceRefusesSymlinkedCodexWrapperParent(t *testing.T) {
	root := t.TempDir()
	procRoot := procFixtureRoot(t)
	cli, _, _ := newTestWatchCLI(t, root, procRoot)
	cfgDir := filepath.Join(root, "configs")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}

	realParent := filepath.Join(root, "real_parent")
	if err := os.MkdirAll(realParent, 0o700); err != nil {
		t.Fatal(err)
	}
	symParent := filepath.Join(root, "sym_parent")
	if err := os.Symlink(realParent, symParent); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(root, "real", "codex")
	launcher := filepath.Join(root, "bin", "cairn-codex-launch")
	if err := os.MkdirAll(filepath.Dir(binary), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(launcher), 0o700); err != nil {
		t.Fatal(err)
	}
	writePrivateFile(t, binary, []byte("#!/bin/sh\nexit 0\n"), 0o700)
	writePrivateFile(t, launcher, []byte("#!/bin/sh\nexit 0\n"), 0o700)

	// Symlinked wrapper parent logs refusal to errOut, keeps watch loop alive (exit 0), and leaves real_parent untouched.
	symWrapper := filepath.Join(symParent, "codex")
	var out, errOut bytes.Buffer
	code, err := cli.RunCLI(context.Background(), []string{
		"watch", "--config-dir", cfgDir, "--once",
		"--codex-wrapper", symWrapper,
		"--codex-binary", binary,
		"--codex-launcher", launcher,
	}, strings.NewReader(""), &out, &errOut)
	if err != nil || code != 0 {
		t.Fatalf("watch --once should log error without crashing: code=%d err=%v errOut=%q", code, err, errOut.String())
	}
	if !strings.Contains(errOut.String(), "failed to repair Codex wrapper") || !strings.Contains(errOut.String(), "refusing symlink") {
		t.Fatalf("expected symlinked-parent refusal logged to errOut, got %q", errOut.String())
	}
	if entries, readErr := os.ReadDir(realParent); readErr != nil || len(entries) != 0 {
		t.Fatalf("real_parent modified through symlinked wrapper parent: entries=%v err=%v", entries, readErr)
	}
}
