package coordination

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/halbritt/cairn/internal/lifecycle/value"
)

// CAIRN-1153: a delivery stays retryable until the hook's reply was written,
// and one turn shows a delivery once.

type failingWriter struct {
	err     error
	partial bool
}

func (w failingWriter) Write(p []byte) (int, error) {
	if w.partial {
		return len(p) / 2, w.err
	}
	return 0, w.err
}

func (sc *agyIdleScenario) state(t *testing.T) (*value.Value, string) {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(sc.stateDir, "*.json"))
	if err != nil || len(paths) != 1 {
		t.Fatalf("session files %v %v", paths, err)
	}
	state, err := sc.cli.Host.Load(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	return state, paths[0]
}

// runTo runs one callback whose reply goes to out, as a harness that killed
// or lost the hook's output would leave it.
func (sc *agyIdleScenario) runTo(t *testing.T, evName, payload string, out io.Writer) {
	t.Helper()
	_, _ = sc.cli.HookCommand(context.Background(), cliArgs{values: map[string][]string{"--config": {sc.cfgPath}, "--event": {evName}}},
		bytes.NewBufferString(payload), out, io.Discard)
}

func (sc *agyIdleScenario) preInvocation(invocation int) string {
	return fmt.Sprintf(`{"conversationId":%q,"workspacePaths":[%q],"modelName":"m","invocationNum":%d,"lastUserInput":"fix it"}`, sc.nativeID, sc.root, invocation)
}

func (sc *agyIdleScenario) attemptID(t *testing.T) *value.Value {
	t.Helper()
	state, _ := sc.state(t)
	attempt := state.Get("inbox_attempt")
	if attempt == nil || attempt.Kind != value.Object {
		return nil
	}
	return attempt.Get("attempt_id")
}

func (sc *agyIdleScenario) turnEnded(before int) bool {
	for _, reason := range sc.reconciles[before:] {
		if reason == "turn_ended" {
			return true
		}
	}
	return false
}

// A reply that did not reach the harness (the write failed, was short, or
// broke the pipe) leaves the delivery held: the next callback shows the same
// attempt again without a new claim, and only a written render is settled
// by the turn end.
// "closed pipe" is a real pipe whose reader is gone, as when the
// installation parent (harnesshook) that runs this hook as a child was
// killed before it read the reply.
func TestUnwrittenRenderKeepsTheDeliveryRetryable(t *testing.T) {
	reader, closedPipe, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	_ = reader.Close()
	t.Cleanup(func() { _ = closedPipe.Close() })
	for name, out := range map[string]io.Writer{
		"failed":      failingWriter{err: errors.New("write failed")},
		"short":       shortWakeWriter{},
		"broken":      failingWriter{err: syscall.EPIPE, partial: true},
		"closed pipe": closedPipe,
	} {
		t.Run(name, func(t *testing.T) {
			sc := newAgyIdleScenario(t)
			sc.pre(t, 0)
			sc.pending = 1
			sc.runTo(t, "Stop", sc.stop(0, false), out)
			attempt := sc.attemptID(t)
			if attempt == nil || sc.delivered(t) {
				t.Fatalf("attempt %v delivered=%v", attempt, sc.delivered(t))
			}
			state, _ := sc.state(t)
			if marker := renderOf(state, state.Get("inbox_attempt")); marker == nil || !value.SameText(marker.Get("phase"), "unwritten") {
				t.Fatalf("render marker %s", nativeText(marker.Get("phase")))
			}
			// The next callback shows the same attempt; no new claim is made
			// and nothing is settled.
			claims, reconciles := sc.claims, len(sc.reconciles)
			var next bytes.Buffer
			sc.runTo(t, "PreInvocation", sc.preInvocation(1), &next)
			if sc.turnEnded(reconciles) || !strings.Contains(next.String(), "Cairn") || !sc.delivered(t) ||
				!nativeEqual(sc.attemptID(t), attempt) || sc.claims != claims {
				t.Fatalf("retry render %q delivered=%v reconciles=%v claims %d->%d", next.String(), sc.delivered(t), sc.reconciles, claims, sc.claims)
			}
			// Once written, the turn end settles as before.
			before := len(sc.reconciles)
			sc.run(t, "Stop", sc.stop(1, true))
			if !sc.turnEnded(before) || sc.delivered(t) {
				t.Fatalf("the written render was not settled: %v", sc.reconciles)
			}
		})
	}
}

// A turn end that finds the render unwritten keeps the attempt and, on a
// harness that takes deliveries at its idle callback, shows it there.
func TestTurnEndShowsAnUnwrittenRenderAgain(t *testing.T) {
	sc := newAgyIdleScenario(t)
	sc.pre(t, 0)
	sc.pending = 1
	sc.runTo(t, "Stop", sc.stop(0, false), failingWriter{err: syscall.EPIPE})
	attempt, claims, reconciles := sc.attemptID(t), sc.claims, len(sc.reconciles)
	reply, _ := sc.run(t, "Stop", sc.stop(0, true))
	if sc.turnEnded(reconciles) || reply["decision"] != "continue" || !strings.Contains(fmt.Sprint(reply["reason"]), "Cairn") ||
		!sc.delivered(t) || !nativeEqual(sc.attemptID(t), attempt) || sc.claims != claims {
		t.Fatalf("turn end %v delivered=%v reconciles=%v claims %d->%d", reply, sc.delivered(t), sc.reconciles[reconciles:], claims, sc.claims)
	}
}

// A hook killed after its reply was written but before it confirmed the
// render (here: the confirming save fails) is treated as unwritten: the item
// may be shown once more, but it is never failed unseen.
func TestUnconfirmedWrittenRenderIsShownAgainNotFailed(t *testing.T) {
	sc := newAgyIdleScenario(t)
	sc.pre(t, 0)
	persist := sc.cli.Host.Persist
	sc.cli.Host.Persist = func(path string, record *value.Value) error {
		if marker := record.Get(inboxRender); marker != nil && marker.Kind == value.Object && value.SameText(marker.Get("phase"), "written") {
			return errors.New("killed before the confirmation was saved")
		}
		return persist(path, record)
	}
	sc.pending = 1
	if reply, _ := sc.run(t, "Stop", sc.stop(0, false)); reply["decision"] != "continue" || sc.delivered(t) {
		t.Fatalf("reply %v delivered=%v", reply, sc.delivered(t))
	}
	sc.cli.Host.Persist = persist
	// The render stays pending; once it is older than a live write, the turn
	// end keeps the attempt and shows it again instead of failing it.
	saved := bootTicks
	t.Cleanup(func() { bootTicks = saved })
	bootTicks = func() int64 { return saved() + renderInFlightTicks }
	reconciles := len(sc.reconciles)
	reply, _ := sc.run(t, "Stop", sc.stop(0, true))
	if sc.turnEnded(reconciles) || sc.attemptID(t) == nil || reply["decision"] != "continue" {
		t.Fatalf("ended: %v reply %v", sc.reconciles, reply)
	}
}

// Keeping an unseen attempt is bounded: after renderUnconfirmedTurnEnds turn
// ends without a written render, the next turn end settles it as before.
func TestUnwrittenRenderRetryIsBounded(t *testing.T) {
	sc := newAgyIdleScenario(t)
	sc.pre(t, 0)
	sc.pending = 1
	broken := failingWriter{err: syscall.EPIPE}
	sc.runTo(t, "Stop", sc.stop(0, false), broken)
	attempt := sc.attemptID(t)
	for i := 1; i <= renderUnconfirmedTurnEnds; i++ {
		before := len(sc.reconciles)
		sc.runTo(t, "Stop", sc.stop(0, i%2 == 1), broken)
		if sc.turnEnded(before) || !nativeEqual(sc.attemptID(t), attempt) {
			t.Fatalf("turn end %d ended the attempt: %v", i, sc.reconciles)
		}
	}
	before := len(sc.reconciles)
	sc.run(t, "Stop", sc.stop(9, true))
	if !sc.turnEnded(before) {
		t.Fatalf("the bound did not hand the attempt to the existing turn end: %v", sc.reconciles)
	}
}

// One turn shows a delivery once. A second callback of the turn, a copy of
// the callback, or a callback that runs while another hook is still writing
// the same render adds nothing; a new turn or session start shows it again,
// and a render abandoned by a dead hook is shown again.
func TestRenderedThisTurn(t *testing.T) {
	attempt := nativeMap("attempt_id", "a1", "delivery", nativeMap("delivery_id", "d1"))
	state := func(phase string, turn any, delivered bool, at int64) *value.Value {
		return nativeMap(inboxRender, nativeMap("attempt_id", "a1", "delivery_id", "d1", "native_turn_id", turn, "phase", phase, "at", nativeInt64(at)),
			"delivered_since_idle", value.Boolean(delivered))
	}
	obs := func(event string, turn any) *value.Value {
		return nativeMap("event", event, "native_turn_id", turn)
	}
	saved := bootTicks
	t.Cleanup(func() { bootTicks = saved })
	bootTicks = func() int64 { return 100000 }
	for name, c := range map[string]struct {
		state, obs *value.Value
		want       bool
	}{
		"same turn written":        {state("written", "t1", true, 0), obs("UserPromptSubmit", "t1"), true},
		"turn without id written":  {state("written", "", true, 0), obs("PreInvocation", ""), true},
		"next turn":                {state("written", "t1", true, 0), obs("UserPromptSubmit", "t2"), false},
		"after the turn end":       {state("written", "", false, 0), obs("PreInvocation", ""), false},
		"session start":            {state("written", "t1", true, 0), obs("SessionStart", "t1"), false},
		"another hook writing":     {state("pending", "", false, 100000-10), obs("PreInvocation", ""), true},
		"abandoned by a dead hook": {state("pending", "", false, 100000-renderInFlightTicks), obs("PreInvocation", ""), false},
		"other delivery":           {nativeMap(inboxRender, nativeMap("attempt_id", "a1", "delivery_id", "d2", "phase", "written"), "delivered_since_idle", value.Boolean(true)), obs("PreInvocation", ""), false},
		"not a hook":               {state("written", "", true, 0), nil, false},
	} {
		if got := renderedThisTurn(c.state, attempt, c.obs); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// A second callback in the turn that delivered an item does not show it
// again, and does not claim another item.
func TestSecondCallbackOfTheTurnShowsTheItemOnce(t *testing.T) {
	sc := newAgyIdleScenario(t)
	sc.pre(t, 0)
	sc.pending = 1
	if reply, _ := sc.run(t, "Stop", sc.stop(0, false)); reply["decision"] != "continue" || !sc.delivered(t) {
		t.Fatalf("delivery %v", reply)
	}
	claims := sc.claims
	var out bytes.Buffer
	sc.runTo(t, "PreInvocation", sc.preInvocation(1), &out)
	if strings.Contains(out.String(), "Cairn") || !sc.delivered(t) || sc.claims != claims {
		t.Fatalf("the item was shown again in its turn: %q claims %d->%d", out.String(), claims, sc.claims)
	}
}

// Only a pending or missing render is kept at a turn end. A written render,
// an attempt rendered before render custody (delivered with no marker), a
// turn-bound request, and finished, cancelled or lapsed attempts take the
// existing turn end.
func TestKeepUnconfirmedAttemptScope(t *testing.T) {
	root := t.TempDir()
	cli, _ := newTestHookCLI(t, root)
	config := nativeMap("harness", "agy", "state_dir", filepath.Join(root, "state"))
	base := func() *value.Value {
		return nativeMap("inbox_attempt", nativeMap("attempt_id", "a1", "delivery", nativeMap("delivery_id", "d1")),
			"inbox_intent", nativeMap("request_id", "a1"))
	}
	path := filepath.Join(root, "s.json")
	for name, change := range map[string]func(*value.Value){
		"written": func(s *value.Value) {
			s.Set(inboxRender, nativeMap("attempt_id", "a1", "delivery_id", "d1", "phase", "written"))
		},
		"legacy":   func(s *value.Value) { s.Set("delivered_since_idle", value.Boolean(true)) },
		"bound":    func(s *value.Value) { s.Get("inbox_intent").Set("native_turn_id", value.Text("t1")) },
		"finished": func(s *value.Value) { s.Get("inbox_attempt").Set("finished_at", value.Text("x")) },
		"cancel":   func(s *value.Value) { s.Get("inbox_attempt").Set("cancel", nativeMap("x", 1)) },
		"lapsed":   func(s *value.Value) { s.Get("inbox_attempt").Set("lease_lapsed", value.Boolean(true)) },
	} {
		state := base()
		change(state)
		ns := cli.newNativeSession(config, state, path)
		if kept, err := cli.keepUnconfirmedAttempt(ns, config, state); kept {
			t.Errorf("%s: kept (%v)", name, err)
		}
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("an excluded attempt wrote state: %v", err)
	}
	// The same attempt with an unwritten render is kept, and counted.
	state := base()
	state.Set(inboxRender, nativeMap("attempt_id", "a1", "delivery_id", "d1", "phase", "unwritten"))
	ns := cli.newNativeSession(config, state, path)
	if kept, err := cli.keepUnconfirmedAttempt(ns, config, state); !kept || err != nil {
		t.Fatalf("an unwritten render was not kept: %v", err)
	}
	if count := state.Get(inboxRenderUnconfirmed); count == nil || !nativeEqual(count.Get("turn_ends"), nativeInt64(1)) || state.Get(inboxRender) != nil {
		t.Fatalf("kept state %v", count)
	}
}

// blockingWriter holds the hook between its render and its confirmation.
type blockingWriter struct {
	entered chan struct{}
	release chan struct{}
	buf     *bytes.Buffer
}

func (w blockingWriter) Write(p []byte) (int, error) {
	close(w.entered)
	<-w.release
	return w.buf.Write(p)
}

// A callback that runs while another hook is still writing the same render
// (a concurrent copy) shows nothing and does not end the turn; the first
// hook then confirms the render.
func TestConcurrentCallbackDuringTheWriteShowsNothing(t *testing.T) {
	sc := newAgyIdleScenario(t)
	sc.pre(t, 0)
	sc.pending = 1
	first := blockingWriter{entered: make(chan struct{}), release: make(chan struct{}), buf: &bytes.Buffer{}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		sc.runTo(t, "Stop", sc.stop(0, false), first)
	}()
	<-first.entered
	reconciles, claims := len(sc.reconciles), sc.claims
	var second bytes.Buffer
	sc.runTo(t, "Stop", sc.stop(0, false), &second)
	if strings.TrimSpace(second.String()) != "{}" || sc.turnEnded(reconciles) || sc.claims != claims {
		t.Fatalf("the copy showed %q reconciles=%v claims %d->%d", second.String(), sc.reconciles[reconciles:], claims, sc.claims)
	}
	// A busy callback in the same window does not show it either.
	var busy bytes.Buffer
	sc.runTo(t, "PreInvocation", sc.preInvocation(1), &busy)
	if strings.Contains(busy.String(), "Cairn") || sc.claims != claims {
		t.Fatalf("a busy callback showed %q during the write", busy.String())
	}
	close(first.release)
	<-done
	if !strings.Contains(first.buf.String(), "Cairn") || !sc.delivered(t) {
		t.Fatalf("first reply %q delivered=%v", first.buf.String(), sc.delivered(t))
	}
}
