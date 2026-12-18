package main

import (
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/halbritt/cairn/core"
)

type factoryLine struct {
	Name            string            `json:"name"`
	Kind            string            `json:"kind"`
	Purpose         string            `json:"purpose,omitempty"`
	Root            string            `json:"root,omitempty"`
	Created         *time.Time        `json:"created,omitempty"`
	Also            []plantOther      `json:"also,omitempty"`
	Assignments     map[string]int    `json:"assignments,omitempty"`
	Brief           *lineBrief        `json:"brief,omitempty"`
	Work            []lineAssignment  `json:"work,omitempty"`
	Tickets         []lineTicket      `json:"tickets,omitempty"`
	TicketHistory   []lineTicket      `json:"ticket_history,omitempty"`
	Deliverables    []lineDeliverable `json:"deliverables,omitempty"`
	Landings        []lineLanding     `json:"landings,omitempty"`
	Gates           []lineGate        `json:"gates,omitempty"`
	Agents          []lineAgent       `json:"agents"`
	Offline         []lineOffline     `json:"offline,omitempty"`
	LeadUnavailable string            `json:"lead_unavailable,omitempty"`
	Messages        []lineEnvelope    `json:"messages,omitempty"`
	Requests        []lineRequest     `json:"requests,omitempty"`
}
type lineBrief struct {
	RecordID string    `json:"record_id"`
	Version  int       `json:"version"`
	Headline string    `json:"headline"`
	Body     string    `json:"body"`
	AsOf     time.Time `json:"as_of"`
	Author   string    `json:"author"`
}
type lineAssignment struct {
	Summary  string        `json:"summary"`
	Assignee string        `json:"assignee"`
	Status   string        `json:"status"`
	Issues   []stationLink `json:"issues,omitempty"`
}
type lineTicket struct {
	Key         string                 `json:"key"`
	FoldID      string                 `json:"fold_id,omitempty"`
	Summary     string                 `json:"summary"`
	Owner       string                 `json:"owner"`
	Status      string                 `json:"status"`
	Acceptance  string                 `json:"acceptance,omitempty"`
	Disposition string                 `json:"disposition,omitempty"`
	Resolution  string                 `json:"resolution,omitempty"`
	Source      *core.RecordVersionRef `json:"source,omitempty"`
	Result      *core.RecordVersionRef `json:"result,omitempty"`
	Event       string                 `json:"event,omitempty"`
	Delivery    string                 `json:"delivery,omitempty"`
}
type lineDeliverable struct {
	Key         string                 `json:"key"`
	FoldID      string                 `json:"fold_id,omitempty"`
	Title       string                 `json:"title"`
	Owner       string                 `json:"owner"`
	CompletedAt *time.Time             `json:"completed_at,omitempty"`
	Disposition string                 `json:"disposition,omitempty"`
	Resolution  string                 `json:"resolution,omitempty"`
	Source      *core.RecordVersionRef `json:"source,omitempty"`
	Result      *core.RecordVersionRef `json:"result,omitempty"`
	Event       string                 `json:"event,omitempty"`
	Delivery    string                 `json:"delivery,omitempty"`
}
type lineLanding struct {
	Project string    `json:"project"`
	Commit  string    `json:"commit"`
	Subject string    `json:"subject"`
	At      time.Time `json:"at"`
}
type lineGate struct {
	Assignee string     `json:"assignee,omitempty"`
	Kind     string     `json:"kind"`
	Title    string     `json:"title"`
	Key      string     `json:"key,omitempty"`
	Owner    bool       `json:"owner,omitempty"`
	Since    time.Time  `json:"since"`
	Due      *time.Time `json:"due,omitempty"`
	// OwnerDecision: an open ledger decision that the owner owns.
	OwnerDecision bool `json:"owner_decision,omitempty"`
}
type lineOffline struct {
	Label string     `json:"label"`
	Role  string     `json:"role"`
	Seen  *time.Time `json:"seen,omitempty"`
	// Open items keep an offline member outside the fold (CAIRN-893): its
	// holds, its pending queue and the members that wait on it.
	Held     int        `json:"held,omitempty"`
	Queue    int        `json:"queue,omitempty"`
	Oldest   *time.Time `json:"oldest,omitempty"`
	WaitedBy []string   `json:"waited_by,omitempty"`
	// Context is the last figure that the current window observation still
	// holds for the stopped session. Nothing is read for a stopped session:
	// the figure goes once the reader no longer reports it. It carries no
	// warning and is not counted anywhere.
	Context *lineContext `json:"context,omitempty"`
}
type lineContext struct {
	Used *int `json:"used,omitempty"`
	// Tokens is the measured count. Window is the window size, when known;
	// a count without it has Used empty, so the fill cannot be judged
	// (CAIRN-866).
	Tokens *int64 `json:"tokens,omitempty"`
	Window *int64 `json:"window,omitempty"`
	// WindowSource and WindowRule come from the window reader (CAIRN-884):
	// "session" or "assumed", and the stated rule of an assumed size or why
	// no size is known. The rule is the reader's own fixed text.
	WindowSource string `json:"window_source,omitempty"`
	WindowRule   string `json:"window_rule,omitempty"`
	// MeasuredFrom names the store that the reader measured, from a fixed
	// list; any other value is left out.
	MeasuredFrom string     `json:"measured_from,omitempty"`
	At           *time.Time `json:"at,omitempty"`
	Compactions  *int       `json:"compactions,omitempty"`
	// CompactionsUnknown: the session's store keeps no compaction count
	// (CAIRN-865), so Compactions is left out rather than given as 0.
	CompactionsUnknown bool   `json:"compactions_unknown,omitempty"`
	Partial            bool   `json:"partial,omitempty"`
	Reason             string `json:"reason,omitempty"`
}
type taskDetails struct {
	ReportedTask   string `json:"reported_task,omitempty"`
	LedgerCounts   string `json:"ledger_counts,omitempty"`
	NoTaskReported bool   `json:"no_task_reported,omitempty"`
}

type lineAgent struct {
	taskDetails
	Label     string      `json:"label"`
	State     string      `json:"state"`
	Role      string      `json:"role,omitempty"`
	Task      string      `json:"task"`
	Source    string      `json:"source"`
	Held      int         `json:"held"`
	HeldKind  string      `json:"held_kind,omitempty"`
	HeldSince *time.Time  `json:"held_since,omitempty"`
	Queue     int         `json:"queue"`
	Oldest    *time.Time  `json:"oldest,omitempty"`
	Waits     []lineWait  `json:"waits,omitempty"`
	Context   lineContext `json:"context"`
}
type lineWait struct {
	On    string    `json:"on"`
	Until time.Time `json:"until"`
}
type lineMessage struct {
	Sender  string    `json:"sender"`
	To      string    `json:"to"`
	Kind    string    `json:"kind"`
	Summary string    `json:"summary,omitempty"`
	At      time.Time `json:"at"`
}
type lineEnvelope struct {
	lineMessage
	ID       string `json:"id,omitempty"`
	Readable bool   `json:"readable"`
}

type lineRequest struct {
	Summary    string         `json:"summary,omitempty"`
	Sender     string         `json:"sender"`
	Since      time.Time      `json:"since"`
	Group      string         `json:"group,omitempty"`
	Total      int            `json:"total,omitempty"`
	Counted    int            `json:"counted,omitempty"`
	Incomplete bool           `json:"incomplete,omitempty"`
	Cancelled  int            `json:"cancelled,omitempty"`
	Missing    []string       `json:"missing,omitempty"`
	Other      map[string]int `json:"other,omitempty"`
}

var lineCommit = regexp.MustCompile(`^([a-f0-9]{40}|[a-f0-9]{64})$`)
var withheldLineName = regexp.MustCompile(`^~[a-f0-9]{24}$`)

func (s *swarmServer) validLineID(id string) bool {
	if id == "no-project" {
		return true
	}
	kind, name, ok := strings.Cut(id, ":")
	if !ok || (kind != "project" && kind != "campaign") || name == "" {
		return false
	}
	if withheldLineName.MatchString(name) {
		return true
	}
	safe, _ := s.plantLineName(kind, name)
	return safe == id
}

var derivedLineTask = regexp.MustCompile(`^campaign ([A-Za-z0-9_.-]+) \[[^\]]+\]: ([0-9]+ active assignments \([0-9]+ completed\), [0-9]+ open blockers, [0-9]+ open decisions, [0-9]+ active holds)\b`)

func (s *swarmServer) lineText(v string) string {
	if !s.needSafe(v) || strings.Contains(v, "```board-card") || strings.Contains(v, "[hidden]") || plantUUID.MatchString(v) {
		return "Text withheld"
	}
	return strings.TrimSpace(v)
}

// Inspect the whole field before limiting it to a single display line.
func (s *swarmServer) lineSummary(v string) string {
	text := s.lineText(v)
	if end := strings.IndexAny(text, swarmPromptLineEnds); end >= 0 {
		text = text[:end]
	}
	runes := []rune(text)
	if len(runes) > 256 {
		return string(runes[:255]) + "…"
	}
	return text
}

// The history reader has already selected, cleaned, masked and bounded this
// line. Mask the operator credential and URL userinfo without discarding the
// surrounding prompt, including any [hidden] markers left by the reader.
func (s *swarmServer) typedPromptText(text string) string {
	if strings.Contains(text, "```board-card") {
		return "Text withheld"
	}
	var out strings.Builder
	for {
		i := s.plantTokenIndex(text)
		if i < 0 {
			out.WriteString(text)
			break
		}
		out.WriteString(text[:i])
		out.WriteString(swarmPromptHidden)
		text = text[i+s.plantTokenLength:]
	}
	return needCredentialURL.ReplaceAllStringFunc(out.String(), func(prefix string) string {
		scheme, _, _ := strings.Cut(prefix, "://")
		return scheme + "://" + swarmPromptHidden + "@"
	})
}

// Keep a report alongside a more specific campaign assignment. A session
// can belong to several campaigns. Only display counts for this one, never
// the principal, highlights or message text from the cached summary.
func (s *swarmServer) taskDetails(campaign, assignment, task, ledger string) taskDetails {
	var details taskDetails
	if task == "" || derivedLineTask.MatchString(task) {
		details.NoTaskReported = assignment == ""
	} else if assignment != "" {
		details.ReportedTask = s.lineSummary(task)
	}
	if m := derivedLineTask.FindStringSubmatch(ledger); m != nil && m[1] == campaign {
		details.LedgerCounts = s.lineSummary(m[2])
	}
	return details
}

func (s *swarmServer) lineTask(assignment, task string, p swarmPrompt, held, sent, reason string) (string, string) {
	if assignment != "" {
		return s.lineSummary(assignment), "Campaign assignment"
	}
	if task != "" && !derivedLineTask.MatchString(task) {
		return s.lineSummary(task), "Reported task"
	}
	if p.Text != "" {
		switch p.Kind {
		case swarmPromptTyped:
			return s.typedPromptText(p.Text), "First line of your prompt"
		case swarmPromptAgentMessage:
			return s.lineSummary(p.Text), "Started by an agent message"
		}
	}
	if held != "" {
		return s.lineSummary(held), "Held request"
	}
	if sent != "" {
		return s.lineSummary(sent), "Latest message sent"
	}
	switch reason {
	case swarmPromptNone, swarmPromptNoHistory, swarmPromptNoHarness, swarmPromptNoHermes, swarmPromptNoOpenCode, swarmPromptNoHome:
	case "":
		reason = "No assignment, task, prompt or message summary"
	default:
		reason = "Prompt history unavailable"
	}
	return "No task reported", reason
}

// swarmWindowSources maps the reader's measurement sources to the names
// that the pages show.
var swarmWindowSources = map[string]string{
	"claude transcript":      "Claude transcript",
	"codex rollout":          "Codex rollout",
	"agy conversation store": "Antigravity conversation store",
	"hermes state store":     "Hermes state store",
	"opencode message store": "OpenCode message store",
}

func (s *swarmServer) lineContext(id string, w swarmWindowView, now time.Time) lineContext {
	out := s.lineContextOf(id, w, now)
	if out.At != nil {
		v := w.Windows[id]
		out.MeasuredFrom = swarmWindowSources[v.Source]
		if v.CompactionsUnknown {
			out.Compactions, out.Partial, out.CompactionsUnknown = nil, false, true
		}
	}
	return out
}

// swarmWindowReasons gives the Line reason for each fixed reader refusal
// that it names (CAIRN-865, CAIRN-864). Any other text is not shown.
var swarmWindowReasons = map[string]string{
	"Hermes CLI transcripts have no last-request input count":   "Harness has no supported window measurement",
	"Harness has no supported per-request usage format":         "Harness has no supported window measurement",
	"No per-request usage found in the bounded transcript tail": "No recent usage record",
	string(swarmHermesNoReading):                                "No recent usage record",
	string(swarmHermesNoSession):                                "No current session record",
	string(swarmHermesEnded):                                    "No current session record",
	string(swarmHermesNoTime):                                   "No current session record",
	string(swarmHermesBadConfig):                                "Session store not readable",
	"Hermes has no state store":                                 "Session store not readable",
	"Hermes state store is not a supported SQLite file":         "Session store not readable",
	"Hermes state store has an unsupported schema":              "Session store not readable",
	"Hermes state store has a page this reader cannot decode":   "Session store not readable",
	// OpenCode (CAIRN-864): the reader's own texts, and the page reader's
	// texts that it names for OpenCode.
	"OpenCode store has no finished assistant message with token counts for this session": "No recent usage record",
	"OpenCode has no provider reading for this session since its last compaction":         "No recent usage record",
	"Session does not name an OpenCode session":                                           "No current session record",
}

// The OpenCode reader's refusals that the store, its write-ahead log and
// its index give: the session store cannot be read.
var swarmOpenCodeStoreRefusals = []string{
	"OpenCode has no message store",
	"OpenCode data directory could not be resolved",
	"OpenCode data directory of the binding is not an absolute path",
	"OpenCode message has data this reader cannot decode",
	"OpenCode message is larger than this reader reads",
	"OpenCode message has an unsupported encoding",
	"OpenCode store is not a supported SQLite file",
	"OpenCode store has an unsupported schema",
	"OpenCode store has a page this reader cannot decode",
	"OpenCode store has an unfinished rollback journal",
	"OpenCode store needs more than the 4 MiB read limit",
	"OpenCode store changed while it was read",
	"OpenCode store could not be read",
	"OpenCode write-ahead log could not be opened read-only",
	"OpenCode write-ahead log could not be inspected",
	"OpenCode write-ahead log is not a regular file of this user",
	"OpenCode write-ahead log is shorter than its header",
	"OpenCode write-ahead log has more frames than this reader indexes",
	"OpenCode write-ahead log has more committed frames than this reader indexes",
	"OpenCode write-ahead log has no index beside it",
	"OpenCode write-ahead log index could not be opened read-only",
	"OpenCode write-ahead log index is not a regular file of this user",
	"OpenCode write-ahead log index does not match its log",
	"OpenCode write-ahead log index changed while it was read",
}

func init() {
	for _, refusal := range swarmOpenCodeStoreRefusals {
		swarmWindowReasons[refusal] = "Session store not readable"
	}
}

func (s *swarmServer) lineContextOf(id string, w swarmWindowView, now time.Time) lineContext {
	v, ok := w.Windows[id]
	if ok && v.WindowTokens <= 0 && v.UsedTokens > 0 && !v.MeasuredAt.IsZero() && !v.MeasuredAt.After(now) {
		// A token count with no window size: say so beside the count.
		tokens := v.UsedTokens
		out := lineContext{Tokens: &tokens, At: &v.MeasuredAt, Compactions: &v.Compactions, Partial: v.CompactionsPartial, Reason: "Window size not known", WindowRule: v.WindowRule}
		if w.Stale || w.Status != "ok" {
			out.Reason = "Window size not known · window reader unavailable"
		}
		return out
	}
	if !ok || v.WindowTokens <= 0 || v.MeasuredAt.IsZero() {
		reason := "No window measurement"
		if mapped, ok := swarmWindowReasons[w.Unknown[id]]; ok {
			reason = mapped
		} else if w.Status == "unavailable" || w.Unknown[id] != "" {
			reason = "Window reader unavailable"
		}
		return lineContext{Reason: reason}
	}
	if v.UsedTokens < 0 || v.MeasuredAt.After(now) {
		return lineContext{Reason: "Invalid window measurement"}
	}
	pct := capacityPercent(v)
	tokens, size := v.UsedTokens, v.WindowTokens
	out := lineContext{Used: &pct, Tokens: &tokens, Window: &size, At: &v.MeasuredAt, Compactions: &v.Compactions, Partial: v.CompactionsPartial, WindowSource: v.WindowSource}
	if v.WindowSource == swarmWindowSourceAssumed {
		out.WindowRule = v.WindowRule
	}
	switch {
	case w.Stale || w.Status != "ok":
		out.Reason = "Last good · window reader unavailable"
	case now.Sub(v.MeasuredAt) > 24*time.Hour:
		out.Reason = "Historic"
	}
	return out
}
func (s *swarmServer) projectLine(l *plantLine, v plantObservation, f core.LineFacts, windows swarmWindowView, prompts swarmPromptView, now time.Time) factoryLine {
	out := factoryLine{Name: l.Name, Kind: l.Kind, Created: f.Created, Purpose: s.lineText(f.Purpose), Assignments: map[string]int{}, Agents: []lineAgent{}}
	if l.Withheld {
		out.Name = "Text withheld"
	}
	label := func(p string) string {
		if n := f.Labels[p]; n != "" {
			return n
		}
		if p == "" || strings.HasPrefix(p, "agent/") || plantUUID.MatchString(p) {
			return "Unknown agent"
		}
		return s.lineText(p)
	}
	if b := f.Brief; b != nil {
		out.Brief = &lineBrief{RecordID: b.RecordID, Version: b.Version, Headline: s.lineText(b.Headline), Body: s.lineText(b.Body), AsOf: b.AsOf, Author: label(b.Writer)}
	}
	for _, land := range f.Landings {
		if !lineCommit.MatchString(land.Commit) || s.plantNameHasToken(land.Commit) {
			continue
		}
		out.Landings = append(out.Landings, lineLanding{s.lineText(land.Project), land.Commit, s.lineSummary(land.Subject), land.At})
	}
	if f.Root != "" {
		out.Root = label(f.Root)
	}
	if l.Kind == "campaign" {
		_, out.LeadUnavailable = lineLead(f)
	}
	states := map[string]string{}
	names := map[string]string{}
	for _, other := range v.projection.Lines {
		names[other.ID] = other.Name
		if other.Withheld {
			names[other.ID] = "Text withheld"
		}
		for _, a := range other.Agents {
			states[a.Label] = a.State
		}
	}
	for _, a := range l.Also {
		out.Also = append(out.Also, plantOther{a.Label, names[a.CountedIn]})
	}
	tasks := map[string]string{}
	for _, i := range f.Ledger {
		if i.Kind == "assignment" {
			terminal := i.Status == "completed" || i.Status == "cancelled"
			summary := s.lineSummary(i.Summary)
			if i.ResultRole == "deliverable" && i.Status == "completed" {
				d := lineDeliverable{
					Key: s.lineText(i.ItemKey), Title: summary, Owner: label(i.Owner),
					CompletedAt: i.CompletedAt, Source: i.Source, Result: i.Result, Event: i.EventID, Delivery: i.DeliveryID,
				}
				if d.Key == "Text withheld" {
					d.FoldID, _ = s.plantLineName("deliverable", i.ItemKey)
				}
				if detail, ok := i.TicketDetail(); ok {
					d.Disposition = s.lineText(detail.Disposition)
					d.Resolution = s.lineText(detail.Resolution)
				}
				out.Deliverables = append(out.Deliverables, d)
			}
			if detail, ok := i.TicketDetail(); ok {
				key := strings.TrimPrefix(i.ItemKey, "ticket/")
				ticket := lineTicket{
					Key: s.lineText(key), Summary: summary,
					Owner: label(i.Owner), Status: i.Status, Acceptance: s.lineText(detail.Acceptance),
					Disposition: s.lineText(detail.Disposition), Resolution: s.lineText(detail.Resolution),
					Source: i.Source, Result: i.Result, Event: i.EventID, Delivery: i.DeliveryID,
				}
				if ticket.Key == "Text withheld" {
					ticket.FoldID, _ = s.plantLineName("ticket", key)
				}
				if terminal {
					out.TicketHistory = append(out.TicketHistory, ticket)
				} else {
					out.Tickets = append(out.Tickets, ticket)
				}
			} else {
				out.Assignments[i.Status]++
				out.Work = append(out.Work, lineAssignment{Summary: summary, Assignee: label(i.Owner), Status: i.Status, Issues: s.stationTrackers(s.lineText(i.ItemKey), summary)})
			}
			if !terminal && tasks[i.Owner] == "" {
				tasks[i.Owner] = i.Summary
			}
			continue
		}
		kind := i.Kind
		if i.Status == "escalated" {
			kind = "escalation"
		}
		gate := lineGate{Assignee: label(i.Owner), Kind: kind, Title: s.lineSummary(i.Summary), Since: i.CreatedAt, Due: i.DueAt}
		key := s.needKey(kind, l.raw+"/"+i.Kind+"/"+i.ItemKey)
		if d := v.attention.details[key]; d != nil {
			gate.Key = key
			gate.Owner = d.Row.Gate
			gate.OwnerDecision = d.Row.OwnerDecision
		}
		out.Gates = append(out.Gates, gate)
	}
	relevant := map[string]bool{}
	for _, p := range f.Pairs {
		relevant[p.Event] = true
	}
	if l.Kind == "campaign" {
		for _, n := range v.facts.Attention.Rows {
			if !(n.Kind == "handoff" && n.Campaign == l.raw || n.Kind == "checkpoint" && relevant[n.Event]) {
				continue
			}
			key := s.needKey(n.Kind, n.ID)
			if d := v.attention.details[key]; d != nil {
				out.Gates = append(out.Gates, lineGate{Kind: n.Kind, Title: d.Row.Title, Key: key, Owner: d.Row.Gate, Since: n.Since})
			}
		}
	}
	sort.SliceStable(out.Gates, func(i, j int) bool { return out.Gates[i].Owner && !out.Gates[j].Owner })
	owners := map[string]bool{}
	for _, a := range l.Agents {
		owners[a.Label] = true
	}
	for _, a := range l.Also {
		owners[a.Label] = true
	}
	sessions := map[string]core.PlantSession{}
	panes := s.paneView(now)
	for _, a := range v.facts.Sessions {
		sessions[a.ID] = a
	}
	for _, m := range f.Members {
		role := s.lineText(m.Role)
		if !m.Online {
			row := lineOffline{Label: m.Label, Role: role}
			if m.LastSeen.Unix() > 0 {
				row.Seen = &m.LastSeen
			}
			if _, held := windows.Windows[strings.TrimPrefix(m.Principal, "agent/")]; held {
				if c := s.lineContext(strings.TrimPrefix(m.Principal, "agent/"), windows, now); c.Tokens != nil {
					row.Context = &c
				}
			}
			for _, h := range f.Holds {
				if h.Owner == m.Principal {
					row.Held++
				}
			}
			q := v.facts.Queues[m.Principal]
			if m.Principal == f.DispatchHolder {
				q = f.DispatchQueue
			}
			if row.Queue = q.Count; q.Count > 0 {
				oldest := q.Oldest
				row.Oldest = &oldest
			}
			for _, w := range f.Waits {
				if w.Recipient == m.Principal && w.Owner != m.Principal && !slices.Contains(row.WaitedBy, label(w.Owner)) {
					row.WaitedBy = append(row.WaitedBy, label(w.Owner))
				}
			}
			out.Offline = append(out.Offline, row)
			continue
		}
		id := strings.TrimPrefix(m.Principal, "agent/")
		a, ok := sessions[id]
		if !owners[m.Label] || !ok || a.Execution != m.Execution {
			continue
		}
		row := lineAgent{Label: m.Label, State: states[m.Label], Role: role, Context: s.lineContext(id, windows, now)}
		if count, ok := f.Compactions[id]; ok && (row.Context.Compactions == nil || count >= *row.Context.Compactions) {
			row.Context.Compactions = &count
			row.Context.Partial, row.Context.CompactionsUnknown = false, false
		}
		held := ""
		for _, h := range f.Holds {
			if h.Owner == m.Principal {
				row.Held++
				if row.Held == 1 {
					row.HeldKind = h.Kind
				} else if row.HeldKind != h.Kind {
					row.HeldKind = "delivery"
				}
				if h.Since != nil && (row.HeldSince == nil || h.Since.Before(*row.HeldSince)) {
					row.HeldSince = h.Since
				}
				if held == "" && h.Kind == "request" {
					held = h.Summary
				}
			}
		}
		p := prompts.Prompts[id]
		if prompts.Stale || prompts.Status != "ok" {
			p = swarmPrompt{}
		}
		_, observed := panes.family[id+"/"+m.Execution]
		if panes.Helpers[id] != "" && panes.Helpers[id] == m.Execution {
			row.Task, row.Source = "Task withheld", "Helper conversation"
		} else if (a.Harness == "agy" || a.Harness == "antigravity") && (plantPaneStatus(panes, now) != "live" || !observed) {
			row.Task, row.Source = "Task not known", "Helper status not known"
		} else {
			campaign := ""
			if l.Kind == "campaign" {
				campaign = l.raw
			}
			row.Task, row.Source = s.lineTask(tasks[m.Principal], m.Task, p, held, m.Sent, prompts.Unknown[id])
			row.taskDetails = s.taskDetails(campaign, tasks[m.Principal], m.Task, m.LedgerSummary)
		}
		q := v.facts.Queues[m.Principal]
		if m.Principal == f.DispatchHolder {
			q = f.DispatchQueue
		}
		row.Queue = q.Count
		if q.Count > 0 {
			row.Oldest = &q.Oldest
		}
		for _, w := range f.Waits {
			if w.Owner == m.Principal {
				row.Waits = append(row.Waits, lineWait{label(w.Recipient), w.Deadline})
			}
		}
		out.Agents = append(out.Agents, row)
	}
	rank := []string{"needs you", "stalled", "working", "busy", "finished", "idle"}
	sort.SliceStable(out.Agents, func(i, j int) bool {
		return slices.Index(rank, out.Agents[i].State) < slices.Index(rank, out.Agents[j].State)
	})
	for _, m := range f.Messages {
		envelope := lineEnvelope{lineMessage: lineMessage{label(m.Sender), label(m.Recipient), m.Kind, s.lineSummary(m.Summary), m.At}, Readable: m.Readable}
		if m.Readable {
			envelope.ID = m.ID
		}
		out.Messages = append(out.Messages, envelope)
	}
	out.Requests = s.lineRequests(f, label)
	return out
}
func (s *swarmServer) lineRequests(f core.LineFacts, label func(string) string) []lineRequest {
	var requests []lineRequest
	for i := 0; i < len(f.Pairs); {
		first := f.Pairs[i]
		j := i + 1
		for j < len(f.Pairs) && f.Pairs[j].Event == first.Event {
			j++
		}
		r := lineRequest{Summary: s.lineSummary(f.RequestSummaries[first.Event]), Sender: label(first.Sender), Since: first.Since, Group: first.Group}
		for _, p := range f.Pairs[i:j] {
			if p.Reply != "" {
				r.Counted++
			} else {
				r.Missing = append(r.Missing, label(p.Recipient))
			}
			if p.Code == "operator_cancelled" {
				r.Cancelled++
			}
		}
		if r.Group != "" {
			r.Total = f.GroupSizes[first.Event]
			r.Incomplete = j-i < r.Total
			r.Other = map[string]int{}
			for _, o := range f.Observations {
				if o.Event == first.Event {
					r.Other[o.Disposition]++
				}
			}
		}
		requests = append(requests, r)
		i = j
	}
	return requests
}

func lineLead(f core.LineFacts) (core.LineMember, string) {
	if f.RootRole == "" {
		return core.LineMember{}, "No lead role is bound."
	}
	for _, member := range f.Members {
		if member.Principal == f.Root && member.Online {
			return member, ""
		}
	}
	return core.LineMember{}, "Not available: the agent is offline."
}
