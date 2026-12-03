package coordination

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/internal/lifecycle/value"
)

func TestDocumentarianWholeWakeRecords(t *testing.T) {
	const campaign = "release"
	ctx := context.Background()
	briefID, normID := uuid.NewString(), uuid.NewString()
	status := nativeMap("campaign", campaign, "active", true,
		"brief", nativeMap("record_id", briefID, "version", 1, "as_of", "2026-12-02", "headline", "Review firmware", "body", strings.Repeat("β", 980)),
		"norms", nativeList(nativeMap("record_id", normID, "version", 2, "key", "topics/ci", "body", strings.Repeat("試", 470))))
	for _, h := range []string{"codex", "claude", "agy", "hermes", "opencode"} {
		t.Run(h, func(t *testing.T) {
			c, _ := newTestHookCLI(t, t.TempDir())
			agent := nativeMap("agent_id", uuid.NewString(), "execution_id", uuid.NewString(), "database_generation", 1)
			state := nativeMap("agent", agent)
			ns := &NativeSession{Record: state, Host: c.Host}
			c.Host.Persist = func(string, *value.Value) error { return nil }
			cfg := nativeMap("harness", h, "repo", "/repo", "delivery_observations", false)
			event := nativeMap("event", "TurnStart")
			calls := 0
			c.Host.Call = func(_ context.Context, _ *value.Value, op string, body *value.Value, opts NativeCallOptions) (*value.Value, error) {
				calls++
				if op != "documentarian-status" || !value.SameText(body.Get("campaign"), campaign) || !nativeEqual(opts.Session.Get("execution_id"), agent.Get("execution_id")) {
					t.Fatal("unexpected status request", op, body, opts.Session)
				}
				return status, nil
			}
			fetch := func() string {
				p := c.documentarianWakePack(ctx, cfg, state, io.Discard)
				if len(p.text) > documentarianWakeBytes {
					t.Fatal("exceeded campaign context limit")
				}
				output, err := c.formatHookTurnOutput(ctx, ns, cfg, nativeMap(), event, nil, "control", 0, nil, io.Discard, p)
				if err != nil {
					t.Fatal(err)
				}
				if h == "agy" {
					return nativeText(output.Get("injectSteps").Items[0].Get("ephemeralMessage"))
				}
				return nativeText(output.Get("hookSpecificOutput").Get("additionalContext"))
			}
			if got := fetch(); calls != 0 || !strings.Contains(got, "control") {
				t.Fatalf("solo session, calls=%d output=%q", calls, got)
			}
			agent.Set("documentarian_campaign", value.Text(campaign))
			if got := fetch(); !strings.Contains(got, briefID+" v1") || strings.Contains(got, normID) || !strings.Contains(got, "control") {
				t.Fatalf("first wake: %s", got)
			}
			if got := fetch(); strings.Contains(got, briefID) || !strings.Contains(got, normID+" v2") {
				t.Fatalf("deferred guidance: %s", got)
			}
			if got := fetch(); got != "control" {
				t.Fatalf("unchanged epoch: %s", got)
			}
			status.Get("brief").Set("version", nativeInt64(2))
			if got := fetch(); !strings.Contains(got, briefID+" v2") {
				t.Fatalf("new version: %s", got)
			}
			state.Set("banner_epoch", nativeInt64(1))
			if got := fetch(); !strings.Contains(got, briefID+" v2") {
				t.Fatalf("new epoch: %s", got)
			}
			status.Set("active", value.Boolean(false))
			if got := fetch(); got != "control" {
				t.Fatalf("closed campaign: %s", got)
			}
			status.Set("active", value.Boolean(true))
			status.Get("brief").Set("version", nativeInt64(1))
		})
	}
}

func TestDocumentarianPulseOnlyForBoundHolder(t *testing.T) {
	c, _ := newTestHookCLI(t, t.TempDir())
	count := 0
	sref := nativeMap("agent_id", uuid.NewString(), "execution_id", uuid.NewString())
	c.Host.Call = func(_ context.Context, _ *value.Value, op string, body *value.Value, opts NativeCallOptions) (*value.Value, error) {
		if op != "documentarian-pulse" || !nativeEqual(opts.Session, sref) || !value.SameText(body.Get("campaign"), "docs") || !isCanonicalUUID(nativeText(body.Get("request_id"))) {
			t.Fatal("unbound pulse", body, opts)
		}
		count++
		return nil, nativeRefusal("NOT_FOUND", "closed campaign")
	}
	agent := nativeMap()
	pulse := func() {
		c.documentarianPulse(context.Background(), nativeMap("repo", "/repo"), agent, sref, io.Discard)
	}
	pulse()
	agent.Set("documentarian_campaign", value.Text("docs"))
	pulse()
	agent.Set("documentarian_editor", value.Boolean(true))
	pulse()
	if count != 1 {
		t.Fatalf("expected a single checked pulse, got %d", count)
	}
}

func TestDocumentarianAgyCheckpoint(t *testing.T) {
	home := t.TempDir()
	c, _ := newTestHookCLI(t, home)
	id := uuid.NewString()
	logs := filepath.Join(home, "brain", id, ".system_generated", "logs")
	if err := os.MkdirAll(logs, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(logs, "transcript_full.jsonl")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	state := nativeMap("agent", nativeMap("native_session_id", id, "documentarian_campaign", "a"))
	event := nativeMap("conversationId", id, "transcriptPath", path)
	cfg := nativeMap("agy_home", home)
	poll := func() bool { return c.agyDocumentarianCheckpoint(cfg, state, event) }
	if poll() {
		t.Fatal("initial file advanced epoch")
	}
	for _, v := range []string{
		`{"step_index":0,"type":"USER_INPUT","status":"DONE","created_at":"2026-12-03T08:01:00Z","content":"CHECKPOINT"}`,
		`{"step_index":1,"type":"CHECKPOINT","status":"RUNNING","created_at":"2026-12-03T08:01:01Z"}`,
	} {
		fmt.Fprintln(file, v)
	}
	if poll() {
		t.Fatal("ordinary or incomplete step advanced epoch")
	}
	fmt.Fprint(file, `{"step_index":2,"type":"CHECKPOINT","status":"DONE","created_at":"2026-12-03T08:02:00Z","content":"`)
	if poll() {
		t.Fatal("partial small header advanced epoch")
	}
	fmt.Fprintln(file, strings.Repeat("x", 300*1024)+`"}`)
	if !poll() || poll() {
		t.Fatal("complete checkpoint should advance epoch once across a page boundary")
	}
	fmt.Fprintln(file, `{"step_index":3,"type":"CHECKPOINT","status":"DONE","created_at":"2026-12-03T08:03:00Z","content":"done"}`)
	event.Set("conversationId", value.Text(uuid.NewString()))
	if poll() {
		t.Fatal("wrong conversation advanced epoch")
	}
	event.Set("conversationId", value.Text(id))
	if !poll() {
		t.Fatal("subsequent checkpoint lost")
	}
}
