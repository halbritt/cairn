package main

import (
	"context"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/halbritt/cairn/core"
)

// delivery-alerts publishes current starvation conditions for Prometheus. It
// reads the same review rows as coordination-review attention, never claims,
// releases or reissues a delivery, and records only publication bookkeeping
// needed to avoid clearing a condition from an incomplete scan.

const deliveryAlertSchema = "cairn.delivery-alerts/1"

type deliveryAlertsRequest struct {
	Repo           string                 `json:"repo"`
	StateFile      string                 `json:"state_file,omitempty"`
	PrometheusFile string                 `json:"prometheus_file,omitempty"`
	MaxPages       int                    `json:"max_pages,omitempty"`
	Starvation     core.StarvationOptions `json:"starvation,omitempty"`
}

type deliveryAlertEntry struct {
	Recipient       string               `json:"recipient"`
	ExecutionID     string               `json:"execution_id,omitempty"`
	Condition       string               `json:"condition"`
	OnsetDeliveryID string               `json:"onset_delivery_id"`
	ExternalID      string               `json:"external_id,omitempty"`
	AlertedAt       time.Time            `json:"alerted_at"`
	Ref             string               `json:"ref,omitempty"`
	Session         *core.StarvedSession `json:"session,omitempty"`
}

type deliveryAlertState struct {
	Schema string                        `json:"schema"`
	Scope  string                        `json:"scope"`
	Alerts map[string]deliveryAlertEntry `json:"alerts"`
}

type deliveryAlertOutcome struct {
	Key    string `json:"key"`
	Status string `json:"status"`
}

type deliveryAlertsResult struct {
	Complete        bool                   `json:"complete"`
	Scanned         int                    `json:"scanned"`
	Coverage        string                 `json:"coverage"`
	Publisher       string                 `json:"publisher"`
	MetricsFile     string                 `json:"metrics_file,omitempty"`
	StarvedSessions []core.StarvedSession  `json:"starved_sessions"`
	New             []deliveryAlertOutcome `json:"new"`
	Ongoing         int                    `json:"ongoing"`
	Cleared         []string               `json:"cleared"`
	Resolved        []deliveryAlertOutcome `json:"resolved"`
	Published       int                    `json:"published"`
	Retained        int                    `json:"retained"`
}

func deliveryAlertKey(s core.StarvedSession) string {
	return s.Recipient + "|" + s.ExecutionID + "|" + s.Condition
}

func cloneStarvedSession(s core.StarvedSession) core.StarvedSession {
	if s.LastHandledAt != nil {
		lastHandledAt := *s.LastHandledAt
		s.LastHandledAt = &lastHandledAt
	}
	return s
}

func cloneDeliveryAlertEntry(entry deliveryAlertEntry) deliveryAlertEntry {
	if entry.Session != nil {
		session := cloneStarvedSession(*entry.Session)
		entry.Session = &session
	}
	return entry
}

// mergeDeliveryAlerts builds the complete set of conditions to publish.
// Prometheus is a state interface: every run replaces the published set, so
// there is no per-condition send cap. State is retained only so an incomplete
// scan cannot make a previously published condition appear to clear.
func mergeDeliveryAlerts(current []core.StarvedSession, complete bool, previous deliveryAlertState, publishing bool, now time.Time) (deliveryAlertsResult, deliveryAlertState, []core.StarvedSession, error) {
	res := deliveryAlertsResult{
		Complete:        complete,
		StarvedSessions: current,
		New:             []deliveryAlertOutcome{},
		Cleared:         []string{},
		Resolved:        []deliveryAlertOutcome{},
	}
	next := deliveryAlertState{Schema: deliveryAlertSchema, Scope: previous.Scope, Alerts: map[string]deliveryAlertEntry{}}
	if !publishing {
		for key, entry := range previous.Alerts {
			next.Alerts[key] = cloneDeliveryAlertEntry(entry)
		}
	}

	live := map[string]core.StarvedSession{}
	for _, session := range current {
		session = cloneStarvedSession(session)
		key := deliveryAlertKey(session)
		if _, seen := live[key]; !seen {
			if _, known := previous.Alerts[key]; known {
				res.Ongoing++
			} else {
				status := "published"
				if !publishing {
					status = "report_only"
				}
				res.New = append(res.New, deliveryAlertOutcome{Key: key, Status: status})
			}
		}
		live[key] = session
	}

	publishedByKey := map[string]core.StarvedSession{}
	if publishing && !complete {
		for key, entry := range previous.Alerts {
			entry = cloneDeliveryAlertEntry(entry)
			// Preserve even a legacy entry without a renderable snapshot in
			// state; it simply cannot be republished until it is observed.
			next.Alerts[key] = entry
			if entry.Session != nil {
				publishedByKey[key] = cloneStarvedSession(*entry.Session)
			}
		}
	}
	for key, session := range live {
		publishedByKey[key] = session
	}
	res.Retained = len(publishedByKey) - len(live)
	if res.Retained < 0 {
		res.Retained = 0
	}

	keys := make([]string, 0, len(publishedByKey))
	for key := range publishedByKey {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	published := make([]core.StarvedSession, 0, len(keys))
	if publishing {
		for _, key := range keys {
			session := cloneStarvedSession(publishedByKey[key])
			published = append(published, session)
			entry, known := previous.Alerts[key]
			if known {
				entry = cloneDeliveryAlertEntry(entry)
			} else {
				entry = deliveryAlertEntry{AlertedAt: now.UTC()}
			}
			entry.Recipient = session.Recipient
			entry.ExecutionID = session.ExecutionID
			entry.Condition = session.Condition
			if entry.OnsetDeliveryID == "" {
				entry.OnsetDeliveryID = session.OldestDeliveryID
			}
			if entry.AlertedAt.IsZero() {
				entry.AlertedAt = now.UTC()
			}
			entry.Ref = "prometheus"
			snapshot := cloneStarvedSession(session)
			entry.Session = &snapshot
			next.Alerts[key] = entry
		}
	}

	if complete {
		cleared := make([]string, 0, len(previous.Alerts))
		for key := range previous.Alerts {
			if _, ok := live[key]; !ok {
				cleared = append(cleared, key)
			}
		}
		sort.Strings(cleared)
		res.Cleared = cleared
		for _, key := range cleared {
			status := "cleared"
			if !publishing {
				status = "report_only"
			}
			res.Resolved = append(res.Resolved, deliveryAlertOutcome{Key: key, Status: status})
		}
	}

	if publishing && len(next.Alerts) > 1000 {
		return res, previous, nil, invalid("delivery alert state exceeds 1000 conditions")
	}
	return res, next, published, nil
}

func prometheusLabelValue(value string) string {
	replacer := strings.NewReplacer("\\", "\\\\", "\n", "\\n", "\"", "\\\"")
	return replacer.Replace(value)
}

func prometheusLabels(labels map[string]string) string {
	keys := make([]string, 0, len(labels))
	for key := range labels {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		parts = append(parts, key+"=\""+prometheusLabelValue(labels[key])+"\"")
	}
	return "{" + strings.Join(parts, ",") + "}"
}

func deliverySessionLabels(s core.StarvedSession) map[string]string {
	name := s.DisplayName
	if name == "" {
		name = s.Recipient
	}
	return map[string]string{
		"condition":    s.Condition,
		"execution_id": s.ExecutionID,
		"recipient":    s.Recipient,
		"session":      name,
	}
}

func prometheusFloat(value float64) string {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return "0"
	}
	if value == math.Trunc(value) && math.Abs(value) < 1e15 {
		return strconv.FormatInt(int64(value), 10)
	}
	return strconv.FormatFloat(value, 'f', -1, 64)
}

func prometheusHeader(b *strings.Builder, name, help string) {
	b.WriteString("# HELP " + name + " " + help + "\n")
	b.WriteString("# TYPE " + name + " gauge\n")
}

func prometheusSample(b *strings.Builder, name string, labels map[string]string, value string) {
	b.WriteString(name)
	if len(labels) > 0 {
		b.WriteString(prometheusLabels(labels))
	}
	b.WriteString(" " + value + "\n")
}

// renderDeliveryAlertMetrics renders a complete node_exporter textfile
// snapshot. Session series appear only while the condition is published;
// aggregate scan series are always present so missing or stale runs alert.
func renderDeliveryAlertMetrics(sessions []core.StarvedSession, scanned int, complete bool, now time.Time) []byte {
	sorted := append([]core.StarvedSession(nil), sessions...)
	sort.Slice(sorted, func(i, j int) bool { return deliveryAlertKey(sorted[i]) < deliveryAlertKey(sorted[j]) })

	var b strings.Builder
	prometheusHeader(&b, "cairn_delivery_alert_scan_timestamp_seconds", "Unix time of the last successful Cairn delivery starvation scan.")
	prometheusSample(&b, "cairn_delivery_alert_scan_timestamp_seconds", nil, strconv.FormatInt(now.Unix(), 10))
	prometheusHeader(&b, "cairn_delivery_alert_scan_complete", "Whether the last Cairn delivery starvation scan covered every pending, leased, and held delivery.")
	completeValue := "0"
	if complete {
		completeValue = "1"
	}
	prometheusSample(&b, "cairn_delivery_alert_scan_complete", nil, completeValue)
	prometheusHeader(&b, "cairn_delivery_alert_scan_deliveries_scanned", "Deliveries read by the last Cairn delivery starvation scan.")
	prometheusSample(&b, "cairn_delivery_alert_scan_deliveries_scanned", nil, strconv.Itoa(scanned))

	conditions := map[string]bool{"pending_starved": true, "hold_stalled": true}
	counts := map[string]int{}
	for _, s := range sorted {
		conditions[s.Condition] = true
		counts[s.Condition]++
	}
	conditionNames := make([]string, 0, len(conditions))
	for condition := range conditions {
		conditionNames = append(conditionNames, condition)
	}
	sort.Strings(conditionNames)
	prometheusHeader(&b, "cairn_delivery_starved_sessions", "Online Cairn sessions currently in a delivery starvation condition.")
	for _, condition := range conditionNames {
		prometheusSample(&b, "cairn_delivery_starved_sessions", map[string]string{"condition": condition}, strconv.Itoa(counts[condition]))
	}

	prometheusHeader(&b, "cairn_delivery_starved_session", "One while an online Cairn session is in the labelled delivery starvation condition.")
	for _, s := range sorted {
		prometheusSample(&b, "cairn_delivery_starved_session", deliverySessionLabels(s), "1")
	}

	prometheusHeader(&b, "cairn_delivery_starved_session_deliveries", "Pending or held deliveries contributing to a Cairn session starvation condition.")
	for _, s := range sorted {
		prometheusSample(&b, "cairn_delivery_starved_session_deliveries", deliverySessionLabels(s), strconv.Itoa(s.Count))
	}

	prometheusHeader(&b, "cairn_delivery_starved_session_deliveries_by_kind", "Cairn delivery starvation deliveries by event kind.")
	for _, s := range sorted {
		for _, kindCount := range []struct {
			kind  string
			count int
		}{{"notice", s.Notices}, {"request", s.Requests}, {"response", s.Responses}} {
			labels := deliverySessionLabels(s)
			labels["kind"] = kindCount.kind
			prometheusSample(&b, "cairn_delivery_starved_session_deliveries_by_kind", labels, strconv.Itoa(kindCount.count))
		}
	}

	prometheusHeader(&b, "cairn_delivery_starved_session_oldest_age_seconds", "Age in seconds of the oldest delivery contributing to a Cairn session starvation condition.")
	for _, s := range sorted {
		prometheusSample(&b, "cairn_delivery_starved_session_oldest_age_seconds", deliverySessionLabels(s), prometheusFloat(s.OldestAgeSeconds))
	}

	prometheusHeader(&b, "cairn_delivery_starved_session_threshold_seconds", "Detector threshold in seconds for a Cairn session starvation condition.")
	for _, s := range sorted {
		prometheusSample(&b, "cairn_delivery_starved_session_threshold_seconds", deliverySessionLabels(s), strconv.FormatInt(s.ThresholdSeconds, 10))
	}

	prometheusHeader(&b, "cairn_delivery_starved_session_last_handled_timestamp_seconds", "Unix time a starved Cairn session last handled a delivery, when known.")
	for _, s := range sorted {
		if s.LastHandledAt != nil {
			prometheusSample(&b, "cairn_delivery_starved_session_last_handled_timestamp_seconds", deliverySessionLabels(s), strconv.FormatInt(s.LastHandledAt.Unix(), 10))
		}
	}

	prometheusHeader(&b, "cairn_delivery_starved_session_info", "Diagnostic labels for a Cairn session delivery starvation condition.")
	for _, s := range sorted {
		labels := deliverySessionLabels(s)
		labels["age_basis"] = s.AgeBasis
		labels["agent_id"] = s.AgentID
		labels["host_condition"] = s.HostCondition
		labels["oldest_delivery_id"] = s.OldestDeliveryID
		labels["recipient_state"] = s.RecipientState
		prometheusSample(&b, "cairn_delivery_starved_session_info", labels, "1")
	}

	return []byte(b.String())
}

func writePrometheusTextfile(path string, raw []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".cairn-delivery-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o640); err != nil {
		tmp.Close()
		return err
	}
	n, err := tmp.Write(raw)
	if err == nil && n != len(raw) {
		err = io.ErrShortWrite
	}
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	parent, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer parent.Close()
	return parent.Sync()
}

func deliveryAlerts(ctx context.Context, store *core.Store, input io.Reader) (any, error) {
	var req deliveryAlertsRequest
	if err := decode(input, &req); err != nil {
		return nil, invalid(err.Error())
	}
	if req.MaxPages == 0 {
		req.MaxPages = 10
	}
	if req.MaxPages < 1 || req.MaxPages > 50 {
		return nil, invalid("delivery-alerts max_pages must be 1..50")
	}
	if req.StateFile != "" && !filepath.IsAbs(req.StateFile) {
		return nil, invalid("delivery-alerts state_file must be absolute")
	}
	if req.PrometheusFile != "" {
		if !filepath.IsAbs(req.PrometheusFile) {
			return nil, invalid("delivery-alerts prometheus_file must be absolute")
		}
		if filepath.Ext(req.PrometheusFile) != ".prom" {
			return nil, invalid("delivery-alerts prometheus_file must end in .prom")
		}
	}
	rows, scanned, complete, err := store.ScanStarvationDeliveries(ctx, req.Repo, req.MaxPages)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	current, err := core.DetectStarvation(rows, req.Starvation, now, func(consumers []string) (map[string]time.Time, error) {
		return store.LastHandledDeliveries(ctx, req.Repo, consumers)
	})
	if err != nil {
		return nil, err
	}
	if err = nameStarvedSessions(ctx, store, req.Repo, current); err != nil {
		return nil, err
	}
	publisher := "none (report only)"
	publishing := req.PrometheusFile != ""
	if publishing {
		publisher = "prometheus:textfile"
	}
	scope := attentionScope(struct{ Repo, Database, Home string }{req.Repo, os.Getenv("CAIRN_DATABASE_URL"), os.Getenv("CAIRN_HOME")})
	var res deliveryAlertsResult
	err = withDeliveryAlertState(req.StateFile, scope, publishing, func(previous deliveryAlertState) (deliveryAlertState, error) {
		var next deliveryAlertState
		var publishedSessions []core.StarvedSession
		var mergeErr error
		res, next, publishedSessions, mergeErr = mergeDeliveryAlerts(current, complete, previous, publishing, now)
		if mergeErr != nil {
			return previous, mergeErr
		}
		if publishing {
			raw := renderDeliveryAlertMetrics(publishedSessions, scanned, complete, now)
			if err := writePrometheusTextfile(req.PrometheusFile, raw); err != nil {
				return previous, fmt.Errorf("write Prometheus delivery metrics: %w", err)
			}
			res.Published = len(publishedSessions)
		}
		return next, nil
	})
	res.Scanned, res.Complete, res.Publisher, res.MetricsFile = scanned, complete, publisher, req.PrometheusFile
	res.Coverage = "Pending, leased and held deliveries for this repository, up to max_pages pages of each."
	if !complete {
		if req.StateFile != "" {
			res.Coverage += " Partial scan: more deliveries exist; previously published conditions retained in state do not clear."
		} else {
			res.Coverage += " Partial scan: more deliveries exist; absence does not prove a condition cleared."
		}
	}
	return res, err
}

// nameStarvedSessions adds display names from the online agent directory.
// A name is presentation only; a missing name leaves the inbox as the label.
func nameStarvedSessions(ctx context.Context, store *core.Store, repo string, sessions []core.StarvedSession) error {
	if len(sessions) == 0 {
		return nil
	}
	names := map[string]string{}
	var after int64
	for page := 0; page < 10; page++ {
		dir, err := store.AgentDirectory(ctx, core.AgentDirectoryQuery{Repo: repo, After: after, Limit: 100}, core.Destination{Name: "local", AllowLocal: true})
		if err != nil {
			return err
		}
		for _, a := range dir.Agents {
			if a.ExecutionID != "" {
				names[a.Inbox+"|"+a.ExecutionID] = a.DisplayName
			}
		}
		if !dir.More {
			break
		}
		after = dir.NextAfter
	}
	for i := range sessions {
		sessions[i].DisplayName = names[sessions[i].Recipient+"|"+sessions[i].ExecutionID]
	}
	return nil
}

// withDeliveryAlertState holds an exclusive lock across loading prior
// publication state, replacing the Prometheus snapshot, and writing the next
// state. Without a state file, or in report-only mode, nothing is written.
func withDeliveryAlertState(path, scope string, write bool, run func(deliveryAlertState) (deliveryAlertState, error)) error {
	stateFile := LockedStateFile[deliveryAlertState]{
		Path:             path,
		TempPattern:      ".cairn-alerts-*",
		MaxBytes:         1024 * 1024,
		CreateDir:        true,
		AbsPathError:     "delivery-alerts state_file must be absolute",
		SizeLimitError:   "delivery alert state exceeds size limit",
		ParseErrorPrefix: "invalid delivery alert state",
		Default: func() deliveryAlertState {
			return deliveryAlertState{Schema: deliveryAlertSchema, Scope: scope, Alerts: map[string]deliveryAlertEntry{}}
		},
		Validate: func(s deliveryAlertState) error {
			if s.Schema != deliveryAlertSchema || s.Scope != scope || s.Alerts == nil {
				return invalid("delivery alert state scope or schema mismatch; use a separate state file")
			}
			return nil
		},
	}
	return stateFile.Update(func(state deliveryAlertState, _ func(deliveryAlertState) error) (deliveryAlertState, bool, error) {
		next, runErr := run(state)
		return next, write, runErr
	})
}
