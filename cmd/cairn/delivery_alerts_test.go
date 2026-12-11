package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
)

var starvationNow = time.Date(2026, 10, 21, 22, 0, 0, 0, time.UTC)

func starved(recipient, condition, oldest string) core.StarvedSession {
	return core.StarvedSession{Recipient: recipient, AgentID: "id-" + recipient, ExecutionID: "x-" + recipient, Condition: condition,
		RecipientState: "busy", Count: 2, Notices: 2, OldestAgeSeconds: 36000, OldestDeliveryID: oldest, AgeBasis: "waiting",
		ThresholdSeconds: 1800, HostCondition: "busy", Diagnosis: "Online busy session has 2 pending deliveries."}
}

func emptyAlertState() deliveryAlertState {
	return deliveryAlertState{Schema: deliveryAlertSchema, Scope: "repo", Alerts: map[string]deliveryAlertEntry{}}
}

func TestMergeDeliveryAlertsPublishesEveryCurrentCondition(t *testing.T) {
	current := []core.StarvedSession{starved("agent/449", "pending_starved", "d1"), starved("agent/468", "hold_stalled", "h1")}
	res, state, published, err := mergeDeliveryAlerts(current, true, emptyAlertState(), true, starvationNow)
	if err != nil || len(published) != 2 || len(res.New) != 2 || len(state.Alerts) != 2 {
		t.Fatalf("first merge: published=%+v res=%+v state=%+v err=%v", published, res, state, err)
	}
	for _, session := range current {
		entry := state.Alerts[deliveryAlertKey(session)]
		if entry.Session == nil || entry.Session.OldestDeliveryID != session.OldestDeliveryID || entry.Ref != "prometheus" || !entry.AlertedAt.Equal(starvationNow) {
			t.Fatalf("state does not retain a renderable snapshot: %+v", entry)
		}
	}

	current[0].Count, current[0].OldestAgeSeconds = 30, 40000
	res, state, published, err = mergeDeliveryAlerts(current, true, state, true, starvationNow.Add(10*time.Minute))
	if err != nil || res.Ongoing != 2 || len(res.New) != 0 || len(published) != 2 {
		t.Fatalf("ongoing merge: published=%+v res=%+v err=%v", published, res, err)
	}
	entry := state.Alerts[deliveryAlertKey(current[0])]
	if entry.Session == nil || entry.Session.Count != 30 || !entry.AlertedAt.Equal(starvationNow) {
		t.Fatalf("ongoing snapshot or first-seen time not retained: %+v", entry)
	}
}

func TestMergeDeliveryAlertsRetainsSnapshotOnPartialScanAndClearsOnComplete(t *testing.T) {
	current := []core.StarvedSession{starved("agent/449", "pending_starved", "d1"), starved("agent/468", "hold_stalled", "h1")}
	_, state, _, err := mergeDeliveryAlerts(current, true, emptyAlertState(), true, starvationNow)
	if err != nil {
		t.Fatal(err)
	}

	res, state, published, err := mergeDeliveryAlerts(current[:1], false, state, true, starvationNow)
	if err != nil || len(published) != 2 || res.Retained != 1 || len(res.Cleared) != 0 || len(state.Alerts) != 2 {
		t.Fatalf("partial scan must retain the unseen snapshot: published=%+v res=%+v state=%+v err=%v", published, res, state, err)
	}

	res, state, published, err = mergeDeliveryAlerts(nil, true, state, true, starvationNow)
	if err != nil || len(published) != 0 || len(res.Cleared) != 2 || len(res.Resolved) != 2 || len(state.Alerts) != 0 {
		t.Fatalf("complete scan did not clear: published=%+v res=%+v state=%+v err=%v", published, res, state, err)
	}
	for _, outcome := range res.Resolved {
		if outcome.Status != "cleared" {
			t.Fatalf("resolved outcome = %+v, want cleared", outcome)
		}
	}
}

func TestMergeDeliveryAlertsRetainsLegacyEntryWithoutSnapshotOnPartialScan(t *testing.T) {
	previous := emptyAlertState()
	previous.Alerts["legacy"] = deliveryAlertEntry{Recipient: "agent/legacy", Condition: "pending_starved", Ref: "CAIRN-1"}
	_, state, published, err := mergeDeliveryAlerts(nil, false, previous, true, starvationNow)
	if err != nil || len(published) != 0 || len(state.Alerts) != 1 {
		t.Fatalf("legacy entry should remain in state without being rendered: published=%+v state=%+v err=%v", published, state, err)
	}
}

func TestMergeDeliveryAlertsReportOnlyDoesNotRecord(t *testing.T) {
	previous := emptyAlertState()
	current := []core.StarvedSession{starved("agent/a", "pending_starved", "1")}
	res, state, _, err := mergeDeliveryAlerts(current, true, previous, false, starvationNow)
	if err != nil || len(res.New) != 1 || res.New[0].Status != "report_only" || res.Published != 0 || len(state.Alerts) != 0 {
		t.Fatalf("report-only merge recorded a condition: res=%+v state=%+v err=%v", res, state, err)
	}
}

func TestRenderDeliveryAlertMetrics(t *testing.T) {
	session := starved("agent/449", "pending_starved", "d1")
	session.DisplayName = "agent \"449\"\n"
	at := starvationNow.Add(-time.Hour)
	session.LastHandledAt = &at
	text := string(renderDeliveryAlertMetrics([]core.StarvedSession{session}, 513, false, starvationNow))
	for _, want := range []string{
		"cairn_delivery_alert_scan_timestamp_seconds " + strconv.FormatInt(starvationNow.Unix(), 10),
		"cairn_delivery_alert_scan_complete 0",
		"cairn_delivery_alert_scan_deliveries_scanned 513",
		"cairn_delivery_starved_sessions{condition=\"pending_starved\"} 1",
		"cairn_delivery_starved_sessions{condition=\"hold_stalled\"} 0",
		"session=\"agent \\\"449\\\"\\n\"",
		"cairn_delivery_starved_session_deliveries_by_kind",
		"kind=\"notice\"",
		"oldest_delivery_id=\"d1\"",
		"cairn_delivery_starved_session_last_handled_timestamp_seconds",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("metrics lack %q:\n%s", want, text)
		}
	}
	if strings.Count(text, "cairn_delivery_starved_session{") != 1 {
		t.Fatalf("expected one active session sample:\n%s", text)
	}
}

func TestWritePrometheusTextfile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cairn", "delivery.prom")
	if err := writePrometheusTextfile(path, []byte("first\n")); err != nil {
		t.Fatal(err)
	}
	if err := writePrometheusTextfile(path, []byte("second\n")); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "second\n" {
		t.Fatalf("file = %q, want second snapshot", raw)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o640 {
		t.Fatalf("mode = %o, want 0640", got)
	}
	leftovers, err := filepath.Glob(filepath.Join(filepath.Dir(path), ".cairn-delivery-*.tmp"))
	if err != nil || len(leftovers) != 0 {
		t.Fatalf("temporary files left behind: %v %v", leftovers, err)
	}
}

func TestDeliveryAlertsStateScopeAndPublish(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	initial := deliveryAlertState{Schema: deliveryAlertSchema, Scope: "other", Alerts: map[string]deliveryAlertEntry{}}
	raw, _ := json.Marshal(initial)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	called := false
	err := withDeliveryAlertState(path, "repo", true, func(deliveryAlertState) (deliveryAlertState, error) {
		called = true
		return deliveryAlertState{}, nil
	})
	if err == nil || called {
		t.Fatalf("scope-mismatched state err=%v called=%v, want refusal before callback", err, called)
	}

	metricsPath := filepath.Join(dir, "delivery.prom")
	err = withDeliveryAlertState(path, "other", true, func(previous deliveryAlertState) (deliveryAlertState, error) {
		res, next, published, err := mergeDeliveryAlerts([]core.StarvedSession{starved("agent/a", "pending_starved", "1")}, true, previous, true, starvationNow)
		if err != nil || len(res.New) != 1 {
			return previous, err
		}
		return next, writePrometheusTextfile(metricsPath, renderDeliveryAlertMetrics(published, 1, true, starvationNow))
	})
	if err != nil {
		t.Fatal(err)
	}
	metrics, metricsErr := os.ReadFile(metricsPath)
	stateRaw, stateErr := os.ReadFile(path)
	if metricsErr != nil || stateErr != nil || !strings.Contains(string(metrics), "cairn_delivery_starved_session") || !strings.Contains(string(stateRaw), "\"session\"") {
		t.Fatalf("metrics/state = %q / %q, errors %v / %v", metrics, stateRaw, metricsErr, stateErr)
	}
}

func TestDeliveryAlertsCommandPublishesPrometheusMetricsEndToEnd(t *testing.T) {
	dsn := os.Getenv("CAIRN_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("run make test-integration")
	}
	t.Setenv("CAIRN_DATABASE_URL", dsn)
	ctx := context.Background()
	repo := "alerts-" + uuid.NewString()
	pub, err := core.Open(ctx, dsn, core.Channel{Principal: "agent/alerts-publisher", Repo: repo})
	if err != nil {
		t.Fatal(err)
	}
	defer pub.Close()
	if err := pub.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	host, err := core.Open(ctx, dsn, core.Channel{Principal: "agent/alerts-host", Repo: repo})
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	dest := core.Destination{Name: "hosted", AllowLocal: false}
	idle, err := host.RegisterAgent(ctx, core.RegisterAgentRequest{
		RequestID: uuid.NewString(), Binding: "idle-worker", NativeSessionID: uuid.NewString(),
		Metadata: core.AgentMetadata{Harness: "codex", Project: "fleet", Workspace: "/work/fleet", State: "idle", DeliveryMode: "existing-session"},
	}, dest)
	if err != nil {
		t.Fatal(err)
	}
	note, err := pub.Create(ctx, core.CreateRequest{RequestID: uuid.NewString(), Draft: core.Draft{Kind: "note", Body: "please review the patch", ClaimType: "self", Sensitivity: "shareable", Scope: core.Scope{Repo: repo, TaskID: "*", RunID: "*"}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pub.PublishEvent(ctx, core.PublishEventRequest{RequestID: uuid.NewString(), Repo: repo, Kind: "request", Ref: core.RecordVersionRef{RecordID: note.RecordID, Version: note.Version}, Destination: core.EventDestination{Type: "agent", Name: idle.Inbox}}, dest); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond)
	if _, err := host.HeartbeatAgent(ctx, core.AgentSessionRef{AgentID: idle.AgentID, ExecutionID: idle.ExecutionID}, dest); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	metricsPath := filepath.Join(dir, "cairn-delivery.prom")
	request := `{"repo":"` + repo + `","state_file":"` + filepath.Join(dir, "alerts.json") +
		`","prometheus_file":"` + metricsPath + `","starvation":{"idle_after_seconds":1}}`
	decodeResult := func() deliveryAlertsResult {
		t.Helper()
		out, err := run(ctx, []string{"delivery-alerts"}, strings.NewReader(request))
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(out)
		var res deliveryAlertsResult
		if err := json.Unmarshal(raw, &res); err != nil {
			t.Fatal(err)
		}
		return res
	}
	first := decodeResult()
	if !first.Complete || first.Publisher != "prometheus:textfile" || first.Published != 1 || len(first.StarvedSessions) != 1 || first.StarvedSessions[0].DisplayName != idle.DisplayName {
		t.Fatalf("first run: %+v", first)
	}
	metrics, err := os.ReadFile(metricsPath)
	if err != nil || !strings.Contains(string(metrics), "cairn_delivery_starved_session") || !strings.Contains(string(metrics), idle.DisplayName) {
		t.Fatalf("metrics=%q err=%v", metrics, err)
	}
	second := decodeResult()
	if second.Published != 1 || second.Ongoing != 1 || len(second.New) != 0 {
		t.Fatalf("second run: %+v", second)
	}
}
