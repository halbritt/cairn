package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// quotaAnswer builds an answer of the usage service from invented accounts.
func quotaAnswer(observed time.Time, accounts ...string) string {
	return fmt.Sprintf(`{"schema":"agent-usage-quota-observations/1","purpose":"observational_only","stale_after_seconds":600,"accounts":[%s]}`,
		strings.ReplaceAll(strings.Join(accounts, ","), "OBSERVED", observed.UTC().Format(time.RFC3339Nano)))
}

func quotaAccount(id, freshness string, windows ...string) string {
	return fmt.Sprintf(`{"account_id":%q,"source_id":"PRIVATE-SOURCE","freshness":%q,"observed_at":"OBSERVED","plan":"PRIVATE-PLAN","windows":[%s]}`, id, freshness, strings.Join(windows, ","))
}

func quotaWindow(seconds any, left string, resets time.Time, more string) string {
	state := `"observed"`
	if left == "null" {
		state = `"unknown"`
	}
	reset := "null"
	if !resets.IsZero() {
		reset = `"` + resets.UTC().Format(time.RFC3339Nano) + `"`
	}
	return fmt.Sprintf(`{"window_id":"PRIVATE-WINDOW","duration_seconds":%v,"remaining_percent":%s,"value_state":%s,"resets_at":%s,"reset_state":"scheduled","freshness":"fresh","applicability":{"state":"unknown","kind":"unknown","ids":[]}%s}`, seconds, left, state, reset, more)
}

func quotaServer(t *testing.T, now time.Time, answer string) (*swarmServer, *plantCensus, map[string]string) {
	t.Helper()
	subs, err := parseSwarmSubscriptions([]byte(`{"schema":"cairn.swarm-subscriptions/1","subscriptions":[
		{"name":"Team A","account":"acct-a","harness":"claude","bindings":["bind-a","bind-a2"]},
		{"name":"Team B","account":"acct-b","harness":"codex","bindings":["bind-b"]},
		{"name":"Team C","account":"acct-c","harness":"agy","bindings":["bind-c"]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	s := &swarmServer{subscriptions: subs, usage: newSwarmUsageLoop(nil, usageInterval, usageDeadline), tokens: newSwarmTokenLoop(nil, tokenInterval, tokenDeadline)}
	if answer != "" {
		feedUsage(t, s, now, answer)
	}
	total := 6
	line := &plantLine{ID: "project:orchard", Name: "orchard"}
	bindings := map[string]string{}
	for i, binding := range []string{"bind-a", "bind-a2", "bind-b", "bind-c", "PRIVATE-BINDING", ""} {
		id := fmt.Sprintf("id-%d", i)
		line.Agents = append(line.Agents, plantAgent{id: id, Label: fmt.Sprintf("agent-%d", 10-i)})
		bindings[id] = binding
	}
	return s, &plantCensus{Total: &total, Lines: []*plantLine{line}}, bindings
}

func feedUsage(t *testing.T, s *swarmServer, at time.Time, answer string) {
	t.Helper()
	o, err := parseSwarmUsage(strings.NewReader(answer))
	if err != nil {
		t.Fatal(err)
	}
	o.ObservedAt = at
	s.usage.mu.Lock()
	s.usage.keepLocked(&o)
	s.usage.mu.Unlock()
}

func failUsage(s *swarmServer, at time.Time, reason string) {
	o := swarmUsageObservation{ObservedAt: at, failed: true, reason: reason}
	s.usage.mu.Lock()
	s.usage.keepLocked(&o)
	s.usage.mu.Unlock()
}

func quotaRowNamed(t *testing.T, q factoryQuota, name string) quotaRow {
	t.Helper()
	for _, r := range q.Rows {
		if r.Name == name {
			return r
		}
	}
	t.Fatalf("no row %q in %+v", name, q.Rows)
	return quotaRow{}
}

func TestUsagePercentIsValidOnlyFromZeroToHundred(t *testing.T) {
	for raw, want := range map[string]string{
		"0": "", "12": "", "100": "", "96.917": "", "100.0": "",
		"-3": "invalid", "104": "invalid", "100.5": "invalid", `"12"`: "invalid", "1e1": "invalid", "012": "invalid", "true": "invalid", "[12]": "invalid", "null": "invalid", "": "invalid",
	} {
		if _, got := usageLeft(json.RawMessage(raw), "observed"); got != want {
			t.Errorf("observed %q = %q, want %q", raw, got, want)
		}
	}
	// A value that the service itself calls unknown is no reading, valid or not.
	for _, raw := range []string{"null", "50", "-3"} {
		if _, got := usageLeft(json.RawMessage(raw), "unknown"); got != "none" {
			t.Errorf("unknown %q = %q", raw, got)
		}
	}
}

func TestQuotaRowsWordEachWindowByTheProvidersValues(t *testing.T) {
	now := time.Date(2026, 11, 29, 14, 26, 0, 0, time.UTC)
	week, day := 7*24*time.Hour, 24*time.Hour
	answer := quotaAnswer(now.Add(-4*time.Minute),
		quotaAccount("acct-a", "fresh",
			quotaWindow(604800, "62", now.Add(week/2), `,"applicability":{"state":"known","kind":"provider_pool","ids":["pool:weekly"]}`),
			quotaWindow(18000, "16", now.Add(time.Hour), ""),
			quotaWindow("null", "39", now.Add(day), ""),
			quotaWindow(604800, "104", now.Add(day), ""),
			quotaWindow(604800, "-3", now.Add(day), ""),
			quotaWindow(604800, "null", now.Add(day), ""),
			// Its window reset after this reading: historic, never the least.
			quotaWindow(18000, "4", now.Add(-36*time.Minute), "")),
		quotaAccount("acct-b", "fresh", quotaWindow(604800, "12.9", now.Add(5*day), "")),
		quotaAccount("acct-x", "fresh", quotaWindow(604800, "91", time.Time{}, ""), quotaWindow(604800, "15", now.Add(day), ""), quotaWindow(604800, "14.99", now.Add(day), ""), quotaWindow(604800, "13", now.Add(day), `,"freshness":"stale"`)))
	s, census, bindings := quotaServer(t, now, answer)
	q := s.factoryQuota(census, bindings, now)
	if q.Source.Status != "live" || q.Source.Reason != "" || q.Source.Read == nil {
		t.Fatalf("source = %+v", q.Source)
	}
	// AC-54, AC-86: every agent of the census is under one subscription or
	// under "not known"; a subscription with no row of the service stays.
	counted := len(q.Unknown)
	for _, r := range q.Rows {
		counted += len(r.Agents)
	}
	if counted != *census.Total || fmt.Sprint(q.Unknown) != "[agent-5 agent-6]" {
		t.Fatalf("agents by subscription = %d of %d, unknown %v", counted, *census.Total, q.Unknown)
	}
	a, b, c, x := quotaRowNamed(t, q, "Team A"), quotaRowNamed(t, q, "Team B"), quotaRowNamed(t, q, "Team C"), quotaRowNamed(t, q, "acct-x")
	if fmt.Sprint(a.Agents) != "[agent-9 agent-10]" || a.Harness != "claude" || a.Reading != "fresh" || !a.At.Equal(now.Add(-4*time.Minute)) {
		t.Fatalf("Team A = %+v", a)
	}
	if c.Reading != "none" || len(c.Windows) != 0 || fmt.Sprint(c.Agents) != "[agent-7]" {
		t.Fatalf("a subscription with no row of the service = %+v", c)
	}
	if !x.Unmapped || len(x.Agents) != 0 || x.Windows[0].Resets != nil {
		t.Fatalf("an account outside the map = %+v", x)
	}
	// The limit is under 15% left: exactly 15 is not low. A window that the
	// provider calls stale is old inside a fresh account.
	if x.Windows[1].Low || !x.Windows[2].Low || *x.Windows[2].Left != 14 || x.Windows[3].State != "old" || x.Windows[3].Low {
		t.Fatalf("at the limit: %+v", x.Windows[1:])
	}
	states := ""
	for _, w := range a.Windows {
		states += w.State + " "
	}
	if states != "fresh fresh fresh invalid invalid none historic " {
		t.Fatalf("states = %s", states)
	}
	weekly, five, unnamed, historic := a.Windows[0], a.Windows[1], a.Windows[2], a.Windows[6]
	if weekly.Window != "weekly window" || *weekly.Used != 38 || *weekly.Left != 62 || weekly.Low || *weekly.Passed != 50 || weekly.Covers != "pool:weekly (provider pool)" {
		t.Fatalf("weekly = %+v", weekly)
	}
	// AC-20: 16% left is not low; 12% left is.
	if five.Window != "5-hour window" || five.Low || *five.Left != 16 || *five.Passed != 80 {
		t.Fatalf("five hours = %+v", five)
	}
	if low := b.Windows[0]; !low.Low || *low.Left != 12 || *low.Used != 88 {
		t.Fatalf("12.9%% left = %+v", low)
	}
	// AC-54: a window that the service does not name keeps its number and
	// has no share of time passed.
	if unnamed.Window != "" || *unnamed.Left != 39 || unnamed.Passed != nil || unnamed.Covers != "" {
		t.Fatalf("unnamed = %+v", unnamed)
	}
	if a.Windows[3].Left != nil || a.Windows[4].Used != nil || a.Windows[5].Left != nil {
		t.Fatalf("a reading that is not valid shows no number: %+v", a.Windows[3:6])
	}
	if historic.Low || historic.Passed != nil || *historic.Left != 4 {
		t.Fatalf("historic = %+v", historic)
	}
	// AC-82, AC-86: the measure is the valid fresh window with the least left.
	if q.Least == nil || q.Least.Name != "Team B" || q.Least.Used != 88 || q.Least.Window != "weekly window" || !q.Least.Low || !q.Least.At.Equal(now.Add(-4*time.Minute)) || q.plantPreview().Least.At != nil || q.plantPreview().Source.Read != nil || q.Least.At == nil {
		t.Fatalf("least = %+v", q.Least)
	}
	body, _ := json.Marshal(q)
	for _, private := range []string{"PRIVATE", "bind-a", "acct-a", "acct-b"} {
		if strings.Contains(string(body), private) {
			t.Fatalf("%q left the server: %s", private, body)
		}
	}

	// AC-19: past the provider's own stale_after_seconds a reading is old.
	later := now.Add(7 * time.Minute)
	feedUsage(t, s, later, answer)
	old := s.factoryQuota(census, bindings, later)
	if old.Source.Status != "live" || old.Least != nil {
		t.Fatalf("an old reading is not the least: %+v %+v", old.Source, old.Least)
	}
	for _, r := range old.Rows {
		if r.Reading == "fresh" {
			t.Fatalf("row %s is fresh at %v", r.Name, later.Sub(*r.At))
		}
		for _, w := range r.Windows {
			if w.State == "fresh" || w.Low || w.Passed != nil {
				t.Fatalf("old window %+v of %s", w, r.Name)
			}
		}
	}
	if w := quotaRowNamed(t, old, "Team B").Windows[0]; w.State != "old" || *w.Left != 12 {
		t.Fatalf("an old reading keeps its number in words: %+v", w)
	}
	// The provider's word alone makes a reading old, also a recent one.
	feedUsage(t, s, now, quotaAnswer(now.Add(-time.Minute), quotaAccount("acct-b", "stale", quotaWindow(604800, "5", now.Add(day), ""))))
	if stale := s.factoryQuota(census, bindings, now); stale.Least != nil || quotaRowNamed(t, stale, "Team B").Reading != "old" {
		t.Fatalf("stale by the provider = %+v", stale)
	}
	// An invalid census counts nobody and keeps the readings.
	bad := plantCensus{Invalid: "Census not valid"}
	if got := s.factoryQuota(&bad, bindings, now); !got.Invalid || len(got.Unknown) != 0 || len(got.Rows) != 3 {
		t.Fatalf("invalid census = %+v", got)
	}
}

func TestQuotaReaderFailsAndReturnsAlone(t *testing.T) {
	now := time.Date(2026, 11, 29, 14, 0, 0, 0, time.UTC)
	answer := func(at time.Time, left string) string {
		return quotaAnswer(at, quotaAccount("acct-a", "fresh", quotaWindow(604800, left, at.Add(48*time.Hour), "")))
	}
	s, census, bindings := quotaServer(t, now, answer(now.Add(-time.Minute), "9"))
	total := int64(41200000)
	feedTokens(s, swarmTokenObservation{ObservedAt: now, generated: now, found: true, total: total, fidelities: []string{"exact"}})
	if q := s.factoryQuota(census, bindings, now); !q.Least.Low || q.Rows[0].Windows[0].State != "fresh" {
		t.Fatalf("before the failure: %+v", q)
	}
	// One missed read changes nothing.
	failUsage(s, now.Add(time.Minute), hostUnreached)
	if q := s.factoryQuota(census, bindings, now.Add(time.Minute+time.Second)); q.Source.Status != "live" || q.Least == nil || !q.Least.Low {
		t.Fatalf("one missed read: %+v", q.Source)
	}
	failUsage(s, now.Add(2*time.Minute), hostTimedOut)
	at := now.Add(3 * time.Minute)
	q := s.factoryQuota(census, bindings, at)
	if q.Source.Status != "not readable" || q.Source.Reason != hostTimedOut || !q.Source.Failed.Equal(now.Add(time.Minute)) || !q.Source.Read.Equal(now) {
		t.Fatalf("failed source = %+v", q.Source)
	}
	// AC-87: a last good value has no mark for low, is in no fresh state and
	// keeps its agents. The measure stays, as the last good one.
	w := q.Rows[0].Windows[0]
	if w.State != "old" || w.Low || w.Passed != nil || *w.Left != 9 || len(q.Rows[0].Agents) != 2 || q.Least == nil || q.Least.Low || q.Least.Left != 9 {
		t.Fatalf("last good = %+v, least %+v", w, q.Least)
	}
	// The tokens were read after the quota reader failed. They stay as read.
	later := swarmTokenObservation{ObservedAt: at, generated: at, found: true, total: total + 5, fidelities: []string{"exact"}}
	feedTokens(s, later)
	if tk := s.factoryTokens(at); tk.Source.Status != "live" || *tk.Total != total+5 || !tk.Until.Equal(at) {
		t.Fatalf("tokens while quota is failed = %+v", tk)
	}
	// The quota reader returns alone, with its own fresh reading.
	feedUsage(t, s, at, answer(at, "40"))
	back := s.factoryQuota(census, bindings, at)
	if back.Source.Status != "live" || back.Source.Failed != nil || back.Least.Left != 40 || back.Rows[0].Windows[0].State != "fresh" {
		t.Fatalf("restored = %+v", back)
	}
	if tk := s.factoryTokens(at); *tk.Total != total+5 {
		t.Fatalf("tokens changed with the quota reader: %+v", tk)
	}

	// The tokens fail alone: the last good total stays, dated; quota is as read.
	failTokens(s, at.Add(5*time.Minute), hostRefused)
	if tk := s.factoryTokens(at.Add(10 * time.Minute)); tk.Source.Status != "live" {
		t.Fatalf("tokens within their deadline: %+v", tk.Source)
	}
	gone := at.Add(16 * time.Minute)
	feedUsage(t, s, gone, answer(gone, "40"))
	tk := s.factoryTokens(gone)
	if tk.Source.Status != "not readable" || tk.Source.Reason != hostRefused || !tk.Source.Failed.Equal(at.Add(5*time.Minute)) || *tk.Total != total+5 || !tk.Until.Equal(at) {
		t.Fatalf("failed tokens = %+v", tk)
	}
	if q := s.factoryQuota(census, bindings, gone); q.Source.Status != "live" || q.Least.Left != 40 {
		t.Fatalf("quota while tokens are failed = %+v", q.Source)
	}
	// A reader that never had a good read has nothing to show.
	empty, _, _ := quotaServer(t, now, "")
	if q := empty.factoryQuota(census, bindings, now); q.Source.Status != "waiting" || q.Least != nil || len(q.Rows) != 3 {
		t.Fatalf("before the first read = %+v", q)
	}
	failUsage(empty, now, hostInvalid)
	if q := empty.factoryQuota(census, bindings, now); q.Source.Status != "not readable" || q.Source.Reason != hostInvalid || q.Source.Read != nil {
		t.Fatalf("never read = %+v", q.Source)
	}
	// No target in the configuration: the source says so and reads nothing.
	unset := &swarmServer{}
	if q := unset.factoryQuota(census, bindings, now); q.Source.Status != hostNotSetUp || len(q.Unknown) != 6 {
		t.Fatalf("not set up = %+v", q)
	}
	if tk := unset.factoryTokens(now); tk.Source.Status != hostNotSetUp || tk.Total != nil {
		t.Fatalf("tokens not set up = %+v", tk)
	}
}

func feedTokens(s *swarmServer, o swarmTokenObservation) {
	s.tokens.mu.Lock()
	s.tokens.keepLocked(&o)
	s.tokens.mu.Unlock()
}

func failTokens(s *swarmServer, at time.Time, reason string) {
	feedTokens(s, swarmTokenObservation{ObservedAt: at, failed: true, reason: reason})
}

func tokenAnswer(generated time.Time, zone string, days ...string) string {
	return fmt.Sprintf(`{"schema_version":"token-dashboard.daily-burn.v1","source_roots":["PRIVATE-ROOT"],"days":[%s],"timezone":%q,"generated_at":%q}`, strings.Join(days, ","), zone, generated.UTC().Format(time.RFC3339Nano))
}

func tokenDayRow(date string, total any, more string) string {
	return fmt.Sprintf(`{"date":%q,"total_tokens":%v,"fidelities":["exact","scraped"],"coverage_status":"live","evidence":[{"note":"PRIVATE-EVIDENCE"}],"refs":[{"session_id":"PRIVATE-REF"}],"drivers":[{"driver":"PRIVATE-DRIVER","total_tokens":1}],"hours":[{"hour":0,"total_tokens":7,"lanes":{"PRIVATE-LANE":{"total_tokens":7}}}]%s}`, date, total, more)
}

func TestTokenAnswerGivesTheCountOfTheUTCDay(t *testing.T) {
	at := time.Date(2026, 11, 29, 22, 26, 0, 0, time.UTC)
	// The keys of the answer may come in any order, and the days are many.
	padding := strings.Repeat(tokenDayRow("2026-01-01", 5, "")+",", 300)
	o, err := parseSwarmTokens(strings.NewReader(tokenAnswer(at, "Etc/UTC", padding+tokenDayRow("2026-11-28", 999, ""), tokenDayRow("2026-11-29", 41200000, ""))))
	if err != nil || !o.found || o.total != 41200000 || fmt.Sprint(o.fidelities) != "[exact scraped]" || o.coverage != "live" || !o.generated.Equal(at) {
		t.Fatalf("answer = %+v, %v", o, err)
	}
	s := &swarmServer{tokens: newSwarmTokenLoop(nil, tokenInterval, tokenDeadline), tokenPage: "https://usage.example.invalid/"}
	o.ObservedAt = at.Add(time.Minute)
	feedTokens(s, o)
	tk := s.factoryTokens(at.Add(2 * time.Minute))
	// AC-55: the period is the UTC day so far, with the age of the count.
	if tk.Source.Status != "live" || *tk.Total != 41200000 || !tk.From.Equal(time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)) || !tk.Until.Equal(at) || tk.Page == "" {
		t.Fatalf("tokens = %+v", tk)
	}
	body, _ := json.Marshal(tk)
	if strings.Contains(string(body), "PRIVATE") {
		t.Fatalf("text of the service left the server: %s", body)
	}
	// A count that the service has not renewed is old by its own time, also
	// when the read itself is new.
	o.ObservedAt = at.Add(20 * time.Minute)
	feedTokens(s, o)
	if stale := s.factoryTokens(at.Add(20 * time.Minute)); stale.Source.Status != "old" || stale.Source.Reason != hostTooOld || !stale.Source.Failed.Equal(at.Add(tokenDeadline)) || *stale.Total != 41200000 {
		t.Fatalf("an old count = %+v", stale)
	}
	// Just after midnight the service may have no row for the new day.
	missing, err := parseSwarmTokens(strings.NewReader(tokenAnswer(at.Add(2*time.Hour), "UTC", tokenDayRow("2026-11-29", 41200000, ""))))
	if err != nil || missing.found {
		t.Fatalf("missing day = %+v, %v", missing, err)
	}
	missing.ObservedAt = at.Add(2 * time.Hour)
	feedTokens(s, missing)
	if tk := s.factoryTokens(at.Add(2 * time.Hour)); !tk.Missing || tk.Total != nil || tk.Source.Status != "live" {
		t.Fatalf("no row for the day = %+v", tk)
	}
	for name, answer := range map[string]string{
		"another zone":      tokenAnswer(at, "America/Los_Angeles", tokenDayRow("2026-11-29", 1, "")),
		"another schema":    strings.Replace(tokenAnswer(at, "UTC", tokenDayRow("2026-11-29", 1, "")), "daily-burn.v1", "daily-burn.v2", 1),
		"a negative total":  tokenAnswer(at, "UTC", tokenDayRow("2026-11-29", -1, "")),
		"a total as text":   tokenAnswer(at, "UTC", tokenDayRow("2026-11-29", `"41"`, "")),
		"a fraction":        tokenAnswer(at, "UTC", tokenDayRow("2026-11-29", 1.5, "")),
		"the day twice":     tokenAnswer(at, "UTC", tokenDayRow("2026-11-29", 1, ""), tokenDayRow("2026-11-29", 2, "")),
		"a date as text":    tokenAnswer(at, "UTC", tokenDayRow("PRIVATE-DATE", 1, "")),
		"fidelity as text":  tokenAnswer(at, "UTC", strings.Replace(tokenDayRow("2026-11-29", 1, ""), `"scraped"`, `"PRIVATE FIDELITY"`, 1)),
		"coverage as text":  tokenAnswer(at, "UTC", strings.Replace(tokenDayRow("2026-11-29", 1, ""), `"live"`, `"PRIVATE COVERAGE"`, 1)),
		"no days":           `{"schema_version":"token-dashboard.daily-burn.v1","timezone":"UTC","generated_at":"2026-11-29T22:26:00Z"}`,
		"not an object":     `[]`,
		"cut in the middle": tokenAnswer(at, "UTC", tokenDayRow("2026-11-29", 1, ""))[:200],
	} {
		if got, err := parseSwarmTokens(strings.NewReader(answer)); err == nil {
			t.Errorf("%s was accepted: %+v", name, got)
		}
	}
}

func TestUsageAnswerIsRefusedWhole(t *testing.T) {
	now := time.Now()
	good := quotaAnswer(now, quotaAccount("acct-a", "fresh", quotaWindow(604800, "50", now.Add(time.Hour), "")))
	if o, err := parseSwarmUsage(strings.NewReader(good)); err != nil || o.staleAfter != 10*time.Minute || len(o.accounts) != 1 {
		t.Fatalf("good answer: %+v, %v", o, err)
	}
	for name, answer := range map[string]string{
		"another schema":    strings.Replace(good, "observations/1", "observations/2", 1),
		"no stale rule":     strings.Replace(good, `"stale_after_seconds":600,`, "", 1),
		"a stale rule of 0": strings.Replace(good, `"stale_after_seconds":600`, `"stale_after_seconds":0`, 1),
		"no accounts":       `{"schema":"agent-usage-quota-observations/1","stale_after_seconds":600}`,
		"an account twice":  quotaAnswer(now, quotaAccount("acct-a", "fresh"), quotaAccount("acct-a", "fresh")),
		"a name as text":    quotaAnswer(now, quotaAccount("PRIVATE ACCOUNT <b>", "fresh")),
		"not JSON":          "PRIVATE-ERROR-PAGE",
	} {
		if got, err := parseSwarmUsage(strings.NewReader(answer)); err == nil {
			t.Errorf("%s was accepted: %+v", name, got)
		}
	}
	// An account with no reading has no windows and is not available.
	o, err := parseSwarmUsage(strings.NewReader(`{"schema":"agent-usage-quota-observations/1","stale_after_seconds":600,"accounts":[{"account_id":"acct-a","freshness":"unavailable","observed_at":null,"windows":[]}]}`))
	if err != nil || o.accounts["acct-a"].available {
		t.Fatalf("unavailable account: %+v, %v", o, err)
	}
}

// Each failure of a read becomes one reason of the closed list. No text of
// the service or of the error reaches the observation.
func TestHostReadMapsEachFailureToAFixedReason(t *testing.T) {
	var mode string
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode {
		case "refused":
			http.Error(w, "PRIVATE-ERROR-TEXT", http.StatusForbidden)
		case "redirect":
			http.Redirect(w, r, "http://127.0.0.1:1/PRIVATE-ELSEWHERE", http.StatusFound)
		case "slow":
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
		case "large":
			_, _ = io.WriteString(w, `{"pad":"`+strings.Repeat("x", 4096)+`"}`)
		case "invalid":
			_, _ = io.WriteString(w, "PRIVATE-ERROR-TEXT")
		default:
			_, _ = io.WriteString(w, `{"ok":true}`)
		}
	}))
	defer service.Close()
	parse := func(r io.Reader) error {
		var v map[string]any
		return json.NewDecoder(r).Decode(&v)
	}
	for _, c := range []struct{ mode, want string }{{"", ""}, {"refused", hostRefused}, {"redirect", hostRefused}, {"slow", hostTimedOut}, {"large", hostTooLarge}, {"invalid", hostInvalid}} {
		mode = c.mode
		if got := readSwarmHost(context.Background(), service.URL, 1024, 300*time.Millisecond, parse); got != c.want {
			t.Errorf("%s = %q, want %q", c.mode, got, c.want)
		}
	}
	target := service.URL
	service.Close()
	if got := readSwarmHost(context.Background(), target, 1024, time.Second, parse); got != hostUnreached {
		t.Errorf("a closed port = %q", got)
	}
	// The readers keep the reason and nothing else of a failed read.
	if o := newSwarmUsageReader(target)(context.Background()); !o.failed || o.reason != hostUnreached || o.accounts != nil || o.ObservedAt.IsZero() {
		t.Errorf("usage reader on a closed port = %+v", o)
	}
	if o := newSwarmTokenReader(target)(context.Background()); !o.failed || o.reason != hostUnreached || o.found {
		t.Errorf("token reader on a closed port = %+v", o)
	}
}

func TestHostReadersReadTheirServices(t *testing.T) {
	now := time.Now().UTC()
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
			http.Error(w, "refused", http.StatusBadRequest)
			return
		}
		if r.URL.Path == "/quota" {
			_, _ = io.WriteString(w, quotaAnswer(now, quotaAccount("acct-a", "fresh", quotaWindow(604800, "50", now.Add(time.Hour), ""))))
			return
		}
		_, _ = io.WriteString(w, tokenAnswer(now, "Etc/UTC", tokenDayRow(now.Format("2006-01-02"), 77, "")))
	}))
	defer service.Close()
	if o := newSwarmUsageReader(service.URL + "/quota")(context.Background()); o.failed || len(o.accounts["acct-a"].windows) != 1 || o.ObservedAt.IsZero() {
		t.Fatalf("usage = %+v", o)
	}
	if o := newSwarmTokenReader(service.URL + "/tokens")(context.Background()); o.failed || !o.found || o.total != 77 {
		t.Fatalf("tokens = %+v", o)
	}
}

func TestHostTargetsAndUsagePagesAreChecked(t *testing.T) {
	for target, want := range map[string]bool{
		"http://127.0.0.1:8796/api/machine/quotas/v1": true,
		"http://localhost:3002/api/daily-burn":        true,
		"http://[::1]:3002/api/daily-burn?days=2":     true,
		"https://127.0.0.1:8796/":                     false,
		"http://user:secret@127.0.0.1:8796/":          false,
		"http://192.168.1.92:8796/":                   false,
		"http://example.invalid/":                     false,
		"http://127.0.0.1:8796/#part":                 false,
		"file:///etc/passwd":                          false,
		"":                                            false,
	} {
		if got := validSwarmHostTarget(target); got != want {
			t.Errorf("target %q = %v", target, got)
		}
	}
	for page, want := range map[string]bool{
		"":                                     true,
		"https://usage.example.invalid/":       true,
		"http://127.0.0.1:8796/":               true,
		"http://usage.example.invalid/":        false,
		"https://user@usage.example.invalid/":  false,
		"https://usage.example.invalid/?t=1":   false,
		"https://usage.example.invalid/#token": false,
		"https://usage.example.invalid/{id}":   false,
		"javascript:alert(1)":                  false,
	} {
		if got := validSwarmUsagePage(page); got != want {
			t.Errorf("page %q = %v", page, got)
		}
	}
}

func TestSubscriptionMapIsCheckedAtStart(t *testing.T) {
	entry := func(name, account, bindings string) string {
		return fmt.Sprintf(`{"name":%q,"account":%q,"harness":"claude","bindings":[%s]}`, name, account, bindings)
	}
	file := func(entries ...string) []byte {
		return []byte(`{"schema":"cairn.swarm-subscriptions/1","subscriptions":[` + strings.Join(entries, ",") + `]}`)
	}
	subs, err := parseSwarmSubscriptions(file(entry("Team A", "acct-a", `"one","two"`), entry("Team B (shared)", "acct-b", "")))
	if err != nil || len(subs.list) != 2 || subs.binding["two"] != 0 {
		t.Fatalf("map = %+v, %v", subs, err)
	}
	s := &swarmServer{subscriptions: subs}
	if s.subscriptionOf("one") != "Team A" || s.subscriptionOf("three") != "" || s.subscriptionOf("") != "" || (&swarmServer{}).subscriptionOf("one") != "" {
		t.Fatal("subscription of a binding")
	}
	for name, data := range map[string][]byte{
		"a binding twice":   file(entry("Team A", "acct-a", `"one"`), entry("Team B", "acct-b", `"one"`)),
		"a name twice":      file(entry("Team A", "acct-a", ""), entry("Team A", "acct-b", "")),
		"an account twice":  file(entry("Team A", "acct-a", ""), entry("Team B", "acct-a", "")),
		"a name with marks": file(entry("<b>Team</b>", "acct-a", "")),
		"an empty binding":  file(entry("Team A", "acct-a", `""`)),
		"another schema":    []byte(`{"schema":"cairn.swarm-subscriptions/2","subscriptions":[]}`),
		"an unknown field":  []byte(`{"schema":"cairn.swarm-subscriptions/1","subscriptions":[],"token":"PRIVATE"}`),
		"not JSON":          []byte("Team A = acct-a"),
	} {
		if got, err := parseSwarmSubscriptions(data); err == nil {
			t.Errorf("%s was accepted: %+v", name, got)
		}
	}
}

func TestQuotaWindowNames(t *testing.T) {
	for d, want := range map[time.Duration]string{
		5 * time.Hour: "5-hour window", 24 * time.Hour: "daily window", 7 * 24 * time.Hour: "weekly window", 30 * 24 * time.Hour: "30-day window",
		0: "", 90 * time.Minute: "", -time.Hour: "",
	} {
		if got := quotaWindowName(d); got != want {
			t.Errorf("%v = %q, want %q", d, got, want)
		}
	}
}
