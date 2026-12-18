package coordination

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/internal/injection"
	"github.com/halbritt/cairn/internal/lifecycle/value"
	"github.com/halbritt/cairn/localapi"
	"github.com/jackc/pgx/v5"
)

func TestHookEmitsDeliveryObservationPerVisiblePayload(t *testing.T) {
	root := t.TempDir()
	cli, _ := newTestHookCLI(t, root)
	stateDir := filepath.Join(root, "state")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var observations []core.DeliveryObservationRequest
	var paths []string
	var writes []core.DeliveryObservationRequest
	sock, tokPath := observeHookRequests(t, root, func(req core.DeliveryObservationRequest, path string) {
		mu.Lock()
		if req.ExpansionReason == injection.Marker {
			writes = append(writes, req)
		} else {
			paths = append(paths, path)
			observations = append(observations, req)
		}
		mu.Unlock()
	})
	cfgPath := filepath.Join(root, "agy.json")
	cfgData := fmt.Sprintf(`{"binding":"agy-one","harness":"agy","repo":"/repo","state_dir":%q,"cairn":"/bin/true","socket":%q,"token_file":%q,"native_delivery":true,"compact_inbox_version":1}`, stateDir, sock, tokPath)
	if err := os.WriteFile(cfgPath, []byte(cfgData), 0o600); err != nil {
		t.Fatal(err)
	}
	cli.Host.OwnerProcess = func(_, _ *value.Value) (*value.Value, error) {
		return nativeMap("pid", 4321, "start", 9876, "state", "S", "parent", 1, "boot", "boot-1"), nil
	}

	agentID := "767f45f2-9a3e-4171-833d-34c44100d60b"
	execID := "9d124ee1-bde5-418b-a05e-6fe03f25c772"
	nativeID := "87122e6e-dcaf-45e1-98c4-ec0fd318b5a0"
	deliveryID := "55555555-5555-4555-8555-555555555555"
	leaseID := "66666666-6666-4666-8666-666666666666"
	recordID := "77777777-4777-4777-8777-777777777777"

	rev := int64(1)
	agentVal := func(st string, r int64) *value.Value {
		return nativeMap(
			"agent_id", agentID, "execution_id", execID, "display_name", "agent-2228",
			"inbox", "agent/"+agentID, "native_session_id", nativeID, "context_revision", nativeInt64(r),
			"metadata", nativeMap("harness", "agy", "project", filepath.Base(root), "workspace", root, "delivery_mode", "existing-session", "state", st),
		)
	}
	currentAgent := agentVal("busy", rev)
	pending := 0
	cli.Host.Call = func(_ context.Context, _ *value.Value, op string, body *value.Value, _ NativeCallOptions) (*value.Value, error) {
		switch op {
		case "agent-register":
			currentAgent = agentVal("busy", rev)
			return currentAgent, nil
		case "agent-heartbeat":
			return currentAgent, nil
		case "agent-context":
			rev++
			currentAgent = agentVal(nativeText(body.Get("metadata").Get("state")), rev)
			return currentAgent, nil
		case "session-inbox-claim":
			if pending == 0 {
				return nativeMap("attempt", nil), nil
			}
			pending--
			return nativeMap("attempt", nativeMap(
				"attempt_id", body.Get("request_id"),
				"session", nativeMap("agent_id", agentID, "execution_id", execID),
				"delivery", nativeMap("delivery_id", deliveryID, "lease_id", leaseID, "state", "leased",
					"event", nativeMap("event_id", deliveryID, "kind", "request", "from", "agent/sender", "ref", nativeMap("record_id", recordID, "version", 1))),
			)), nil
		case "session-inbox-pending":
			return nativeMap("requests", pending, "notices", 0, "responses", 0, "latest_position", 1, "truncated", false), nil
		case "event-renew":
			return nativeMap("delivery_id", deliveryID, "lease_id", leaseID, "state", "leased",
				"event", nativeMap("event_id", deliveryID, "kind", "request", "from", "agent/sender", "ref", nativeMap("record_id", recordID, "version", 1))), nil
		case "session-inbox-reconcile":
			if value.SameText(body.Get("reason"), "delivery_completed") {
				return nil, &CoordinationError{Code: "DELIVERY_ACTIVE", Message: "delivery is still active"}
			}
			return nativeMap("released", true), nil
		default:
			t.Fatalf("unexpected call op: %s", op)
			return nil, nil
		}
	}

	runHook := func(cfg string, evName string, payload string) map[string]any {
		var out, errOut bytes.Buffer
		code, err := cli.RunCLI(context.Background(), []string{"hook", "--config", cfg, "--event", evName}, strings.NewReader(payload), &out, &errOut)
		if err != nil || code != 0 {
			t.Fatalf("%s failed: code=%d err=%v stderr=%q", evName, code, err, errOut.String())
		}
		var parsed map[string]any
		if err := json.Unmarshal(out.Bytes(), &parsed); err != nil {
			t.Fatalf("invalid json: %v", err)
		}
		return parsed
	}

	// 1. A banner is model text but carries no inbox delivery.
	banner := runHook(cfgPath, "PreInvocation", fmt.Sprintf(`{"conversationId":%q,"workspacePaths":[%q],"modelName":"m"}`, nativeID, root))
	steps := banner["injectSteps"].([]any)
	text := steps[0].(map[string]any)["ephemeralMessage"].(string)
	mu.Lock()
	if len(writes) != 1 || writes[0].HookEvent != "coordination" || writes[0].NativeSessionID != nativeID || writes[0].InjectedBytes == nil || int(*writes[0].InjectedBytes) != len(text) || writes[0].DeliveryID != "" {
		mu.Unlock()
		t.Fatalf("missing or inaccurate banner count: %+v", writes)
	}
	if len(observations) != 0 {
		mu.Unlock()
		t.Fatalf("expected 0 observations without inbox delivery, got %+v", observations)
	}
	mu.Unlock()

	// 2. Stop with fullyIdle=true delivers request in reason and emits delivery-observation with exact bytes.
	pending = 1
	stopRes := runHook(cfgPath, "Stop", fmt.Sprintf(`{"conversationId":%q,"workspacePaths":[%q],"modelName":"m","fullyIdle":true}`, nativeID, root))
	reasonText := fmt.Sprint(stopRes["reason"])
	mu.Lock()
	if len(observations) != 1 || paths[0] != "/v1/delivery-observation" {
		mu.Unlock()
		t.Fatalf("expected 1 delivery-observation on /v1/delivery-observation, got %d paths=%v", len(observations), paths)
	}
	got := observations[0]
	if len(writes) != 2 || writes[1].HookEvent != "stop" || writes[1].InjectedBytes == nil || int(*writes[1].InjectedBytes) != len(reasonText) {
		mu.Unlock()
		t.Fatalf("missing or inaccurate Stop count: %+v", writes)
	}
	mu.Unlock()
	if got.Repo != "/repo" || got.Harness != "agy" || got.HookEvent != "Stop" || got.Disposition != "compact" ||
		got.DeliveryID != deliveryID || got.AttemptID == "" || got.NativeSessionID != nativeID ||
		got.InjectedBytes == nil || int(*got.InjectedBytes) != len(reasonText) ||
		got.InjectedUnit != "utf8_bytes" || got.InjectedTokenizer != "utf8_byte_len" {
		t.Fatalf("unexpected delivery-observation payload: %+v (want len=%d)", got, len(reasonText))
	}

	// 3. Explicit delivery_observations=false suppresses emission even when inbox is rendered.
	cfgOffPath := filepath.Join(root, "agy-off.json")
	cfgOffData := fmt.Sprintf(`{"binding":"agy-one","harness":"agy","repo":"/repo","state_dir":%q,"cairn":"/bin/true","socket":%q,"token_file":%q,"native_delivery":true,"delivery_observations":false}`, stateDir, sock, tokPath)
	if err := os.WriteFile(cfgOffPath, []byte(cfgOffData), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = runHook(cfgOffPath, "PreInvocation", fmt.Sprintf(`{"conversationId":%q,"workspacePaths":[%q],"modelName":"m"}`, nativeID, root))
	mu.Lock()
	countAfter := len(observations) + len(writes)
	mu.Unlock()
	if countAfter != 3 {
		t.Fatalf("expected delivery_observations=false to suppress emission, got %d", countAfter)
	}
}

func TestDeliveryObservationRetryAcrossClockReadingsAndFailureObservability(t *testing.T) {
	root := t.TempDir()
	cli, _ := newTestHookCLI(t, root)
	clockTime := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	cli.Now = func() time.Time { return clockTime }

	stateDir := filepath.Join(root, "state")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(root, "api.sock")
	tokPath := filepath.Join(root, "token")
	if err := os.WriteFile(tokPath, []byte("secret-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := nativeMap("binding", "agy-one", "harness", "agy", "repo", "/repo", "state_dir", stateDir, "socket", sock, "token_file", tokPath, "compact_inbox_version", 1)
	attempt1 := nativeMap("attempt_id", "aaaaaaaa-1111-4111-8111-111111111111", "delivery", nativeMap("delivery_id", "bbbbbbbb-1111-4111-8111-111111111111"))
	attempt2 := nativeMap("attempt_id", "aaaaaaaa-1111-4111-8111-111111111111", "delivery", nativeMap("delivery_id", "bbbbbbbb-2222-4222-8222-222222222222"))
	st := nativeMap("agent", nativeMap("native_session_id", "conv-1"))

	reqA, ok := cli.buildDeliveryObservationRequest(cfg, st, attempt1, "Stop", "", "", "payload-alpha")
	if !ok || reqA.ClientGeneratedAt != nil {
		t.Fatalf("expected deterministic request with omitted ClientGeneratedAt, got ok=%v req=%+v", ok, reqA)
	}
	clockTime = clockTime.Add(2 * time.Hour)
	reqB, ok := cli.buildDeliveryObservationRequest(cfg, st, attempt1, "Stop", "", "", "payload-alpha")
	if !ok {
		t.Fatal("expected buildDeliveryObservationRequest on retry to succeed")
	}
	bytesA, _ := json.Marshal(reqA)
	bytesB, _ := json.Marshal(reqB)
	if reqA.RequestID != reqB.RequestID || !bytes.Equal(bytesA, bytesB) {
		t.Fatalf("expected identical request across clock readings:\n  A=%s\n  B=%s", bytesA, bytesB)
	}

	reqDiffDelivery, _ := cli.buildDeliveryObservationRequest(cfg, st, attempt2, "Stop", "", "", "payload-alpha")
	reqDiffEvent, _ := cli.buildDeliveryObservationRequest(cfg, st, attempt1, "PreInvocation", "", "", "payload-alpha")
	reqCompactAdv, _ := cli.buildDeliveryObservationRequest(cfg, st, attempt2, "CompactAdvance", "", "compact_advance", "payload-alpha")
	if reqDiffDelivery.RequestID == reqA.RequestID || reqDiffEvent.RequestID == reqA.RequestID || reqCompactAdv.RequestID == reqDiffDelivery.RequestID {
		t.Fatalf("distinct visible deliveries collided on request_id: A=%s diffDeliv=%s diffEv=%s compact=%s", reqA.RequestID, reqDiffDelivery.RequestID, reqDiffEvent.RequestID, reqCompactAdv.RequestID)
	}

	// Broken API endpoint (HTTP 500) must emit diagnostic to errOut without breaking HookCommand inbox delivery.
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"schema":"cairn.response/1","ok":false,"status":"INTERNAL","message":"boom"}`))
	})}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	cfgPath := filepath.Join(root, "agy.json")
	cfgData := fmt.Sprintf(`{"binding":"agy-one","harness":"agy","repo":"/repo","state_dir":%q,"cairn":"/bin/true","socket":%q,"token_file":%q,"native_delivery":true,"compact_inbox_version":1}`, stateDir, sock, tokPath)
	if err := os.WriteFile(cfgPath, []byte(cfgData), 0o600); err != nil {
		t.Fatal(err)
	}
	cli.Host.OwnerProcess = func(_, _ *value.Value) (*value.Value, error) {
		return nativeMap("pid", 4321, "start", 9876, "state", "S", "parent", 1, "boot", "boot-1"), nil
	}
	agentID, execID, nativeID := "767f45f2-9a3e-4171-833d-34c44100d60b", "9d124ee1-bde5-418b-a05e-6fe03f25c772", "87122e6e-dcaf-45e1-98c4-ec0fd318b5a0"
	deliveryID, leaseID, recordID := "55555555-5555-4555-8555-555555555555", "66666666-6666-4666-8666-666666666666", "77777777-4777-4777-8777-777777777777"
	rev := int64(1)
	agentVal := func(st string, r int64) *value.Value {
		return nativeMap("agent_id", agentID, "execution_id", execID, "display_name", "agent-2228", "inbox", "agent/"+agentID, "native_session_id", nativeID, "context_revision", nativeInt64(r), "metadata", nativeMap("harness", "agy", "project", "p", "workspace", root, "delivery_mode", "existing-session", "state", st))
	}
	currentAgent := agentVal("busy", rev)
	pending := 0
	cli.Host.Call = func(_ context.Context, _ *value.Value, op string, body *value.Value, _ NativeCallOptions) (*value.Value, error) {
		switch op {
		case "agent-register":
			currentAgent = agentVal("busy", rev)
			return currentAgent, nil
		case "agent-heartbeat":
			return currentAgent, nil
		case "agent-context":
			rev++
			currentAgent = agentVal(nativeText(body.Get("metadata").Get("state")), rev)
			return currentAgent, nil
		case "session-inbox-claim":
			if pending == 0 {
				return nativeMap("attempt", nil), nil
			}
			pending--
			return nativeMap("attempt", nativeMap("attempt_id", body.Get("request_id"), "session", nativeMap("agent_id", agentID, "execution_id", execID), "delivery", nativeMap("delivery_id", deliveryID, "lease_id", leaseID, "state", "leased", "event", nativeMap("event_id", deliveryID, "kind", "request", "from", "agent/sender", "ref", nativeMap("record_id", recordID, "version", 1))))), nil
		case "session-inbox-pending":
			return nativeMap("requests", pending, "notices", 0, "responses", 0, "latest_position", 1, "truncated", false), nil
		case "event-renew":
			return nativeMap("delivery_id", deliveryID, "lease_id", leaseID, "state", "leased", "event", nativeMap("event_id", deliveryID, "kind", "request", "from", "agent/sender", "ref", nativeMap("record_id", recordID, "version", 1))), nil
		case "session-inbox-reconcile":
			if value.SameText(body.Get("reason"), "delivery_completed") {
				return nil, &CoordinationError{Code: "DELIVERY_ACTIVE", Message: "delivery is still active"}
			}
			return nativeMap("released", true), nil
		default:
			return nil, fmt.Errorf("unexpected op %s", op)
		}
	}
	var out, errOut bytes.Buffer
	_, _ = cli.RunCLI(context.Background(), []string{"hook", "--config", cfgPath, "--event", "PreInvocation"}, strings.NewReader(fmt.Sprintf(`{"conversationId":%q,"workspacePaths":[%q],"modelName":"m"}`, nativeID, root)), &out, &errOut)
	out.Reset()
	errOut.Reset()
	pending = 1
	code, err := cli.RunCLI(context.Background(), []string{"hook", "--config", cfgPath, "--event", "Stop"}, strings.NewReader(fmt.Sprintf(`{"conversationId":%q,"workspacePaths":[%q],"modelName":"m","fullyIdle":true}`, nativeID, root)), &out, &errOut)
	if err != nil || code != 0 || !strings.Contains(out.String(), `"continue"`) || !strings.Contains(out.String(), `"reason"`) || !strings.Contains(out.String(), "agent/sender") {
		t.Fatalf("expected hook inbox delivery to succeed despite metering failure: code=%d err=%v out=%q stderr=%q", code, err, out.String(), errOut.String())
	}
	if !strings.Contains(errOut.String(), "phase=delivery_observation") || !strings.Contains(errOut.String(), "INTERNAL: boom") {
		t.Fatalf("expected observable metering diagnostic in errOut, got %q", errOut.String())
	}
}

func TestDeliveryMeterDisposableStoreReplayAndDistinctAccounting(t *testing.T) {
	dsn := os.Getenv("CAIRN_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("run make test-integration")
	}
	ctx := context.Background()
	admin, err := core.Open(ctx, dsn, core.Channel{Principal: "delivery-meter-test", Operator: true})
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	if err = admin.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	repo := "delivery-meter/" + uuid.NewString()
	tok := "meter-secret-token"
	digest := sha256.Sum256([]byte(tok))
	tokPath := filepath.Join(root, "token")
	if err := os.WriteFile(tokPath, []byte(tok), 0o600); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(root, "api.sock")
	server, err := localapi.New(ctx, dsn, []localapi.Identity{{
		TokenSHA256: hex.EncodeToString(digest[:]),
		Principal:   "agent:delivery-meter-test",
		Repo:        repo,
		Role:        "agent",
		Destination: "hosted",
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	httpSrv := &http.Server{Handler: server}
	go func() { _ = httpSrv.Serve(ln) }()
	defer httpSrv.Close()

	cli, _ := newTestHookCLI(t, root)
	clockTime := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	cli.Now = func() time.Time { return clockTime }
	cfg := nativeMap("binding", "agy-one", "harness", "agy", "repo", repo, "state_dir", filepath.Join(root, "state"), "socket", sock, "token_file", tokPath, "compact_inbox_version", 1)
	attempt1 := nativeMap("attempt_id", uuid.NewString(), "delivery", nativeMap("delivery_id", uuid.NewString()))
	attempt2 := nativeMap("attempt_id", uuid.NewString(), "delivery", nativeMap("delivery_id", uuid.NewString()))
	st := nativeMap("agent", nativeMap("native_session_id", "conv-pg-1"))

	// 1. Same logical delivery retried at another wall clock replays cleanly and inserts one row.
	var errOut bytes.Buffer
	cli.queueDeliveryObservationReport(nil, ctx, cfg, st, attempt1, "Stop", "", "", "visible-request-1", &errOut)
	clockTime = clockTime.Add(90 * time.Minute)
	cli.queueDeliveryObservationReport(nil, ctx, cfg, st, attempt1, "Stop", "", "", "visible-request-1", &errOut)
	if errOut.Len() != 0 {
		t.Fatalf("expected clean replay across clock shift without metering error, got %q", errOut.String())
	}

	// 2. Distinct visible deliveries record separate accepted rows.
	cli.queueDeliveryObservationReport(nil, ctx, cfg, st, attempt2, "CompactAdvance", "", "compact_advance", "visible-notice-2-longer", &errOut)
	if errOut.Len() != 0 {
		t.Fatalf("expected distinct delivery metering to succeed, got %q", errOut.String())
	}

	// 3. Deliberate RequestID collision with altered payload preserves store IDEMPOTENCY_CONFLICT check & surfaces diagnostic.
	badReq, _ := cli.buildDeliveryObservationRequest(cfg, st, attempt1, "Stop", "", "", "visible-request-1")
	driftedBytes := int64(999)
	badReq.InjectedBytes = &driftedBytes
	if err := cli.emitDeliveryObservation(ctx, cfg, badReq); err == nil {
		t.Fatal("expected IDEMPOTENCY_CONFLICT from real store on altered RequestID payload")
	} else {
		reportDeliveryMeterError(&errOut, err)
	}
	if !strings.Contains(errOut.String(), "IDEMPOTENCY_CONFLICT") {
		t.Fatalf("expected observable IDEMPOTENCY_CONFLICT diagnostic, got %q", errOut.String())
	}

	// 4. Verify CompactCommand survives missing socket failure while logging metering diagnostic to stderr.
	f := stage2Compact(t)
	missingSock := filepath.Join(root, "missing.sock")
	f.config.Set("socket", value.Text(missingSock))
	f.config.Set("token_file", value.Text(tokPath))
	stage2WriteValue(t, f.p, filepath.Join(f.root, "bindings", "fixture.json"), f.config)
	f.save(t)
	nextAttempt := nativeClone(f.state.Get("inbox_attempt"))
	nextAttempt.Set("attempt_id", value.Text(stage2Execution))
	nextAttempt.Set("batch_root", value.Text(stage2Attempt))
	nextAttempt.Set("batch_index", value.IntegerText("2"))
	nextAttempt.Set("batch_limit", value.IntegerText("3"))
	f.c.Host.Call = func(_ context.Context, _ *value.Value, op string, _ *value.Value, _ NativeCallOptions) (*value.Value, error) {
		if op != "session-inbox-advance" {
			t.Fatalf("unexpected op %s", op)
		}
		return nativeMap("attempt", nextAttempt, "remainder", "none"), nil
	}
	f.c.NextContext = func(_ context.Context, _ *value.Value, _ *value.Value, _ string, _ *value.Value) (*value.Value, error) {
		return value.Text("compact advance text"), nil
	}
	code, res, advErr := stage2CLIResult(t, f.c, "inbox", "compact", "advance", "abcdef0123456789")
	if code != 0 || !exactTrue(res.Get("ok")) || !strings.Contains(advErr, "phase=delivery_observation") {
		t.Fatalf("expected compact advance to succeed with observable metering failure, code=%d res=%v stderr=%q", code, res, advErr)
	}

	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	rows, err := conn.Query(ctx, `SELECT hook_event,delivery_id::text,injected_bytes,expansion_reason,client_generated_at FROM cairn.delivery_observation WHERE repo=$1 ORDER BY sequence`, repo)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	type obsRow struct {
		ev, deliv string
		bytes     int64
		reason    *string
		ts        *time.Time
	}
	var got []obsRow
	for rows.Next() {
		var r obsRow
		if err := rows.Scan(&r.ev, &r.deliv, &r.bytes, &r.reason, &r.ts); err != nil {
			t.Fatal(err)
		}
		got = append(got, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ev != "Stop" || got[0].bytes != int64(len("visible-request-1")) || got[0].ts != nil ||
		got[1].ev != "CompactAdvance" || got[1].bytes != int64(len("visible-notice-2-longer")) || got[1].reason == nil || *got[1].reason != "compact_advance" {
		t.Fatalf("unexpected accepted delivery_observation rows: %+v", got)
	}
}

func observeHookRequests(t *testing.T, root string, record func(core.DeliveryObservationRequest, string)) (string, string) {
	t.Helper()
	sock := filepath.Join(root, "api.sock")
	tokPath := filepath.Join(root, "token")
	if err := os.WriteFile(tokPath, []byte("secret-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req core.DeliveryObservationRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err == nil {
			record(req, r.URL.Path)
		}
		w.WriteHeader(200)
		_, _ = w.Write([]byte(`{"schema":"cairn.response/1","ok":true,"status":"OK","data":{"observation_id":"obs-1"}}`))
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	return sock, tokPath
}
