package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Quota and tokens come from two services of the host, each read on loopback
// by its own reader with its own age and status (N5 of the factory design).
// The subscription of a session comes from a map of this server (N7). Nothing
// that is read here is written to the store, and no text of a service goes to
// the page: names are checked against a pattern, numbers against a range, and
// an error becomes one code of a closed list.
const (
	usageSchema   = "agent-usage-quota-observations/1"
	tokenSchema   = "token-dashboard.daily-burn.v1"
	usageInterval = time.Minute
	tokenInterval = 5 * time.Minute
	// A reader is not live after two missed reads.
	usageDeadline = 2*usageInterval + 10*time.Second
	tokenDeadline = 15 * time.Minute
	// tokenAgeDeadline bounds the age of the token service's own generated_at,
	// apart from the reader's deadline. Over the week before 2026-12-18 the
	// service's ingest interval reached 459.92 s, and two intervals 628.16 s.
	// Two of the longest intervals, one read interval and the read timeout
	// give 2*460 + 300 + 15 = 1,235 s, rounded up to the minute (CAIRN-943).
	tokenAgeDeadline = 21 * time.Minute
	usageTimeout     = 5 * time.Second
	tokenTimeout     = 15 * time.Second
	usageLimit       = 1 << 20
	// The token service sends every day that it keeps, with its hours.
	tokenLimit = 128 << 20
	quotaLow   = 15
	// The clock of a service on this host may run a little ahead of a read.
	tokenClockSlack = time.Minute
)

// The closed list of reasons of section 4. An error that fits none has no
// reason: the source is "not readable".
const (
	hostNotSetUp  = "not set up"
	hostUnreached = "not reachable"
	hostTimedOut  = "timed out"
	hostRefused   = "refused"
	hostInvalid   = "answer not valid"
	hostTooLarge  = "answer too large"
	hostTooOld    = "reading too old"
)

// hostSource is the state of one reader: a fixed word, one fixed reason, the
// time of its last good read and the time since which it has failed.
type hostSource struct {
	Status string     `json:"status"`
	Reason string     `json:"reason,omitempty"`
	Read   *time.Time `json:"read,omitempty"`
	Failed *time.Time `json:"failed,omitempty"`
}

func (h hostSource) toMinute() hostSource {
	if h.Read != nil {
		read := h.Read.Truncate(time.Minute)
		h.Read = &read
	}
	return h
}

type usageWindow struct {
	duration time.Duration // zero: the service does not name the window
	left     float64
	value    string // "", "none" or "invalid"
	resets   time.Time
	pending  bool // the service waits for a reading after a reset
	stale    bool
	covers   string
}

type usageAccount struct {
	observed  time.Time
	fresh     bool
	available bool
	windows   []usageWindow
}

type swarmUsageObservation struct {
	ObservedAt time.Time
	reason     string
	failed     bool
	staleAfter time.Duration
	order      []string
	accounts   map[string]usageAccount
}

type swarmTokenObservation struct {
	ObservedAt time.Time
	reason     string
	failed     bool
	generated  time.Time
	found      bool
	total      int64
	fidelities []string
	coverage   string
}

func newSwarmHostLoop[T any](read func(context.Context) T, observed func(*T) *time.Time, failed func(*T) bool, interval, deadline time.Duration) *swarmLoop[T] {
	return &swarmLoop[T]{read: read, observed: observed, good: func(o *T) bool { return !failed(o) }, interval: interval, staleAfter: deadline, arrived: make(chan struct{})}
}

func newSwarmUsageLoop(read func(context.Context) swarmUsageObservation, interval, deadline time.Duration) *swarmLoop[swarmUsageObservation] {
	return newSwarmHostLoop(read, func(o *swarmUsageObservation) *time.Time { return &o.ObservedAt }, func(o *swarmUsageObservation) bool { return o.failed }, interval, deadline)
}

func newSwarmTokenLoop(read func(context.Context) swarmTokenObservation, interval, deadline time.Duration) *swarmLoop[swarmTokenObservation] {
	return newSwarmHostLoop(read, func(o *swarmTokenObservation) *time.Time { return &o.ObservedAt }, func(o *swarmTokenObservation) bool { return o.failed }, interval, deadline)
}

// hostSourceOf gives the last good observation of a reader and its state. A
// reader stays live through one missed read. After the deadline it is "not
// readable" when its newest read failed, and "old" when no read came at all.
func hostSourceOf[T any](l *swarmLoop[T], now time.Time, reason func(*T) string) (*T, hostSource) {
	if l == nil {
		return nil, hostSource{Status: hostNotSetUp, Reason: hostNotSetUp}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.latest == nil {
		return nil, hostSource{Status: "waiting"}
	}
	var good *T
	source := hostSource{}
	if l.lastGood != nil {
		copy := *l.lastGood
		good = &copy
		at := *l.observed(l.lastGood)
		source.Read = &at
		if now.Sub(at) <= l.staleAfter {
			source.Status = "live"
			return good, source
		}
	}
	if l.failedSince.IsZero() {
		// A loop reads only while a page is open. After a pause its first
		// read is awaited: an old reading from before the pause is no fault.
		if l.observed(l.latest).Before(l.started) && now.Sub(l.started) <= l.staleAfter {
			return nil, hostSource{Status: "waiting"}
		}
		// No read failed: the loop gave nothing new within its deadline.
		source.Status, source.Reason = "old", hostTooOld
		since := l.observed(l.latest).Add(l.staleAfter)
		source.Failed = &since
		return good, source
	}
	source.Status, source.Reason = "not readable", reason(l.latest)
	since := l.failedSince
	source.Failed = &since
	return good, source
}

func usageReason(o *swarmUsageObservation) string { return o.reason }

// validSwarmHostTarget admits a target of a host reader: plain http on
// loopback, with no user name and no fragment.
func validSwarmHostTarget(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.User != nil || u.Opaque != "" || u.Fragment != "" || strings.ContainsAny(raw, "#\\ ") {
		return false
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
			return false
		}
	} else if strings.HasSuffix(u.Host, ":") {
		return false
	}
	host := u.Hostname()
	ip := net.ParseIP(host)
	return strings.EqualFold(host, "localhost") || ip != nil && ip.IsLoopback()
}

// validSwarmUsagePage admits the address of a usage page of the host, by the
// rule of the links out: https, or http for the host's own name or loopback.
func validSwarmUsagePage(raw string) bool {
	if raw == "" {
		return true
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Hostname() == "" || u.Opaque != "" || strings.ContainsAny(raw, "?#\\{} ") {
		return false
	}
	name, _ := os.Hostname()
	return u.Scheme == "https" || u.Scheme == "http" && (strings.EqualFold(u.Hostname(), name) || u.Hostname() == "localhost" || net.ParseIP(u.Hostname()).IsLoopback())
}

var errHostTooLarge = errors.New("answer too large")

// hostAnswerEnds refuses an answer that goes on after its one JSON value.
func hostAnswerEnds(dec *json.Decoder) error {
	if _, err := dec.Token(); err != io.EOF {
		if err != nil {
			return err
		}
		return errors.New("answer not valid")
	}
	return nil
}

type hostLimitReader struct {
	r    io.Reader
	left int64
}

func (l *hostLimitReader) Read(p []byte) (int, error) {
	if l.left <= 0 {
		return 0, errHostTooLarge
	}
	if int64(len(p)) > l.left {
		p = p[:l.left]
	}
	n, err := l.r.Read(p)
	l.left -= int64(n)
	return n, err
}

// The readers follow no redirect and use no proxy: the target is the one
// that the configuration names.
var swarmHostClient = &http.Client{
	Transport:     &http.Transport{Proxy: nil, DisableKeepAlives: true, ResponseHeaderTimeout: tokenTimeout},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// readSwarmHost gets one answer of a host service and hands its body, capped,
// to the parser. It returns a reason of the closed list, or "" for success.
func readSwarmHost(ctx context.Context, target string, limit int64, timeout time.Duration, parse func(io.Reader) error) string {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return hostNotSetUp
	}
	request.Header.Set("Accept", "application/json")
	response, err := swarmHostClient.Do(request)
	if err != nil {
		if ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) {
			return hostTimedOut
		}
		var slow net.Error
		if errors.As(err, &slow) && slow.Timeout() {
			return hostTimedOut
		}
		return hostUnreached
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return hostRefused
	}
	err = parse(&hostLimitReader{r: response.Body, left: limit})
	switch {
	case err == nil:
		return ""
	case errors.Is(err, errHostTooLarge):
		return hostTooLarge
	case ctx.Err() != nil:
		return hostTimedOut
	}
	return hostInvalid
}

var (
	usageAccountName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	usageSelector    = regexp.MustCompile(`^[a-z0-9][a-z0-9:._-]{0,63}$`)
	usagePercent     = regexp.MustCompile(`^(0|[1-9][0-9]{0,2})(\.[0-9]{1,12})?$`)
	tokenWord        = regexp.MustCompile(`^[a-z][a-z_]{0,23}$`)
	tokenDay         = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)
)

var usageKinds = map[string]string{"provider_pool": "provider pool", "model_family": "model family", "surface": "surface", "feature": "feature"}

// A percent is valid when it is a plain number from 0 to 100 with no sign.
func usageLeft(raw json.RawMessage, state string) (float64, string) {
	text := strings.TrimSpace(string(raw))
	if state != "observed" || text == "" || text == "null" {
		if state == "observed" {
			return 0, "invalid"
		}
		return 0, "none"
	}
	if !usagePercent.MatchString(text) {
		return 0, "invalid"
	}
	n, err := strconv.ParseFloat(text, 64)
	if err != nil || n < 0 || n > 100 {
		return 0, "invalid"
	}
	return n, ""
}

func parseSwarmUsage(r io.Reader) (swarmUsageObservation, error) {
	var out swarmUsageObservation
	var answer struct {
		Schema     string   `json:"schema"`
		StaleAfter *float64 `json:"stale_after_seconds"`
		Accounts   *[]struct {
			ID        string  `json:"account_id"`
			Freshness string  `json:"freshness"`
			Observed  *string `json:"observed_at"`
			Windows   []struct {
				Duration      json.RawMessage `json:"duration_seconds"`
				Left          json.RawMessage `json:"remaining_percent"`
				State         string          `json:"value_state"`
				Resets        *string         `json:"resets_at"`
				ResetState    string          `json:"reset_state"`
				Freshness     string          `json:"freshness"`
				Applicability struct {
					State string   `json:"state"`
					Kind  string   `json:"kind"`
					IDs   []string `json:"ids"`
				} `json:"applicability"`
			} `json:"windows"`
		} `json:"accounts"`
	}
	dec := json.NewDecoder(r)
	if err := dec.Decode(&answer); err != nil {
		return out, err
	}
	if err := hostAnswerEnds(dec); err != nil {
		return out, err
	}
	if answer.Schema != usageSchema || answer.Accounts == nil || answer.StaleAfter == nil || *answer.StaleAfter < 1 || *answer.StaleAfter > 86400 || len(*answer.Accounts) > 64 {
		return out, errors.New("answer not valid")
	}
	out.staleAfter = time.Duration(*answer.StaleAfter * float64(time.Second))
	out.accounts = map[string]usageAccount{}
	for _, a := range *answer.Accounts {
		if _, twice := out.accounts[a.ID]; twice || !usageAccountName.MatchString(a.ID) || len(a.Windows) > 32 {
			return out, errors.New("answer not valid")
		}
		account := usageAccount{fresh: a.Freshness == "fresh", available: a.Freshness == "fresh" || a.Freshness == "stale"}
		if a.Observed != nil {
			account.observed, _ = time.Parse(time.RFC3339Nano, *a.Observed)
		}
		if account.observed.IsZero() {
			account.fresh, account.available = false, false
		}
		for _, w := range a.Windows {
			window := usageWindow{stale: w.Freshness != "fresh", pending: w.ResetState == "pending_observation"}
			window.left, window.value = usageLeft(w.Left, w.State)
			if seconds, err := strconv.ParseInt(strings.TrimSpace(string(w.Duration)), 10, 64); err == nil && seconds > 0 && seconds <= 400*86400 {
				window.duration = time.Duration(seconds) * time.Second
			}
			if w.Resets != nil {
				// A reset time that cannot be read leaves open whether the
				// window has ended, so its value is not a valid reading.
				var err error
				if window.resets, err = time.Parse(time.RFC3339Nano, *w.Resets); err != nil && window.value == "" {
					window.value = "invalid"
				}
			}
			if kind := usageKinds[w.Applicability.Kind]; w.Applicability.State == "known" && kind != "" && len(w.Applicability.IDs) > 0 && len(w.Applicability.IDs) <= 4 {
				known := true
				for _, id := range w.Applicability.IDs {
					known = known && usageSelector.MatchString(id)
				}
				if known {
					window.covers = strings.Join(w.Applicability.IDs, ", ") + " (" + kind + ")"
				}
			}
			account.windows = append(account.windows, window)
		}
		out.order = append(out.order, a.ID)
		out.accounts[a.ID] = account
	}
	return out, nil
}

// parseSwarmTokens reads the answer as a stream and keeps one small row for
// each day, so that the size of the answer is not held in memory.
func parseSwarmTokens(r io.Reader) (swarmTokenObservation, error) {
	var out swarmTokenObservation
	type day struct {
		Date       string          `json:"date"`
		Total      json.RawMessage `json:"total_tokens"`
		Fidelities []string        `json:"fidelities"`
		Coverage   string          `json:"coverage_status"`
	}
	invalid := errors.New("answer not valid")
	dec := json.NewDecoder(r)
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		if err != nil {
			return out, err
		}
		return out, invalid
	}
	var schema, zone, generated string
	var days []day
	seen := false
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return out, err
		}
		switch key {
		case "schema_version":
			err = dec.Decode(&schema)
		case "timezone":
			err = dec.Decode(&zone)
		case "generated_at":
			err = dec.Decode(&generated)
		case "days":
			if t, tErr := dec.Token(); tErr != nil || t != json.Delim('[') || seen {
				if tErr != nil {
					return out, tErr
				}
				return out, invalid
			}
			seen = true
			for dec.More() {
				var d day
				if err = dec.Decode(&d); err != nil {
					return out, err
				}
				if len(days) >= 4000 {
					return out, errHostTooLarge
				}
				days = append(days, d)
			}
			_, err = dec.Token()
		default:
			var skipped json.RawMessage
			err = dec.Decode(&skipped)
		}
		if err != nil {
			return out, err
		}
	}
	if _, err := dec.Token(); err != nil {
		return out, err
	}
	if err := hostAnswerEnds(dec); err != nil {
		return out, err
	}
	at, err := time.Parse(time.RFC3339Nano, generated)
	if err != nil || schema != tokenSchema || !seen || zone != "Etc/UTC" && zone != "UTC" {
		return out, invalid
	}
	out.generated = at.UTC()
	today := out.generated.Format("2006-01-02")
	for _, d := range days {
		if !tokenDay.MatchString(d.Date) {
			return out, invalid
		}
		if d.Date != today {
			continue
		}
		total, err := strconv.ParseInt(strings.TrimSpace(string(d.Total)), 10, 64)
		if err != nil || total < 0 || total > 1e15 || out.found || len(d.Fidelities) > 8 || d.Coverage != "" && !tokenWord.MatchString(d.Coverage) {
			return out, invalid
		}
		for _, word := range d.Fidelities {
			if !tokenWord.MatchString(word) {
				return out, invalid
			}
		}
		out.found, out.total, out.fidelities, out.coverage = true, total, d.Fidelities, d.Coverage
	}
	return out, nil
}

func newSwarmUsageReader(target string) func(context.Context) swarmUsageObservation {
	return func(ctx context.Context) swarmUsageObservation {
		var out swarmUsageObservation
		reason := readSwarmHost(ctx, target, usageLimit, usageTimeout, func(r io.Reader) (err error) {
			out, err = parseSwarmUsage(r)
			return err
		})
		if reason != "" {
			return swarmUsageObservation{ObservedAt: time.Now(), failed: true, reason: reason}
		}
		out.ObservedAt = time.Now()
		return out
	}
}

func newSwarmTokenReader(target string) func(context.Context) swarmTokenObservation {
	return func(ctx context.Context) swarmTokenObservation {
		var out swarmTokenObservation
		reason := readSwarmHost(ctx, target, tokenLimit, tokenTimeout, func(r io.Reader) (err error) {
			out, err = parseSwarmTokens(r)
			return err
		})
		now := time.Now()
		if reason == "" && out.generated.After(now.Add(tokenClockSlack)) {
			// A count dated after this moment has no age that can be shown.
			reason = hostInvalid
		}
		if reason != "" {
			return swarmTokenObservation{ObservedAt: now, failed: true, reason: reason}
		}
		out.ObservedAt = now
		return out
	}
}

// A subscription of the map: its name on the page, the account name of the
// usage service, its harness, and the bindings whose sessions use it.
type swarmSubscription struct {
	Name     string   `json:"name"`
	Account  string   `json:"account"`
	Harness  string   `json:"harness"`
	Bindings []string `json:"bindings"`
}

type swarmSubscriptions struct {
	list    []swarmSubscription
	binding map[string]int
}

var subscriptionName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._()-]{0,47}$`)

// readSwarmSubscriptions reads the map at start. It holds names and no
// credentials. A file that is not a valid map stops the start.
func readSwarmSubscriptions(path string) (*swarmSubscriptions, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, invalid("SUBSCRIPTION_MAP_NOT_READABLE")
	}
	if info.Size() > 1<<16 {
		return nil, invalid("SUBSCRIPTION_MAP_REFUSED")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, invalid("SUBSCRIPTION_MAP_NOT_READABLE")
	}
	return parseSwarmSubscriptions(data)
}

func parseSwarmSubscriptions(data []byte) (*swarmSubscriptions, error) {
	var file struct {
		Schema        string              `json:"schema"`
		Subscriptions []swarmSubscription `json:"subscriptions"`
	}
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&file); err != nil || hostAnswerEnds(dec) != nil || file.Schema != "cairn.swarm-subscriptions/1" || file.Subscriptions == nil || len(file.Subscriptions) > 64 {
		return nil, invalid("SUBSCRIPTION_MAP_REFUSED")
	}
	out := &swarmSubscriptions{list: file.Subscriptions, binding: map[string]int{}}
	// A name is shown beside account names that the map does not know, so no
	// name may read as another name, as an account or as the last row.
	names, accounts := map[string]bool{"subscription not known": true}, map[string]bool{}
	for _, s := range file.Subscriptions {
		accounts[strings.ToLower(s.Account)] = true
	}
	if len(accounts) != len(file.Subscriptions) {
		return nil, invalid("SUBSCRIPTION_MAP_REFUSED")
	}
	for i, s := range file.Subscriptions {
		name := strings.ToLower(s.Name)
		if !subscriptionName.MatchString(s.Name) || strings.HasSuffix(s.Name, " ") || !usageAccountName.MatchString(s.Account) || s.Harness != "" && !usageAccountName.MatchString(s.Harness) || names[name] || accounts[name] && name != strings.ToLower(s.Account) || len(s.Bindings) > 64 {
			return nil, invalid("SUBSCRIPTION_MAP_REFUSED")
		}
		names[name] = true
		for _, b := range s.Bindings {
			if _, twice := out.binding[b]; twice || b == "" || len(b) > 128 {
				return nil, invalid("SUBSCRIPTION_MAP_REFUSED")
			}
			out.binding[b] = i
		}
	}
	return out, nil
}

// subscriptionOf names the subscription of a binding, or "" when the map has
// no entry for it.
func (s *swarmServer) subscriptionOf(binding string) string {
	if s.subscriptions == nil {
		return ""
	}
	if i, ok := s.subscriptions.binding[binding]; ok && binding != "" {
		return s.subscriptions.list[i].Name
	}
	return ""
}

type quotaWindowView struct {
	Window string     `json:"window,omitempty"` // empty: the service does not name it
	State  string     `json:"state"`            // fresh, old, historic, invalid or none
	Used   *int       `json:"used,omitempty"`
	Left   *int       `json:"left,omitempty"`
	Low    bool       `json:"low,omitempty"`
	Resets *time.Time `json:"resets,omitempty"`
	Passed *int       `json:"passed,omitempty"`
	Covers string     `json:"covers,omitempty"`
}

type quotaRow struct {
	Name     string            `json:"name"`
	Harness  string            `json:"harness,omitempty"`
	Unmapped bool              `json:"unmapped,omitempty"`
	Agents   []string          `json:"agents"`
	Reading  string            `json:"reading"` // fresh, old or none
	At       *time.Time        `json:"at,omitempty"`
	Windows  []quotaWindowView `json:"windows,omitempty"`
}

// quotaLeast is the one usage measure: the valid fresh window with the least
// left. With a failed reader it is the last good one, and it is marked so.
type quotaLeast struct {
	Name   string     `json:"name"`
	Window string     `json:"window,omitempty"`
	Used   int        `json:"used"`
	Left   int        `json:"left"`
	Low    bool       `json:"low,omitempty"`
	At     *time.Time `json:"at,omitempty"`
	exact  float64
}

type quotaPreview struct {
	Source hostSource  `json:"source"`
	Least  *quotaLeast `json:"least,omitempty"`
}

// plantPreview is the measure as Plant shows it. It leaves out the time of
// the read and the age of the reading, which Plant does not show: a snapshot
// of Plant is sent again only when the measure itself changes. The time of
// each read goes with the tick.
func (q quotaPreview) plantPreview() *quotaPreview {
	q.Source.Read = nil
	if q.Least != nil {
		least := *q.Least
		least.At = nil
		q.Least = &least
	}
	return &q
}

type factoryQuota struct {
	quotaPreview
	Rows    []quotaRow `json:"rows"`
	Unknown []string   `json:"unknown"`
	Invalid bool       `json:"invalid,omitempty"`
	Page    string     `json:"page,omitempty"`
}

type factoryTokens struct {
	Source   hostSource `json:"source"`
	Total    *int64     `json:"total,omitempty"`
	Missing  bool       `json:"missing,omitempty"`
	From     *time.Time `json:"from,omitempty"`
	Until    *time.Time `json:"until,omitempty"`
	Fidelity []string   `json:"fidelity,omitempty"`
	Coverage string     `json:"coverage,omitempty"`
	Page     string     `json:"page,omitempty"`
}

func quotaWindowName(d time.Duration) string {
	switch {
	case d <= 0:
		return ""
	case d == 7*24*time.Hour:
		return "weekly window"
	case d == 24*time.Hour:
		return "daily window"
	case d%(24*time.Hour) == 0:
		return strconv.FormatInt(int64(d/(24*time.Hour)), 10) + "-day window"
	case d%time.Hour == 0:
		return strconv.FormatInt(int64(d/time.Hour), 10) + "-hour window"
	}
	return ""
}

func quotaLabelLess(a, b string) bool {
	x, xErr := strconv.Atoi(strings.TrimPrefix(a, "agent-"))
	y, yErr := strconv.Atoi(strings.TrimPrefix(b, "agent-"))
	if xErr == nil && yErr == nil && x != y {
		return x < y
	}
	return a < b
}

// factoryQuota places every agent of the census under one subscription or
// under "subscription not known", and words each window by the provider's own
// values. A reader that is not live gives last good readings: no window is
// fresh, low or ranked as the present least.
func (s *swarmServer) factoryQuota(c *plantCensus, bindings map[string]string, now time.Time) factoryQuota {
	good, source := hostSourceOf(s.usage, now, usageReason)
	out := factoryQuota{quotaPreview: quotaPreview{Source: source}, Rows: []quotaRow{}, Unknown: []string{}, Page: s.quotaPage}
	live := source.Status == "live"
	// Without an observation a row has no reading to word; with one, a row
	// that the service does not send says so.
	missing := "unread"
	if good != nil {
		missing = "none"
	}
	rows := map[string]int{} // account to row
	var accounts []string    // row to account
	if s.subscriptions != nil {
		for _, sub := range s.subscriptions.list {
			rows[sub.Account] = len(out.Rows)
			accounts = append(accounts, sub.Account)
			out.Rows = append(out.Rows, quotaRow{Name: sub.Name, Harness: sub.Harness, Agents: []string{}, Reading: missing})
		}
	}
	if c.Invalid != "" || c.Total == nil {
		out.Invalid = true
	} else {
		for _, l := range c.Lines {
			for _, a := range l.Agents {
				binding := bindings[a.id]
				if s.subscriptions != nil && binding != "" {
					if i, ok := s.subscriptions.binding[binding]; ok {
						out.Rows[i].Agents = append(out.Rows[i].Agents, a.Label)
						continue
					}
				}
				out.Unknown = append(out.Unknown, a.Label)
			}
		}
		sort.Slice(out.Unknown, func(i, j int) bool { return quotaLabelLess(out.Unknown[i], out.Unknown[j]) })
		for i := range out.Rows {
			agents := out.Rows[i].Agents
			sort.Slice(agents, func(a, b int) bool { return quotaLabelLess(agents[a], agents[b]) })
		}
	}
	if good == nil {
		return out
	}
	for _, id := range good.order {
		if _, mapped := rows[id]; !mapped {
			rows[id] = len(out.Rows)
			accounts = append(accounts, id)
			out.Rows = append(out.Rows, quotaRow{Name: id, Unmapped: true, Agents: []string{}, Reading: "none"})
		}
	}
	// In the order of the rows, so that equal readings rank the same way on
	// every projection.
	for i, id := range accounts {
		account, sent := good.accounts[id]
		if !sent || !account.available {
			continue
		}
		row := &out.Rows[i]
		at := account.observed
		row.At = &at
		// Whether a reading is too old comes from the provider's own values.
		// For a reader that is not live the question is asked for the moment
		// of its last good read.
		asked := now
		if !live {
			asked = good.ObservedAt
		}
		age := asked.Sub(account.observed)
		current := account.fresh && age >= 0 && age <= good.staleAfter
		row.Reading = "old"
		if current && live {
			row.Reading = "fresh"
		}
		for _, w := range account.windows {
			view := quotaWindowView{Window: quotaWindowName(w.duration), Covers: w.covers}
			if !w.resets.IsZero() {
				resets := w.resets
				view.Resets = &resets
			}
			if w.value != "" {
				view.State = w.value
				row.Windows = append(row.Windows, view)
				continue
			}
			left := int(w.left)
			used := 100 - left
			view.Used, view.Left = &used, &left
			ranked := false
			switch {
			case w.pending || !w.resets.IsZero() && !w.resets.After(now):
				// The window has reset since this reading.
				view.State = "historic"
			case !current || w.stale || !live:
				view.State = "old"
				// With a failed reader the measure is the last good one: a
				// reading that was current when it was last read.
				ranked = !live && current && !w.stale
			default:
				view.State = "fresh"
				view.Low = w.left < quotaLow
				ranked = true
				if view.Window != "" && view.Resets != nil {
					if elapsed := now.Sub(w.resets.Add(-w.duration)); elapsed >= 0 {
						passed := min(100, int(elapsed*100/w.duration))
						view.Passed = &passed
					}
				}
			}
			row.Windows = append(row.Windows, view)
			if ranked && (out.Least == nil || w.left < out.Least.exact) {
				out.Least = &quotaLeast{Name: row.Name, Window: view.Window, Used: used, Left: left, Low: view.Low, At: row.At, exact: w.left}
			}
		}
	}
	return out
}

func (s *swarmServer) factoryTokens(now time.Time) factoryTokens {
	good, source := hostSourceOf(s.tokens, now, func(o *swarmTokenObservation) string { return o.reason })
	out := factoryTokens{Source: source, Page: s.tokenPage}
	if good == nil {
		return out
	}
	// The count has the age of the service's own time, not of this read.
	if out.Source.Status == "live" && now.Sub(good.generated) > tokenAgeDeadline {
		out.Source.Status, out.Source.Reason = "old", hostTooOld
		since := good.generated.Add(tokenAgeDeadline)
		out.Source.Failed = &since
	}
	until := good.generated
	from := time.Date(until.Year(), until.Month(), until.Day(), 0, 0, 0, 0, time.UTC)
	out.From, out.Until = &from, &until
	if !good.found {
		out.Missing = true
		return out
	}
	total := good.total
	out.Total, out.Fidelity, out.Coverage = &total, good.fidelities, good.coverage
	return out
}
