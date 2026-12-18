package coordination

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/halbritt/cairn/internal/lifecycle/value"
	"github.com/halbritt/cairn/internal/lifecycle/wake"
	"github.com/halbritt/cairn/internal/procpeer"
)

const retainedNativeID = "11111111-1111-4111-8111-111111111111"

func TestWatchRetainedClaudeWriteWithoutCallback(t *testing.T) {
	fixture := newRetainedWakeFixture(t, "claude")
	release := make(chan struct{})
	timedOut := make(chan struct{}, 1)
	var releaseOnce = sync.OnceFunc(func() { close(release) })
	defer releaseOnce()
	finishReports := fixture.recordDirectReports(t, func(ctx context.Context, body *value.Value) error {
		if value.SameText(body.Get("phase"), "prepare") {
			select {
			case <-release:
			case <-ctx.Done():
				timedOut <- struct{}{}
			}
		}
		return errors.New("fixture: observation API unavailable")
	})
	sends := make(chan wake.ClaudeChannelMeta, 8)
	socket := fixture.serve(t, func(conn net.Conn) error {
		var request struct {
			Content string
			Meta    wake.ClaudeChannelMeta
		}
		if err := json.NewDecoder(conn).Decode(&request); err != nil {
			return err
		}
		wantText := wake.WakeMessage(wake.SessionRef{AgentID: stage2Agent, ExecutionID: stage2Execution}, stage2Delivery)
		if request.Content != wantText {
			return fmt.Errorf("wrong Claude wake text: %q", request.Content)
		}
		sends <- request.Meta
		// The channel accepted a write but never delivers a UserPromptSubmit.
		_, err := io.WriteString(conn, "{\"status\":\"written\"}\n")
		return err
	})
	channels := filepath.Join(fixture.root, "channels")
	fixture.config.Set("claude_channel_dir", value.Text(channels))
	parent := writeProcessFixture(t, fixture.procRoot, processFixture{
		pid: fixture.peer.PID + 1, parent: 1, start: 234, comm: "claude", exe: "/usr/bin/claude",
		argv: []string{"claude", "--channels", "server:cairn-events"},
	})
	parent.Boot = fixture.peer.Boot
	writeProcessFixture(t, fixture.procRoot, processFixture{
		pid: fixture.peer.PID, parent: parent.PID, start: fixture.peer.Start, comm: "cairn", exe: "/usr/bin/cairn",
		argv: []string{"cairn", "claude-channel"},
	})
	fixture.seed(t, parent)
	registry := nativeMap("schema", wake.ClaudeChannelSchema, "socket", socket,
		"parent", retainedProcess(parent), "process", retainedProcess(fixture.peer))
	writePrivateFile(t, filepath.Join(channels, strconv.Itoa(parent.PID)+".json"), encodeFixtureJSON(t, registry), 0o600)

	submitted := fixture.tick(t)
	releaseOnce()
	fixture.requireObservation(t, "automatic_available", "")
	if !value.SameText(submitted.Get("status"), "submitted") || len(sends) != 1 {
		t.Fatalf("expected one channel write and a submitted marker, got %d writes and %v", len(sends), submitted)
	}
	want := wake.ClaudeChannelMeta{NativeSessionID: retainedNativeID, AgentID: stage2Agent, ExecutionID: stage2Execution, DeliveryID: stage2Delivery}
	if got := <-sends; got != want {
		t.Fatalf("Claude wake identity = %+v, want %+v", got, want)
	}

	for range 2 {
		if current := fixture.tick(t); !nativeEqual(current, submitted) || len(sends) != 0 {
			t.Fatalf("retained channel wake changed or was resent: wake=%v, further sends=%d", current, len(sends))
		}
		fixture.requireObservation(t, "wake_retained", "submitted")
	}
	fixture.requireDirectReports(t, finishReports(), submitted, []string{"prepare/0/prepared", "submit/0/written"})
	if len(timedOut) != 0 {
		t.Fatal("the evidence call timed out before the independent channel write")
	}
}

func TestWatchRetainedCodexQueueStart(t *testing.T) {
	for _, tc := range []struct {
		name string
		busy int
	}{
		{"missing", 1}, {"confirmed", 1}, {"refused_and_uncertain", 3}, {"bounded_repeated_busy", directWakeStartLimit + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newRetainedWakeFixture(t, "codex")
			finishReports := fixture.recordDirectReports(t, nil)
			mutations := make(chan string, tc.busy+3)
			starts := 0
			const queuedID = "retained-fixture-submission"
			socket := fixture.serve(t, func(conn net.Conn) error {
				return serveRetainedCodex(conn, func(request retainedCodexRequest) (any, error) {
					switch request.Method {
					case "initialize":
						return map[string]any{"userAgent": "fixture"}, nil
					case "thread/loaded/list":
						return map[string]any{"data": []string{retainedNativeID}}, nil
					case "thread/queue/add":
						if request.Params.ThreadID != retainedNativeID || request.Params.ClientID != stage2Delivery {
							return nil, fmt.Errorf("unexpected queue add identity: %+v", request.Params)
						}
						mutations <- "add:" + request.Params.ClientID
						return map[string]any{"queuedSubmission": map[string]any{"id": queuedID, "clientUserMessageId": request.Params.ClientID}}, nil
					case "thread/queue/start":
						if request.Params.ThreadID != retainedNativeID || request.Params.QueuedID != queuedID {
							return nil, fmt.Errorf("unexpected queue start identity: %+v", request.Params)
						}
						mutations <- "start:" + request.Params.QueuedID
						starts++
						if tc.name == "refused_and_uncertain" {
							switch starts {
							case 2:
								return retainedCodexError{Code: wake.CodexBusyCode, Message: "private provider refusal text"}, nil
							case 3:
								return map[string]any{}, nil
							}
						}
						if starts <= tc.busy {
							return retainedCodexError{Code: wake.CodexBusyCode, Message: wake.CodexBusyMessage}, nil
						}
						if tc.name == "missing" {
							return retainedCodexError{Code: wake.CodexBusyCode, Message: "queued submission not found: " + queuedID}, nil
						}
						return map[string]any{"turn": map[string]any{"id": "fixture-turn"}}, nil
					default:
						return nil, fmt.Errorf("unexpected Codex RPC %q", request.Method)
					}
				})
			})
			writeProcessFixture(t, fixture.procRoot, processFixture{
				pid: fixture.peer.PID, parent: 1, start: fixture.peer.Start, comm: "codex", exe: "/usr/bin/codex",
				argv: []string{"codex", "app-server", "--listen", "unix://" + socket},
			})
			fixture.seed(t, fixture.peer)

			queued := fixture.tick(t)
			fixture.requireObservation(t, "automatic_available", "")
			if !value.SameText(queued.Get("status"), "queued") || !value.SameText(queued.Get("queued_submission_id"), queuedID) {
				t.Fatalf("busy start did not retain the exact queued item: %v", queued)
			}
			for index := 1; index < tc.busy; index++ {
				if current := fixture.tick(t); !value.SameText(current.Get("status"), "queued") ||
					!nativeEqual(current.Get("request_id"), queued.Get("request_id")) {
					t.Fatalf("repeated busy start changed the wake: %v", current)
				}
				fixture.requireObservation(t, "wake_retained", "queued")
			}
			outcome := fixture.tick(t)
			fixture.requireObservation(t, "wake_retained", "queued")
			status, startOutcome := "submitted", "started"
			if tc.name == "missing" {
				status, startOutcome = "refused", "missing"
				if !value.SameText(outcome.Get("reconciliation_required"), "queue_item_missing") {
					t.Fatalf("missing item lost its reconciliation marker: %v", outcome)
				}
			}
			if !value.SameText(outcome.Get("status"), status) || !value.SameText(outcome.Get("last_start"), startOutcome) ||
				!nativeEqual(outcome.Get("request_id"), queued.Get("request_id")) || !nativeEqual(outcome.Get("queued_submission_id"), queued.Get("queued_submission_id")) {
				t.Fatalf("start outcome changed the submission identity or lost the result: %v", outcome)
			}
			for range 2 {
				if current := fixture.tick(t); !nativeEqual(current, outcome) {
					t.Fatalf("watcher replaced retained queue evidence: %v", current)
				}
				fixture.requireObservation(t, "wake_retained", status)
			}
			var got []string
			for len(mutations) > 0 {
				got = append(got, <-mutations)
			}
			want := []string{"add:" + stage2Delivery}
			for range tc.busy + 1 {
				want = append(want, "start:"+queuedID)
			}
			if !slices.Equal(got, want) {
				t.Fatalf("queue mutations = %v, want %v", got, want)
			}
			wantReports := []string{"prepare/0/prepared", "submit/0/queued"}
			for seq := 1; seq <= min(tc.busy, directWakeStartLimit); seq++ {
				wantReports = append(wantReports, fmt.Sprintf("start/%d/busy", seq))
			}
			if tc.name == "refused_and_uncertain" {
				wantReports[3] = "start/2/refused"
				wantReports[4] = "start/3/uncertain"
			}
			wantReports = append(wantReports, fmt.Sprintf("start/%d/%s", tc.busy+1, startOutcome))
			fixture.requireDirectReports(t, finishReports(), queued, wantReports)
		})
	}
}

func TestWatchDirectWakeCoalescesExactSkips(t *testing.T) {
	f := newRetainedWakeFixture(t, "claude")
	writeProcessFixture(t, f.procRoot, processFixture{
		pid: f.peer.PID, parent: 1, start: f.peer.Start, comm: "claude", exe: "/usr/bin/claude",
		argv: []string{"claude"},
	})
	f.seed(t, f.peer)
	baseCall := f.cli.Host.Call
	ready := false
	f.cli.Host.Call = func(ctx context.Context, cfg *value.Value, op string, body *value.Value, opts NativeCallOptions) (*value.Value, error) {
		if op == "session-inbox-ready" && !ready {
			return nativeMap(), nil
		}
		return baseCall(ctx, cfg, op, body, opts)
	}
	finish := f.recordDirectReports(t, nil)
	for i := range 5 {
		ready = i > 0
		if err := f.cli.watchSessionOnce(f.ctx, f.config, f.path, io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	state, err := f.cli.read(f.path, SiteSessionRead)
	if err != nil || value.Truth(state.Get("idle_wake")) || value.Truth(state.Get("inbox_intent")) {
		t.Fatalf("a skip changed wake or claim state: %v %v", state, err)
	}
	reports := finish()
	if len(reports) != 1 {
		t.Fatalf("want exactly one report across missing readiness and repeated skips, got %v", reports)
	}
	reason := reports[0].Get("skip_reason")
	if !value.SameText(reason, "channel_unconfigured") {
		t.Fatalf("skip reason: %v", reason)
	}
	marker := nativeMap("request_id", reports[0].Get("wake_request_id"), "transport", "none")
	f.requireDirectReports(t, reports, marker, []string{"skip/0/not_tried"})
}

type retainedWakeFixture struct {
	cli            *CLI
	ctx            context.Context
	config         *value.Value
	agent          *value.Value
	session        *value.Value
	observations   []*value.Value
	root, procRoot string
	path           string
	peer           procpeer.ProcessRef
	now            time.Time
}

func newRetainedWakeFixture(t *testing.T, harness string) *retainedWakeFixture {
	t.Helper()
	root, procRoot := t.TempDir(), procFixtureRoot(t)
	cli, _, _ := newTestWatchCLI(t, root, procRoot)
	peer, err := procpeer.ProcessRefOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	writePrivateFile(t, filepath.Join(procRoot, "sys/kernel/random/boot_id"), []byte(peer.Boot+"\n"), 0o600)
	fixture := &retainedWakeFixture{
		cli: cli, ctx: context.Background(), root: root, procRoot: procRoot, peer: peer,
		now: time.Unix(1700000000, 0).UTC(), path: filepath.Join(root, "state", "session.json"),
		session: nativeMap("agent_id", stage2Agent, "execution_id", stage2Execution),
		config:  nativeMap("harness", harness, "binding", "fixture", "repo", "/fixture", "native_delivery", true, "idle_wakeup", true, "state_dir", filepath.Join(root, "state")),
		agent: nativeMap("agent_id", stage2Agent, "execution_id", stage2Execution, "native_session_id", retainedNativeID,
			"inbox", "agent/"+stage2Agent, "metadata", nativeMap("harness", harness, "state", "idle", "delivery_mode", "existing-session", "workspace", root)),
	}
	cli.Now = func() time.Time { return fixture.now }
	cli.Host.Call = func(_ context.Context, _ *value.Value, op string, body *value.Value, _ NativeCallOptions) (*value.Value, error) {
		switch op {
		case "agent-heartbeat", "session-inbox-ready":
			if !nativeEqual(body, fixture.session) {
				t.Fatalf("%s selected a different execution: %v", op, body)
			}
			if op == "agent-heartbeat" {
				return fixture.agent, nil
			}
			return nativeMap("delivery_id", stage2Delivery, "event_id", stage2Attempt), nil
		case "session-delivery-observe":
			fixture.observations = append(fixture.observations, nativeClone(body))
			return nativeMap("applied", true), nil
		default:
			t.Fatalf("watcher attempted an unexpected API operation: %s", op)
			return nil, nil
		}
	}
	return fixture
}

func (f *retainedWakeFixture) recordDirectReports(t *testing.T, respond func(context.Context, *value.Value) error) func() []*value.Value {
	t.Helper()
	reports := make(chan *value.Value, directWakeReportBuffer)
	baseCall := f.cli.Host.Call
	f.cli.Host.Call = func(ctx context.Context, cfg *value.Value, op string, body *value.Value, opts NativeCallOptions) (*value.Value, error) {
		if op != "session-direct-wake-observe" {
			return baseCall(ctx, cfg, op, body, opts)
		}
		if opts.Session != nil {
			t.Error("direct wake report sent with a bound-session header")
		}
		reports <- body
		if respond != nil {
			return nil, respond(ctx, body)
		}
		return nativeMap("applied", true), nil
	}
	ctx, stop := f.cli.watchDirectWakeReports(f.ctx)
	f.ctx = ctx
	stop = sync.OnceFunc(stop)
	t.Cleanup(stop)
	return func() []*value.Value {
		stop()
		var out []*value.Value
		for len(reports) > 0 {
			out = append(out, <-reports)
		}
		return out
	}
}

func (f *retainedWakeFixture) requireDirectReports(t *testing.T, reports []*value.Value, marker *value.Value, want []string) {
	t.Helper()
	var got []string
	for _, report := range reports {
		if !nativeEqual(report.Get("session"), f.session) || !value.SameText(report.Get("delivery_id"), stage2Delivery) ||
			!validUUIDText(nativeText(report.Get("wake_request_id"))) ||
			!nativeEqual(report.Get("wake_request_id"), marker.Get("request_id")) ||
			!nativeEqual(report.Get("transport"), marker.Get("transport")) {
			t.Fatalf("report lost exact wake identity: %v", report)
		}
		code := report.Get("refusal_code")
		if value.SameText(report.Get("outcome"), "refused") {
			if !value.SameText(code, "unknown") {
				t.Fatalf("expected a normalized refusal code: %v", report)
			}
		} else if code != nil {
			t.Fatalf("unexpected refusal code: %v", report)
		}
		got = append(got, fmt.Sprintf("%s/%s/%s", nativeText(report.Get("phase")), report.Get("sequence").Integer, nativeText(report.Get("outcome"))))
	}
	if !slices.Equal(got, want) {
		t.Fatalf("direct wakes = %v, want %v", got, want)
	}
}

func retainedProcess(p procpeer.ProcessRef) *value.Value {
	return nativeMap("pid", p.PID, "start", int64(p.Start), "boot", p.Boot)
}

func (f *retainedWakeFixture) seed(t *testing.T, process procpeer.ProcessRef) {
	t.Helper()
	state := nativeMap("agent", f.agent, "workspace", f.root, "process", retainedProcess(process))
	writePrivateFile(t, f.path, encodeFixtureJSON(t, state), 0o600)
}

func (f *retainedWakeFixture) tick(t *testing.T) *value.Value {
	t.Helper()
	f.observations = nil
	f.now = f.now.Add(time.Minute)
	var stderr bytes.Buffer
	ctx, cancel := context.WithTimeout(f.ctx, 5*time.Second)
	defer cancel()
	if err := f.cli.watchSessionOnce(ctx, f.config, f.path, &stderr); err != nil {
		t.Fatalf("watch cycle: %v\n%s", err, stderr.String())
	}
	state, err := f.cli.read(f.path, SiteSessionRead)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"inbox_intent", "inbox_attempt", "inbox_context", "wake_rejection"} {
		if value.Truth(state.Get(key)) {
			t.Fatalf("watcher manufactured hook or claim state %q: %v", key, state.Get(key))
		}
	}
	marker := state.Get("idle_wake")
	if !nativeEqual(marker.Get("session"), f.session) || !value.SameText(marker.Get("delivery_id"), stage2Delivery) ||
		!value.SameText(marker.Get("event_id"), stage2Attempt) || !value.Truth(marker.Get("request_id")) {
		t.Fatalf("wake marker did not retain its exact identity: %v\n%s", marker, stderr.String())
	}
	return marker
}

func (f *retainedWakeFixture) requireObservation(t *testing.T, condition, status string) {
	t.Helper()
	if len(f.observations) != 1 {
		t.Fatalf("expected one observation for this watcher cycle, got %v", f.observations)
	}
	observation := f.observations[0]
	if !nativeEqual(observation.Get("session"), f.session) || !value.SameText(observation.Get("delivery_id"), stage2Delivery) ||
		!value.SameText(observation.Get("condition"), condition) || nativeText(observation.Get("wake").Get("status")) != status {
		t.Fatalf("observation should report %q/%q for the exact delivery: %v", condition, status, observation)
	}
}

func (f *retainedWakeFixture) serve(t *testing.T, handle func(net.Conn) error) string {
	t.Helper()
	return f.serveAt(t, filepath.Join(f.root, "s"), handle)
}

func (f *retainedWakeFixture) serveAt(t *testing.T, path string, handle func(net.Conn) error) string {
	t.Helper()
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				done <- err
				return
			}
			err = conn.SetDeadline(time.Now().Add(4 * time.Second))
			if err == nil {
				err = handle(conn)
			}
			_ = conn.Close()
			if err != nil {
				done <- err
				return
			}
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		if err := <-done; !errors.Is(err, net.ErrClosed) {
			t.Errorf("native wake fixture: %v", err)
		}
	})
	return path
}

type retainedCodexRequest struct {
	ID     json.RawMessage
	Method string
	Params struct {
		ThreadID string `json:"threadId"`
		ClientID string `json:"clientUserMessageId"`
		QueuedID string `json:"queuedSubmissionId"`
	}
}

type retainedCodexError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// The stand-in speaks only the WebSocket text frames used by this RPC fixture.
func serveRetainedCodex(conn net.Conn, reply func(retainedCodexRequest) (any, error)) error {
	reader := bufio.NewReader(conn)
	upgrade, err := http.ReadRequest(reader)
	if err != nil {
		return err
	}
	key := upgrade.Header.Get("Sec-WebSocket-Key")
	if key == "" {
		return errors.New("Codex fixture did not receive a WebSocket key")
	}
	accept := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	if _, err := fmt.Fprintf(conn, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", base64.StdEncoding.EncodeToString(accept[:])); err != nil {
		return err
	}
	for {
		var request retainedCodexRequest
		if err := readRetainedCodexFrame(reader, &request); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		if request.Method == "initialized" {
			continue
		}
		result, err := reply(request)
		if err != nil {
			return err
		}
		field := "result"
		if _, refused := result.(retainedCodexError); refused {
			field = "error"
		}
		body, err := json.Marshal(map[string]any{"id": request.ID, field: result})
		if err != nil {
			return err
		}
		header := []byte{0x81, byte(len(body))}
		if len(body) >= 126 {
			header = binary.BigEndian.AppendUint16([]byte{0x81, 126}, uint16(len(body)))
		}
		if _, err := conn.Write(append(header, body...)); err != nil {
			return err
		}
	}
}

func readRetainedCodexFrame(reader io.Reader, request *retainedCodexRequest) error {
	var header [2]byte
	if _, err := io.ReadFull(reader, header[:]); err != nil {
		return err
	}
	if header[0] == 0x88 {
		return io.EOF
	}
	if header[0] != 0x81 || header[1]&0x80 == 0 {
		return fmt.Errorf("expected masked WebSocket text frame, got %x", header)
	}
	length := int(header[1] & 0x7f)
	switch length {
	case 126:
		var extended [2]byte
		if _, err := io.ReadFull(reader, extended[:]); err != nil {
			return err
		}
		length = int(binary.BigEndian.Uint16(extended[:]))
	case 127:
		return errors.New("Codex fixture request exceeds 16-bit frame size")
	}
	var mask [4]byte
	if _, err := io.ReadFull(reader, mask[:]); err != nil {
		return err
	}
	body := make([]byte, length)
	if _, err := io.ReadFull(reader, body); err != nil {
		return err
	}
	for i := range body {
		body[i] ^= mask[i%len(mask)]
	}
	return json.Unmarshal(body, request)
}
