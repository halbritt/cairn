package coordination

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/halbritt/cairn/internal/lifecycle/value"
)

func TestWatchNativeUnavailableThenRecovers(t *testing.T) {
	for _, harness := range []string{"codex", "hermes"} {
		t.Run(harness, func(t *testing.T) {
			f := newRetainedWakeFixture(t, harness)
			var recovered atomic.Bool
			var submissions atomic.Int32
			var starts atomic.Int32
			argv := []string{"hermes"}
			if harness == "codex" {
				argv = []string{"codex", "app-server", "--listen", "unix://" + filepath.Join(f.root, "s")}
			} else {
				f.serveAt(t, filepath.Join("/tmp", fmt.Sprintf("cairn-hermes-%d.sock", f.peer.PID)), func(conn net.Conn) error {
					return serveHermesUnavailableFixture(conn, retainedNativeID, &submissions, func() string {
						if recovered.Load() {
							return "started"
						}
						return "mismatch"
					})
				})
			}
			writeProcessFixture(t, f.procRoot, processFixture{
				pid: f.peer.PID, parent: 1, start: f.peer.Start, comm: harness, exe: "/usr/bin/" + harness, argv: argv,
			})
			f.seed(t, f.peer)

			// An admission failure and its marker release have already happened
			// when the first attempt to publish diagnostics fails.
			failReport := true
			call := f.cli.Host.Call
			f.cli.Host.Call = func(ctx context.Context, cfg *value.Value, op string, body *value.Value, opts NativeCallOptions) (*value.Value, error) {
				result, err := call(ctx, cfg, op, body, opts)
				if failReport && op == "session-delivery-observe" {
					return nil, nativeRefusal("API_UNAVAILABLE", "fixture reporter unavailable")
				}
				return result, err
			}
			state := unavailableWakeCycle(t, f, time.Minute, "")
			f.requireObservation(t, "native_transport_unavailable", "")
			if value.Truth(state.Get("idle_wake")) || value.Truth(state.Get("delivery_observation")) {
				t.Fatalf("failed diagnostic altered eligibility or cached a receipt: %v", state)
			}
			failReport = false
			state = unavailableWakeCycle(t, f, time.Minute, "")
			f.requireObservation(t, "native_transport_unavailable", "")
			if value.Truth(state.Get("idle_wake")) {
				t.Fatalf("definitive failure retained a fresh marker: %v", state)
			}
			unavailableWakeCycle(t, f, 5*time.Second, "")
			if len(f.observations) != 0 {
				t.Fatalf("repeated refusal cycled the observation: %v", f.observations)
			}

			if harness == "codex" {
				f.serve(t, func(conn net.Conn) error {
					return serveRetainedCodex(conn, func(req retainedCodexRequest) (any, error) {
						switch req.Method {
						case "initialize":
							return map[string]any{"userAgent": "fixture"}, nil
						case "thread/loaded/list":
							return map[string]any{"data": []string{retainedNativeID}}, nil
						case "thread/queue/add":
							if req.Params.ThreadID != retainedNativeID || req.Params.ClientID != stage2Delivery {
								return nil, fmt.Errorf("unexpected queue add identity: %+v", req.Params)
							}
							submissions.Add(1)
							return map[string]any{"queuedSubmission": map[string]any{"id": "recovered-item", "clientUserMessageId": req.Params.ClientID}}, nil
						case "thread/queue/start":
							if req.Params.ThreadID != retainedNativeID || req.Params.QueuedID != "recovered-item" {
								return nil, fmt.Errorf("unexpected queue start identity: %+v", req.Params)
							}
							starts.Add(1)
							return map[string]any{"turn": map[string]any{"id": "recovered-turn"}}, nil
						}
						return nil, fmt.Errorf("unexpected Codex method %q", req.Method)
					})
				})
			}
			recovered.Store(true)
			started := unavailableWakeCycle(t, f, 5*time.Second, "").Get("idle_wake")
			f.requireObservation(t, "automatic_available", "")
			if !value.SameText(started.Get("status"), "submitted") || !value.SameText(started.Get("delivery_id"), stage2Delivery) {
				t.Fatalf("recovered transport failed to keep the exact wake: %v", started)
			}
			if next := unavailableWakeCycle(t, f, time.Minute, "").Get("idle_wake"); !nativeEqual(next, started) {
				t.Fatalf("successful submission changed on the next poll: %v", next)
			}
			f.requireObservation(t, "wake_retained", "submitted")
			wantCalls, wantStarts := int32(4), int32(0)
			if harness == "codex" {
				wantCalls, wantStarts = 1, 1
			}
			if submissions.Load() != wantCalls || starts.Load() != wantStarts {
				t.Fatalf("expected %d submissions and %d starts, got %d and %d", wantCalls, wantStarts, submissions.Load(), starts.Load())
			}
		})
	}
}

func TestWatchNativeUncertainSubmissionDoesNotResend(t *testing.T) {
	for _, mode := range []string{"hermes_lost", "hermes_busy_null_id", "codex_lost"} {
		t.Run(mode, func(t *testing.T) {
			harness := "hermes"
			if mode == "codex_lost" {
				harness = "codex"
			}
			f := newRetainedWakeFixture(t, harness)
			var submissions atomic.Int32
			argv := []string{"hermes"}
			if harness == "hermes" {
				f.serveAt(t, filepath.Join("/tmp", fmt.Sprintf("cairn-hermes-%d.sock", f.peer.PID)), func(conn net.Conn) error {
					return serveHermesUnavailableFixture(conn, retainedNativeID, &submissions, func() string { return mode })
				})
			} else {
				lostResponse := errors.New("fixture lost response")
				socket := f.serve(t, func(conn net.Conn) error {
					err := serveRetainedCodex(conn, func(req retainedCodexRequest) (any, error) {
						switch req.Method {
						case "initialize":
							return map[string]any{"userAgent": "fixture"}, nil
						case "thread/loaded/list":
							return map[string]any{"data": []string{retainedNativeID}}, nil
						case "thread/queue/add":
							submissions.Add(1)
							return nil, lostResponse
						}
						return nil, fmt.Errorf("unexpected Codex method %q", req.Method)
					})
					if errors.Is(err, lostResponse) {
						return nil
					}
					return err
				})
				argv = []string{"codex", "app-server", "--listen", "unix://" + socket}
			}
			writeProcessFixture(t, f.procRoot, processFixture{
				pid: f.peer.PID, parent: 1, start: f.peer.Start, comm: harness, exe: "/usr/bin/" + harness, argv: argv,
			})
			f.seed(t, f.peer)
			retained := unavailableWakeCycle(t, f, time.Minute, "WAKE_UNCERTAIN").Get("idle_wake")
			f.requireObservation(t, "wake_retained", "uncertain")
			if !value.SameText(retained.Get("status"), "uncertain") || !value.SameText(retained.Get("delivery_id"), stage2Delivery) {
				t.Fatalf("ambiguous result lost the matching marker: %v", retained)
			}
			for range 3 {
				if marker := unavailableWakeCycle(t, f, time.Minute, "").Get("idle_wake"); !nativeEqual(marker, retained) {
					t.Fatalf("ambiguous submission marker changed: %v", marker)
				}
				f.requireObservation(t, "wake_retained", "uncertain")
			}
			if submissions.Load() != 1 {
				t.Fatalf("ambiguous submission was resent: %d calls", submissions.Load())
			}
		})
	}
}

func TestWatchUnavailableResultCannotReplaceChangedState(t *testing.T) {
	for _, race := range []string{"callback", "held", "process", "execution", "marker", "retired", "lock"} {
		t.Run(race, func(t *testing.T) {
			f := newRetainedWakeFixture(t, "codex")
			f.seed(t, f.peer)
			state, err := f.cli.read(f.path, SiteSessionRead)
			if err != nil {
				t.Fatal(err)
			}
			marker := nativeMap("session", f.session, "transport", "codex-queue", "status", "uncertain",
				"delivery_id", stage2Delivery, "request_id", stage2Attempt)
			prepared := nativeMap("wake", marker, "process", state.Get("process"))
			state.Set("idle_wake", nativeClone(marker))
			switch race {
			case "callback":
				nativePop(state, "idle_wake")
			case "held":
				state.Set("inbox_attempt", nativeMap("delivery", nativeMap("delivery_id", stage2Delivery)))
			case "process":
				state.Get("process").Set("start", nativeInt64(int64(f.peer.Start)+1))
			case "execution":
				state.Get("agent").Set("execution_id", value.Text(stage2Attempt))
			case "marker":
				state.Get("idle_wake").Set("request_id", value.Text(stage2Agent))
			case "retired":
				state.Set("retired", value.Boolean(true))
			}
			// The prepared process is the original snapshot even if the saved one changed.
			prepared.Set("process", retainedProcess(f.peer))
			if err := f.cli.writeState(f.path, state); err != nil {
				t.Fatal(err)
			}
			if race == "lock" {
				held, err := f.cli.lockState(f.path)
				if err != nil {
					t.Fatal(err)
				}
				defer held.Close()
			}
			err = f.cli.recordSubmittedIdleWake(f.ctx, f.config, f.path, prepared, marker, nativeMap("unavailable", true), io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			after, err := f.cli.read(f.path, SiteSessionRead)
			if err != nil || !nativeEqual(after, state) || len(f.observations) != 0 {
				t.Fatalf("late refusal changed state or reported against it: state=%v calls=%v err=%v", after, f.observations, err)
			}
		})
	}
}

func TestWatchUnavailableCodexStartKeepsQueuedSubmission(t *testing.T) {
	f := newRetainedWakeFixture(t, "codex")
	socket := filepath.Join(f.root, "missing-socket")
	writeProcessFixture(t, f.procRoot, processFixture{
		pid: f.peer.PID, parent: 1, start: f.peer.Start, comm: "codex", exe: "/usr/bin/codex",
		argv: []string{"codex", "app-server", "--listen", "unix://" + socket},
	})
	f.seed(t, f.peer)
	state, err := f.cli.read(f.path, SiteSessionRead)
	if err != nil {
		t.Fatal(err)
	}
	state.Set("idle_wake", nativeMap("session", f.session, "transport", "codex-queue", "status", "queued",
		"delivery_id", stage2Delivery, "request_id", stage2Attempt, "native_id", retainedNativeID,
		"queued_submission_id", "retained-codex-submission", "endpoint", socket))
	if err := f.cli.writeState(f.path, state); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		marker := unavailableWakeCycle(t, f, time.Minute, "").Get("idle_wake")
		f.requireObservation(t, "wake_retained", "queued")
		if !value.SameText(marker.Get("status"), "queued") || !value.SameText(marker.Get("queued_submission_id"), "retained-codex-submission") ||
			!value.SameText(marker.Get("last_start"), "unavailable") || !value.SameText(marker.Get("request_id"), stage2Attempt) {
			t.Fatalf("unavailable start discarded prior queue admission: %v", marker)
		}
	}
}

func TestWatchNativeReportDoesNotHoldOrOverwriteSession(t *testing.T) {
	f := newRetainedWakeFixture(t, "codex")
	f.seed(t, f.peer)
	state, err := f.cli.read(f.path, SiteSessionRead)
	if err != nil {
		t.Fatal(err)
	}
	marker := nativeMap("session", f.session, "transport", "codex-queue", "status", "uncertain",
		"delivery_id", stage2Delivery, "request_id", stage2Attempt)
	state.Set("idle_wake", marker)
	if err := f.cli.writeState(f.path, state); err != nil {
		t.Fatal(err)
	}
	held := nativeMap("delivery", nativeMap("delivery_id", stage2Delivery))
	newObservation := nativeMap("value", nativeMap("condition", "busy"), "sent_at", 42)
	call := f.cli.Host.Call
	f.cli.Host.Call = func(ctx context.Context, cfg *value.Value, op string, body *value.Value, opts NativeCallOptions) (*value.Value, error) {
		lease, err := f.cli.lockState(f.path)
		if err != nil {
			t.Fatalf("report blocked a concurrent hook from taking the lock: %v", err)
		}
		defer lease.Close()
		current, err := f.cli.read(f.path, SiteSessionRead)
		if err != nil || value.Truth(current.Get("idle_wake")) {
			t.Fatalf("report preceded the durable marker release: %v %v", current, err)
		}
		current.Set("inbox_attempt", held)
		current.Set("delivery_observation", newObservation)
		if err := f.cli.writeState(f.path, current); err != nil {
			t.Fatal(err)
		}
		return call(ctx, cfg, op, body, opts)
	}
	prepared := nativeMap("wake", marker, "process", state.Get("process"))
	if err := f.cli.recordSubmittedIdleWake(f.ctx, f.config, f.path, prepared, marker, nativeMap("unavailable", true), io.Discard); err != nil {
		t.Fatal(err)
	}
	f.requireObservation(t, "native_transport_unavailable", "")
	current, err := f.cli.read(f.path, SiteSessionRead)
	if err != nil || !nativeEqual(current.Get("delivery_observation"), newObservation) || !nativeEqual(current.Get("inbox_attempt"), held) {
		t.Fatalf("late diagnostic cache overwrote a concurrent callback: %v %v", current, err)
	}
}

func unavailableWakeCycle(t *testing.T, f *retainedWakeFixture, elapsed time.Duration, wantCode string) *value.Value {
	t.Helper()
	f.observations = nil
	f.now = f.now.Add(elapsed)
	ctx, cancel := context.WithTimeout(f.ctx, 5*time.Second)
	defer cancel()
	err := f.cli.watchSessionOnce(ctx, f.config, f.path, io.Discard)
	if nativeCode(err) != wantCode || (wantCode == "" && err != nil) {
		t.Fatalf("watch cycle got %v, want code %q", err, wantCode)
	}
	state, err := f.cli.read(f.path, SiteSessionRead)
	if err != nil || nativeWakeHasCustody(state) {
		t.Fatalf("watch changed custody or lost state: %v %v", state, err)
	}
	return state
}

func serveHermesUnavailableFixture(conn net.Conn, nativeID string, submissions *atomic.Int32, mode func() string) error {
	var req struct {
		ID     int            `json:"id"`
		Method string         `json:"method"`
		Params map[string]any `json:"params"`
	}
	if err := json.NewDecoder(conn).Decode(&req); err != nil {
		return err
	}
	if req.Method != "session/queue_message" || req.Params["session_id"] != nativeID ||
		req.Params["delivery_id"] != stage2Delivery || req.Params["client_id"] != stage2Delivery {
		return fmt.Errorf("unexpected Hermes request identity: %+v", req)
	}
	submissions.Add(1)
	reply := map[string]any{"id": req.ID}
	switch mode() {
	case "hermes_lost":
		return nil
	case "hermes_busy_null_id":
		reply["id"] = nil
		reply["error"] = map[string]any{"code": -32000, "message": "SERVER_BUSY"}
	case "mismatch":
		reply["error"] = map[string]any{"code": -32002, "message": "SESSION_MISMATCH"}
	case "unbound_extra":
		// Not the plugin's exact refusal: it must not be recorded.
		reply["error"] = map[string]any{"code": -32000,
			"message": "SESSION_NOT_FOUND: gateway session has no authorized bound messaging route yet"}
	case "unbound":
		// The Cairn Hermes plugin's refusal for a session whose turn bound no
		// messaging route, given before it records or admits anything.
		reply["error"] = map[string]any{"code": -32000,
			"message": "SESSION_NOT_FOUND: gateway session has no authorized bound messaging route"}
	case "started":
		reply["result"] = map[string]any{"queued": true, "started": true, "queued_id": req.Params["client_id"],
			"request_id": req.Params["request_id"], "delivery_id": req.Params["delivery_id"], "session_id": req.Params["session_id"]}
	default:
		return errors.New("unexpected Hermes fixture mode")
	}
	return json.NewEncoder(conn).Encode(reply)
}
