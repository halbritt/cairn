package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/halbritt/cairn/core"
)

type needKind struct {
	word, group, action, detail string
	gate                        bool
}

var needKinds = map[string]needKind{
	"question":   {"Question", "Answer", "Answer on the board at home", "An agent asked a question on the board.", true},
	"decision":   {"Decision", "Answer", "Write your decision", "An open ledger decision needs your answer.", true},
	"workstream": {"Decision", "Answer", "Write your decision", "A workstream is waiting for a decision.", true},
	"sent":       {"Sent to you", "Answer", "Read message", "This delivery is in your inbox until acknowledged.", false},
	"turn":       {"Your turn", "Unblock", "Take a turn in Herdr", "This session is waiting for your turn.", false},
	"escalation": {"Escalation", "Unblock", "Review escalation", "The campaign escalated a blocker.", false},
	"stalled":    {"Stalled", "Look at", "Inspect session", "The session has stopped making progress on an eligible delivery.", false},
	"failed":     {"Failed", "Look at", "Review delivery", "A delivery failed and has no reissue.", false},
	"timeout":    {"Timed out", "Look at", "Inspect wait", "A registered wait reached its deadline.", false},
	"checkpoint": {"Checkpoint", "Look at", "Review checkpoint", "The expected reply has missed its checkpoint.", false},
	"stopped":    {"Stopped", "Look at", "Inspect inbox", "Work remains in the inbox of a stopped session.", false},
	"handoff":    {"Handoff due", "Look at", "Review handoff", "The coordinator reached its handoff threshold.", false},
}

type needRow struct {
	stopped  bool
	newest   time.Time
	Key      string     `json:"key"`
	AlertID  string     `json:"alert_id,omitempty"`
	Kind     string     `json:"kind"`
	Group    string     `json:"group"`
	Gate     bool       `json:"gate,omitempty"`
	Title    string     `json:"title"`
	Line     string     `json:"line,omitempty"`
	Agent    string     `json:"agent,omitempty"`
	Action   string     `json:"action"`
	URL      string     `json:"url,omitempty"`
	Since    *time.Time `json:"since,omitempty"`
	Waiting  int        `json:"waiting,omitempty"`
	Members  int        `json:"members,omitempty"`
	Withheld bool       `json:"withheld,omitempty"`
	// About is what a "sent" message is about (CAIRN-894), on Needs you
	// only: Plant's preview leaves it out.
	About string `json:"about,omitempty"`
	// Replied is the time of the owner's reply to this request. The row
	// stays until the delivery is acknowledged (AC-73, AC-94).
	Replied *time.Time `json:"replied,omitempty"`
	// OwnerDecision marks an open ledger decision that the owner owns.
	OwnerDecision bool       `json:"owner_decision,omitempty"`
	HumanDecision bool       `json:"human_decision"`
	DecisionOwner string     `json:"decision_owner,omitempty"`
	WorkOwner     string     `json:"work_owner,omitempty"`
	Objective     string     `json:"objective,omitempty"`
	Consequence   string     `json:"consequence,omitempty"`
	DueAt         *time.Time `json:"due_at,omitempty"`
}

type needPair struct {
	Sender    string    `json:"sender"`
	Recipient string    `json:"recipient"`
	Since     time.Time `json:"since"`
}
type rowRequest struct {
	Recipient string     `json:"recipient"`
	State     string     `json:"state"`
	Replied   *time.Time `json:"replied,omitempty"`
	Cancelled bool       `json:"cancelled,omitempty"`
}
type needWaiter struct {
	Agent  string `json:"agent"`
	Reason string `json:"reason"`
}
type needDetail struct {
	Next         string  `json:"next,omitempty"`
	Row          needRow `json:"row"`
	Text         string  `json:"text"`
	waiting      map[string]string
	Waiters      []needWaiter   `json:"waiters,omitempty"`
	Members      []needRow      `json:"members,omitempty"`
	Head         bool           `json:"head,omitempty"`
	Refusal      string         `json:"refusal,omitempty"`
	Group        string         `json:"request_group,omitempty"`
	Requests     []rowRequest   `json:"recipients,omitempty"`
	Observations map[string]int `json:"other_replies,omitempty"`
	// Reply is set on a request in the owner's inbox. Reason is empty when
	// the reply is available, else the fixed reason it is not.
	Reply *needReply `json:"reply,omitempty"`
	// Open are the pending requests in the inbox of a stopped session, each
	// of which the owner may cancel (owner requirement owner-cancel-request).
	Open []needOpen `json:"open_requests,omitempty"`
}

type needCancelGrant struct{ window, key, consumer, to string }

type needOpen struct {
	consumer string
	To       string    `json:"to"`
	ID       string    `json:"id"`
	From     string    `json:"from"`
	Since    time.Time `json:"since"`
	Reason   string    `json:"reason,omitempty"`
}

type needReply struct {
	Reason string `json:"reason,omitempty"`
	// Decision names the exact request and revision a scoped decision must
	// carry, and the fixed choices the store accepts (CAIRN-1098). It is
	// display metadata: the store validates every decision again.
	Decision *needDecision `json:"decision,omitempty"`
}

type needDecision struct {
	RequestEventID string   `json:"request_event_id"`
	Revision       int      `json:"revision"`
	Choices        []string `json:"choices"`
	ReasonLimit    int      `json:"reason_limit"`
}
type needList struct {
	Current     []needRow        `json:"current"`
	Standing    []needRow        `json:"standing"`
	Gates       int              `json:"gates"`
	Waiting     int              `json:"waiting"`
	Panes       string           `json:"panes"`
	Decisions   decisionRead     `json:"decisions"`
	Commitments []needCommitment `json:"commitments"`
}
type needPreview struct {
	ListVersion string           `json:"list_version"`
	Count       int              `json:"count"`
	Gates       int              `json:"gates"`
	Waiting     int              `json:"waiting"`
	Standing    int              `json:"standing"`
	Oldest      *time.Time       `json:"oldest,omitempty"`
	Rows        []needRow        `json:"rows"`
	OtherGates  []string         `json:"other_gates,omitempty"`
	Unanswered  int              `json:"unanswered"`
	Pairs       []needPair       `json:"pairs"`
	Decisions   decisionRead     `json:"decisions"`
	Commitments []needCommitment `json:"commitments"`
}

// decisionScope namespaces device-local preferences without exposing the
// collection path or the operator principal to browser storage.
type decisionScope struct {
	Principal  string `json:"principal"`
	Collection string `json:"collection"`
	Generation int64  `json:"generation"`
}

type decisionRead struct {
	Scope    *decisionScope `json:"scope,omitempty"`
	Count    int            `json:"count"`
	Coverage string         `json:"coverage"`
	ReadAt   *time.Time     `json:"read_at,omitempty"`
	Rows     []needRow      `json:"rows"`
}

type needCommitment struct {
	Key       string     `json:"key"`
	Objective string     `json:"objective"`
	WorkOwner string     `json:"work_owner"`
	DueAt     *time.Time `json:"due_at,omitempty"`
	URL       string     `json:"url,omitempty"`
}
type factoryNeeds struct {
	currentLines map[string]bool
	list         needList
	preview      needPreview
	details      map[string]*needDetail
	transition   time.Time
}

func alertID(collection, key string, evidence []string) string {
	body, _ := json.Marshal([]any{collection, key, evidence})
	sum := sha256.Sum256(body)
	return fmt.Sprintf("%x", sum[:16])
}

func (s *swarmServer) needSafe(v string) bool {
	return !needCredentialURL.MatchString(v) && !strings.Contains(strings.ToLower(v), "cairn ") && !strings.Contains(strings.ToLower(v), "herdr agent focus") && swarmPromptMask(v) == v && !s.plantNameHasToken(v)
}

func (s *swarmServer) needKey(kind, id string) string {
	if !s.needSafe(id) {
		hash := sha256.Sum256([]byte(id))
		return fmt.Sprintf("%s:~%x", kind, hash[:12])
	}
	return kind + ":" + id
}

var needGroupOrder = map[string]int{"Answer": 0, "Unblock": 1, "Look at": 2}

func needOrder(a, b needRow) int {
	if a.Gate != b.Gate {
		if a.Gate {
			return -1
		}
		return 1
	}
	if a.Waiting != b.Waiting {
		return b.Waiting - a.Waiting
	}
	order := needGroupOrder
	if a.Group != b.Group {
		return order[a.Group] - order[b.Group]
	}
	if cmp := b.newest.Compare(a.newest); cmp != 0 {
		return cmp
	}
	return strings.Compare(a.Key, b.Key)
}

func decisionOrder(a, b needRow) int {
	switch {
	case a.DueAt != nil && b.DueAt != nil:
		if cmp := a.DueAt.Compare(*b.DueAt); cmp != 0 {
			return cmp
		}
	case a.DueAt != nil:
		return -1
	case b.DueAt != nil:
		return 1
	}
	if cmp := a.newest.Compare(b.newest); cmp != 0 {
		return cmp
	}
	return strings.Compare(a.Key, b.Key)
}

func (s *swarmServer) decisionFields(r *needRow, n core.PlantNeed, work *core.PlantCommitment, label func(string) string) {
	switch n.Kind {
	case "decision":
		r.HumanDecision = n.OwnerDecision
	case "question":
		r.HumanDecision = n.BoardID != ""
	case "sent":
		r.HumanDecision = n.DirectDecision && !n.Closed && n.Replied == nil
	}
	if !r.HumanDecision {
		return
	}
	r.DecisionOwner = "You"
	if n.Campaign != "" {
		// The campaign is known scope. A linked assignment can name the
		// actual objective later in this method.
		r.Objective = s.decisionText(n.Campaign)
	}
	if n.Kind == "decision" {
		// A deadline on an open decision belongs to that decision. A
		// request checkpoint and board card expiry describe other things.
		r.DueAt = n.DecisionDueAt
		if detail := strings.TrimSpace(n.DecisionDetail); !strings.HasPrefix(detail, "{") && !strings.HasPrefix(detail, "[") {
			r.Consequence = s.decisionText(detail)
		}
	}
	if n.Kind == "sent" && n.Summary != "" {
		if title := s.decisionText(n.Summary); title != "" {
			r.Title = title
		} else {
			r.Withheld = true
		}
	}
	if work != nil && n.Kind != "question" && (n.Campaign == "" || n.Campaign == work.Campaign) {
		if objective := s.decisionText(work.Summary); objective != "" {
			r.Objective = objective
		}
		if owner := label(work.Owner); owner != "Unknown agent" && s.decisionText(owner) == owner {
			r.WorkOwner = owner
		}
	}
}

func (s *swarmServer) decisionText(value string) string {
	text := s.lineSummary(value)
	if text == "Text withheld" {
		return ""
	}
	return text
}

func (s *swarmServer) factoryNeeds(f core.PlantFacts, c plantCensus, p swarmPaneView, now time.Time) factoryNeeds {
	out := factoryNeeds{currentLines: map[string]bool{}, list: needList{Panes: c.Panes}, details: map[string]*needDetail{}}
	labels := f.Attention.Labels
	label := func(principal string) string {
		if l := labels[principal]; l != "" {
			return l
		}
		return "Unknown agent"
	}
	out.list.Commitments = []needCommitment{}
	workByEvent := map[string]*core.PlantCommitment{}
	const commitmentLimit = 6
	for i := range f.Attention.Commitments {
		work := &f.Attention.Commitments[i]
		if work.Event != "" {
			if _, exists := workByEvent[work.Event]; exists {
				workByEvent[work.Event] = nil
			} else {
				workByEvent[work.Event] = work
			}
		}
		if len(out.list.Commitments) == commitmentLimit {
			continue
		}
		lineID, _ := s.plantLineName("campaign", work.Campaign)
		out.list.Commitments = append(out.list.Commitments, needCommitment{
			Key: s.needKey("commitment", work.Campaign+"/"+work.Key), Objective: s.lineSummary(work.Summary),
			WorkOwner: label(work.Owner), DueAt: work.DueAt, URL: "/line/" + url.PathEscape(lineID),
		})
	}
	out.preview.Commitments = out.list.Commitments
	online := map[string]bool{}
	lineIDs := map[string]string{}
	lines := map[string]string{}
	for _, m := range f.Campaigns {
		if m.Member != "" && lineIDs[m.Member] == "" {
			lineIDs[m.Member], lines[m.Member] = s.plantLineName("campaign", m.Name)
		}
	}
	for _, l := range c.Lines {
		for _, a := range l.Agents {
			online["agent/"+a.id] = true
			lines["agent/"+a.id] = l.Name
			lineIDs["agent/"+a.id] = l.ID
		}
	}
	rows := slices.Clone(f.Attention.Rows)
	for _, a := range f.Sessions {
		if a.Online && c.Panes == "live" && !a.OwnerTurn && p.Panes[a.ID].AgentStatus == "blocked" {
			rows = append(rows, core.PlantNeed{Kind: "turn", ID: a.ID + "/" + a.Execution, Subject: "agent/" + a.ID})
		}
	}
	// Process same-object evidence in stable order. Multiple deliveries can
	// explain one session-level row; retain their distinct witnesses below.
	sort.SliceStable(rows, func(i, j int) bool {
		if !rows[i].Since.Equal(rows[j].Since) {
			return rows[i].Since.Before(rows[j].Since)
		}
		return rows[i].Event < rows[j].Event
	})
	waitByEvent := map[string]map[string]string{}
	addWait := func(event, principal, why string) {
		if !online[principal] || event == "" {
			return
		}
		if waitByEvent[event] == nil {
			waitByEvent[event] = map[string]string{}
		}
		waitByEvent[event][principal] = why
	}
	for _, w := range f.Attention.Waits {
		addWait(w.Event, w.Owner, "Registered wait")
	}
	pairs := map[string][]core.PlantRequestPair{}
	for _, pair := range f.Attention.Pairs {
		pairs[pair.Event] = append(pairs[pair.Event], pair)
		if pair.Open() {
			if pair.Group == "" {
				addWait(pair.Event, pair.Sender, "Asked for a reply")
			}
			out.preview.Unanswered = max(out.preview.Unanswered, pair.OpenTotal)
			if pair.OpenRank > 0 {
				out.preview.Pairs = append(out.preview.Pairs, needPair{label(pair.Sender), label(pair.Recipient), pair.Since})
			}
		}
	}
	// A pending request behind a stalled or stopped inbox, by its delivery ID. A lease
	// or a turn that holds it makes the control unavailable with the reason.
	openRequest := func(d *needDetail, n core.PlantNeed) {
		if (n.Kind != "stopped" && n.Kind != "stalled") || n.MessageKind != "request" || n.Delivery == "" {
			return
		}
		o := needOpen{consumer: n.Subject, To: label(n.Subject), ID: n.Delivery, From: "Unknown agent", Since: n.Since}
		for _, pair := range pairs[n.Event] {
			if pair.Delivery == n.Delivery {
				o.From = label(pair.Sender)
			}
		}
		if n.Leased {
			o.Reason = "Held by " + label(n.Subject)
		}
		d.Open = append(d.Open, o)
		if n.Kind == "stalled" && o.Reason == "" {
			d.Row.Action = "Review pending request"
			d.Row.URL = ""
		}
	}
	otherReplies := map[string]map[string]int{}
	for _, o := range f.Attention.Observations {
		if otherReplies[o.Event] == nil {
			otherReplies[o.Event] = map[string]int{}
		}
		otherReplies[o.Event][o.Disposition]++
	}
	causes := map[string]string{}
	rowLines := map[string]string{}
	headTitle, headKey := "", ""
	incidents := map[string][]string{}
	for _, n := range rows {
		t, ok := needKinds[n.Kind]
		if !ok {
			continue
		}
		key := s.needKey(n.Kind, n.ID)
		// Include the delivery behind a session alert. A later delivery in the
		// same session must reappear even if the owner hid its predecessor.
		evidence, _ := json.Marshal([]any{n.Event, n.Delivery, n.Since, n.OwnerDecision, n.Head, n.Leased, n.Replied, n.Closed})
		incidents[key] = append(incidents[key], string(evidence))
		if d := out.details[key]; d != nil {
			for a, why := range waitByEvent[n.Event] {
				d.waiting[a] = why
			}
			d.Row.Waiting = len(d.waiting)
			openRequest(d, n)
			continue
		}
		agent := label(n.Subject)
		line := lines[n.Subject]
		lineID := lineIDs[n.Subject]
		if n.Campaign != "" {
			lineID, line = s.plantLineName("campaign", n.Campaign)
		}
		rowLines[key] = lineID
		r := needRow{Key: key, newest: n.Since, stopped: f.Attention.Stopped[n.Subject], Kind: t.word, Group: t.group, Gate: t.gate, Action: t.action, Agent: agent, Line: line, Title: t.word + " · " + agent}
		if !n.Since.IsZero() {
			at := n.Since
			r.Since = &at
		}
		switch n.Kind {
		case "question":
			r.Title = "Question from " + agent
			if s.boardURL != "" && n.BoardID != "" && s.needSafe(n.BoardID) {
				r.Action = "Answer on the board"
				r.URL = strings.Replace(s.boardURL, "{id}", url.PathEscape(n.BoardID), 1)
			}
		case "decision", "workstream":
			if stationLabel.MatchString(agent) && online[n.Subject] {
				r.URL = "/agent/" + agent + "#station-controls"
			} else if lineID != "" {
				r.URL = "/line/" + url.PathEscape(lineID)
			}
			r.Action = "Write your decision to " + agent
			r.Title = "Decision for " + agent
			r.OwnerDecision = n.OwnerDecision
			if n.Kind == "decision" && !n.OwnerDecision {
				r.Action = "View campaign decision"
				if lineID != "" {
					r.URL = "/line/" + url.PathEscape(lineID)
				}
			}
			if n.Summary != "" {
				if s.needSafe(n.Summary) && !plantUUID.MatchString(n.Summary) {
					r.Title, _, _ = core.TruncateCleanUTF8(n.Summary, 280)
				} else {
					r.Withheld = true
				}
			}
		case "sent":
			word := map[string]string{"request": "Request", "response": "Reply", "notice": "Notice", "failure": "Failure"}[n.MessageKind]
			if word == "" {
				word = "Message"
			}
			r.Title = word + " from " + agent
			if about := s.decisionText(n.About); about != "" && !plantUUID.MatchString(about) {
				r.About = about
			}
		case "stopped", "stalled":
			if n.Kind == "stopped" {
				r.Title = "Work in the inbox of " + agent
			}
			if stationLabel.MatchString(agent) {
				r.URL = "/agent/" + agent + "#station-inbox"
			}
		case "turn", "escalation":
			if stationLabel.MatchString(agent) && online[n.Subject] {
				r.URL = "/agent/" + agent + "#station-controls"
				r.Action = "Open session controls"
			}
		case "failed":
			r.Title = "Delivery to " + agent + " failed"
		}
		s.decisionFields(&r, n, workByEvent[n.Event], label)
		if r.HumanDecision {
			r.About = "" // The decision's summary is its title.
		}
		if r.HumanDecision && n.Kind == "sent" && n.MessageKind == "request" {
			r.Action = "Reply to " + agent
		}
		d := &needDetail{Row: r, Text: t.detail, waiting: map[string]string{}, Head: n.Head, Observations: otherReplies[n.Event]}
		if r.OwnerDecision {
			d.Text = agent + " is waiting on decision from owner."
		} else if n.Kind == "decision" {
			d.Text = "The campaign lead owns this decision."
		}
		// A board question is answered on the board and offers no Reply.
		if n.Kind == "sent" && n.MessageKind == "request" && !n.Board {
			d.Reply = &needReply{}
			switch {
			case n.Replied != nil:
				d.Reply.Reason = "Already replied"
				d.Row.Replied = n.Replied
			case n.Closed:
				d.Reply.Reason = "Already ended: the request has closed"
			default:
				if n.Revision > 0 {
					d.Reply.Decision = &needDecision{n.Event, n.Revision, core.SwarmDecisionChoices, core.SwarmDecisionReasonLimit}
				}
			}
		}
		openRequest(d, n)
		for a, why := range waitByEvent[n.Event] {
			d.waiting[a] = why
		}
		d.Row.Waiting = len(d.waiting)
		for _, pair := range pairs[n.Event] {
			d.Group = pair.Group
			// A different unanswered member of a group cannot make the
			// publisher wait on this recipient's delivery.
			if pair.Group != "" && pair.Open() && pair.Delivery == n.ID && online[pair.Sender] {
				d.waiting[pair.Sender] = "Asked for a reply"
				d.Row.Waiting = len(d.waiting)
			}
			d.Requests = append(d.Requests, rowRequest{label(pair.Recipient), pair.State, pair.Replied, pair.Code == "operator_cancelled"})
		}
		if n.Kind == "sent" && !n.Head {
			d.Refusal = "Not eligible to acknowledge"
			if n.Ahead > 0 {
				d.Refusal = fmt.Sprintf("Not next: %d earlier in your inbox", n.Ahead)
			}
			if n.Leased {
				d.Refusal = "A session holds this delivery"
			}
		}
		if n.Head {
			headTitle, headKey = r.Title, r.Key
		}
		out.details[key] = d
		switch n.Kind {
		case "stalled":
			causes[key] = n.Kind + "/" + lineID + "/" + n.Cause
		case "checkpoint":
			causes[key] = n.Kind + "/" + lineID
		case "timeout", "failed", "stopped":
			causes[key] = n.Kind + "/" + n.Cause
		}
	}
	groups := map[string][]needRow{}
	waiters := map[string]bool{}
	decisions := decisionRead{Rows: []needRow{}, Coverage: "complete"}
	if f.Operator != "" && s.collection != "" {
		decisions.Scope = &decisionScope{
			Principal:  alertID(s.collection, "desk-principal", []string{f.Operator}),
			Collection: alertID(s.collection, "desk-collection", nil),
			Generation: f.Generation,
		}
	}
	if f.Attention.DecisionPartial {
		decisions.Coverage = "partial"
	}
	if !now.IsZero() {
		at := now.UTC()
		decisions.ReadAt = &at
	}
	for key, d := range out.details {
		if headTitle != "" && d.Row.Kind == "Sent to you" && !d.Head {
			d.Next = headKey
			d.Refusal += ". First acknowledge " + headTitle + "."
		}
		incidents[key] = append(incidents[key], d.Row.Title)
		slices.Sort(incidents[key])
		d.Row.AlertID = alertID(s.collection, key, incidents[key])
		r := d.Row
		// Count each source row once, before the legacy standing split and
		// browse caps. Board deliveries qualify only on the question route.
		// Distinct sources remain distinct until they declare a shared choice.
		if r.HumanDecision {
			decisions.Rows = append(decisions.Rows, r)
		}
		deadline := time.Time{}
		if r.Since != nil {
			deadline = r.Since.Add(24 * time.Hour)
		}
		if !r.Gate && r.Waiting == 0 && (r.stopped || r.Kind == "Stopped" || (!deadline.IsZero() && !deadline.After(now))) {
			out.list.Standing = append(out.list.Standing, r)
			continue
		}
		if !r.Gate && r.Waiting == 0 && deadline.After(now) && (out.transition.IsZero() || deadline.Before(out.transition)) {
			out.transition = deadline
		}

		out.currentLines[rowLines[key]] = true
		if cause := causes[key]; cause != "" {
			groups[cause] = append(groups[cause], r)
		} else {
			out.list.Current = append(out.list.Current, r)
		}
	}
	for cause, members := range groups {
		slices.SortFunc(members, needOrder)
		if len(members) == 1 {
			out.list.Current = append(out.list.Current, members[0])
			continue
		}
		r := members[0]
		r.Key = s.needKey("group", cause)
		r.Members = len(members)
		phrase := map[string]string{"Failed": "deliveries failed with the same code", "Stalled": "sessions stalled on this line", "Timed out": "waits timed out on the same event", "Checkpoint": "checkpoints missed on this line", "Stopped": "stopped sessions with work in their inboxes"}
		r.Title = fmt.Sprintf("%d %s", len(members), phrase[r.Kind])
		r.Agent = ""
		r.Action = "Review group"
		r.URL = ""
		d := &needDetail{Text: "These rows have the same cause.", Members: members, waiting: map[string]string{}}
		for _, m := range members {
			if m.newest.After(r.newest) {
				r.newest = m.newest
			}
			if m.Line != r.Line {
				r.Line = ""
			}
			if m.Since != nil && (r.Since == nil || m.Since.Before(*r.Since)) {
				r.Since = m.Since
			}
			for a, v := range out.details[m.Key].waiting {
				d.waiting[a] = v
			}
			d.Open = append(d.Open, out.details[m.Key].Open...)
		}
		r.Waiting = len(d.waiting)
		parts := make([]string, 0, len(members))
		for _, member := range members {
			parts = append(parts, member.AlertID)
		}
		slices.Sort(parts)
		r.AlertID = alertID(s.collection, r.Key, parts)
		d.Row = r
		out.details[r.Key] = d
		out.list.Current = append(out.list.Current, r)
	}
	// Keep grouped diagnostics available without counting them as owner work.
	current := out.list.Current
	out.list.Current = nil
	for _, r := range current {
		d := out.details[r.Key]
		rootDecision := strings.HasPrefix(r.Key, "decision:") && !r.OwnerDecision
		diagnostic := r.Group == "Look at" && !slices.ContainsFunc(d.Open, func(o needOpen) bool { return o.Reason == "" })
		if rootDecision || diagnostic {
			out.list.Standing = append(out.list.Standing, r)
			continue
		}
		out.list.Current = append(out.list.Current, r)
		for a := range d.waiting {
			waiters[a] = true
		}
	}
	slices.SortFunc(out.list.Current, needOrder)
	slices.SortFunc(out.list.Standing, func(a, b needRow) int {
		if a.Kind != b.Kind {
			return strings.Compare(a.Kind, b.Kind)
		}
		return needOrder(a, b)
	})
	for _, detail := range out.details {
		for _, principal := range slices.Sorted(maps.Keys(detail.waiting)) {
			detail.Waiters = append(detail.Waiters, needWaiter{label(principal), detail.waiting[principal]})
		}
		detail.waiting = nil
	}
	out.list.Waiting = len(waiters)
	for i, r := range out.list.Current {
		if r.Gate {
			out.list.Gates++
			if i >= 4 {
				out.preview.OtherGates = append(out.preview.OtherGates, r.Title)
			}
		}
		if r.Since != nil && (out.preview.Oldest == nil || r.Since.Before(*out.preview.Oldest)) {
			out.preview.Oldest = r.Since
		}
	}
	out.preview.Rows = slices.Clone(out.list.Current[:min(4, len(out.list.Current))])
	for i := range out.preview.Rows {
		out.preview.Rows[i].About = ""
	}
	out.preview.Count = len(out.list.Current)
	out.preview.Gates = out.list.Gates
	out.preview.Waiting = len(waiters)
	out.preview.Standing = len(out.list.Standing)
	slices.SortFunc(decisions.Rows, decisionOrder)
	decisions.Count = len(decisions.Rows)
	out.list.Decisions = decisions
	decisions.Rows = decisions.Rows[:min(3, len(decisions.Rows))]
	out.preview.Decisions = decisions
	return out
}

// scopeGrant requires this session's open Needs stream and a healthy store
// observation since that connection began. A broken census or pane reader
// has no bearing on acknowledging the operator's delivery.
func (s *swarmServer) scopeGrant(session, key, window string) (int64, bool) {
	h := &s.plant
	h.mu.Lock()
	defer h.mu.Unlock()
	l, ok := h.leases[key]
	v := h.current
	now := s.now()
	ok = ok && l.session == session && l.scope == "needs" && window != "" && l.window == window && window == h.window && !l.partial && v.store == "live" && !v.db.IsZero() && !v.db.Before(l.started) && !now.Before(v.db) && now.Sub(v.db) <= 10*time.Second && now.Sub(l.seen) < 30*time.Second
	return h.generation, ok
}

func (s *swarmServer) factoryNeedHTTP(w http.ResponseWriter, r *http.Request, session string) {
	if r.URL.Path == "/api/swarm/needs/reply" {
		s.factoryNeedReply(w, r, session)
		return
	}
	if r.URL.Path == "/api/swarm/needs/cancel-preview" || r.URL.Path == "/api/swarm/needs/cancel" {
		s.factoryNeedCancel(w, r, session)
		return
	}
	if r.URL.Path == "/api/swarm/needs/acknowledge" {
		if r.Method != http.MethodPost {
			swarmMethod(w, http.MethodPost)
			return
		}
		var req struct {
			Key       string `json:"key"`
			RequestID string `json:"request_id"`
			Stream    string `json:"stream"`
			Window    string `json:"window"`
		}
		if !decodeSwarmBody(w, r, &req) {
			return
		}
		gen, ok := s.scopeGrant(session, req.Stream, req.Window)
		if !ok {
			swarmRefuse(w, 409, "VERSION_CONFLICT", "Read a fresh Needs you snapshot.")
			return
		}
		id, ok := strings.CutPrefix(req.Key, "sent:")
		if !ok {
			http.NotFound(w, r)
			return
		}
		err := s.store.AcknowledgePlantDelivery(r.Context(), s.collection, req.RequestID, id, gen)
		s.plant.mu.Lock()
		select {
		case s.plant.refresh <- struct{}{}:
		default:
		}
		s.plant.mu.Unlock()
		var conflict *core.PlantInboxConflict
		if errors.As(err, &conflict) {
			next := ""
			if conflict.Next != "" {
				next = "sent:" + conflict.Next
			}
			writeSwarmJSON(w, 409, map[string]string{"code": "VERSION_CONFLICT", "next": next})
			return
		}
		if err != nil {
			writeNeedError(w, err)
			return
		}
		writeSwarmJSON(w, 200, map[string]bool{"acknowledged": true})
		return
	}
	if r.Method != http.MethodGet {
		swarmMethod(w, http.MethodGet)
		return
	}
	key := r.URL.Query().Get("key")
	if r.URL.Path == "/api/swarm/needs/message" {
		id, ok := strings.CutPrefix(key, "sent:")
		if !ok {
			http.NotFound(w, r)
			return
		}
		body, err := s.store.ReadPlantMessage(r.Context(), s.collection, id)
		if err != nil {
			writeNeedError(w, err)
			return
		}
		s.writeMessageBody(r.Context(), w, body, nil)
		return
	}
	ch, release := s.plantSubscribe()
	defer release()
	select {
	case <-r.Context().Done():
		return
	case v := <-ch:
		if v.attention == nil {
			swarmRefuse(w, 503, "UNAVAILABLE", "Store not readable")
			return
		}
		d := v.attention.details[key]
		if d == nil {
			http.NotFound(w, r)
			return
		}
		writeSwarmJSON(w, 200, d)
	}
}

// factoryNeedReply answers one request in the owner's inbox (owner decision
// 3). The reply leaves the delivery in the inbox; acknowledging it stays a
// separate step, in the order of the inbox (AC-94).
func (s *swarmServer) factoryNeedReply(w http.ResponseWriter, r *http.Request, session string) {
	if r.Method != http.MethodPost {
		swarmMethod(w, http.MethodPost)
		return
	}
	var req struct {
		Key       string               `json:"key"`
		RequestID string               `json:"request_id"`
		Stream    string               `json:"stream"`
		Window    string               `json:"window"`
		Summary   string               `json:"summary"`
		Body      string               `json:"body"`
		Issue     *core.IssueSelection `json:"issue,omitempty"`
		// Decision is a scoped choice instead of a free-text reply; the
		// store validates it (CAIRN-1098).
		Decision *core.SwarmDecision `json:"decision,omitempty"`
	}
	if !decodeSwarmBody(w, r, &req) {
		return
	}
	gen, ok := s.scopeGrant(session, req.Stream, req.Window)
	if !ok {
		swarmRefuse(w, 409, "VERSION_CONFLICT", "Read a fresh Needs you snapshot.")
		return
	}
	id, ok := strings.CutPrefix(req.Key, "sent:")
	if !ok {
		http.NotFound(w, r)
		return
	}
	_, err := s.store.ReplySwarmRequest(r.Context(), core.SwarmReplyRequest{SwarmActionRequest: core.SwarmActionRequest{Repo: s.collection, RequestID: req.RequestID}, DeliveryID: id, Summary: req.Summary, Body: req.Body, Generation: gen, Issue: req.Issue, Decision: req.Decision})
	if err == nil {
		s.plant.mu.Lock()
		select {
		case s.plant.refresh <- struct{}{}:
		default:
		}
		s.plant.mu.Unlock()
		writeSwarmJSON(w, 200, map[string]bool{"replied": true})
		return
	}
	if writeReplyRefusal(w, err) {
		return
	}
	if req.Decision != nil && core.Code(err) == "INVALID_REQUEST" {
		// The store's fixed messages say which rule the decision broke.
		var e *core.Error
		if errors.As(err, &e) {
			swarmRefuse(w, 400, "INVALID_REQUEST", e.Message)
			return
		}
	}
	if req.Decision != nil && core.Code(err) == "VERSION_CONFLICT" {
		swarmRefuse(w, 409, "VERSION_CONFLICT", "This decision is for another request or revision. Read the request again before deciding.")
		return
	}
	if req.Issue != nil && core.Code(err) == "VERSION_CONFLICT" {
		swarmRefuse(w, 409, "VERSION_CONFLICT", "The decision evidence changed. Read the current issue before confirming.")
		return
	}
	writeNeedError(w, err)
}

// factoryNeedCancel previews and cancels one pending request in a stopped
// or stalled inbox (owner requirement owner-cancel-request). The delivery must be one
// that the row's current detail lists; the store decides again.
func (s *swarmServer) factoryNeedCancel(w http.ResponseWriter, r *http.Request, session string) {
	preview := r.URL.Path == "/api/swarm/needs/cancel-preview"
	method := http.MethodPost
	if preview {
		method = http.MethodGet
	}
	if r.Method != method {
		swarmMethod(w, method)
		return
	}
	var req struct {
		Key       string `json:"key"`
		Delivery  string `json:"delivery"`
		RequestID string `json:"request_id"`
		Stream    string `json:"stream"`
		Window    string `json:"window"`
		Reason    string `json:"reason"`
		Token     string `json:"preview_token"`
	}
	if preview {
		q := r.URL.Query()
		req.Key, req.Delivery, req.Stream, req.Window = q.Get("key"), q.Get("delivery"), q.Get("stream"), q.Get("window")
	} else if !decodeSwarmBody(w, r, &req) {
		return
	}
	if _, ok := s.scopeGrant(session, req.Stream, req.Window); !ok {
		swarmRefuse(w, 409, "VERSION_CONFLICT", "Read a fresh Needs you snapshot.")
		return
	}
	ch, release := s.plantSubscribe()
	defer release()
	var v plantObservation
	select {
	case <-r.Context().Done():
		return
	case v = <-ch:
	}
	var open *needOpen
	if v.attention != nil {
		if d := v.attention.details[req.Key]; d != nil {
			for i := range d.Open {
				if d.Open[i].ID == req.Delivery {
					open = &d.Open[i]
				}
			}
		}
	}
	// A request that this session previewed in this window stays reachable
	// after it ended, so a retry reads back the committed outcome.
	grantKey := session + "/" + req.Delivery
	s.cancelMu.Lock()
	if open != nil {
		if s.cancelGrants == nil {
			s.cancelGrants = map[string]needCancelGrant{}
		}
		for k, g := range s.cancelGrants {
			if g.window != req.Window {
				delete(s.cancelGrants, k)
			}
		}
		s.cancelGrants[grantKey] = needCancelGrant{req.Window, req.Key, open.consumer, open.To}
	} else if g, ok := s.cancelGrants[grantKey]; ok && g.window == req.Window && g.key == req.Key {
		open = &needOpen{consumer: g.consumer, To: g.to, ID: req.Delivery}
	}
	s.cancelMu.Unlock()
	if open == nil || v.facts == nil {
		http.NotFound(w, r)
		return
	}
	view := func(p core.SwarmCancelPreview) map[string]any {
		return cancelPreviewView(p, open.To, v.facts.Attention.Labels)
	}
	if preview {
		p, err := s.previewRequestCancel(r.Context(), s.collection, req.Delivery, open.consumer)
		if err != nil {
			writeNeedError(w, err)
			return
		}
		writeSwarmJSON(w, 200, view(p))
		return
	}
	result, err := s.cancelRequest(r.Context(), core.SwarmRequestCancelRequest{
		SwarmActionRequest: core.SwarmActionRequest{Repo: s.collection, RequestID: req.RequestID},
		DeliveryID:         req.Delivery, Reason: req.Reason, PreviewToken: req.Token, Consumer: open.consumer,
	})
	var conflict *core.SwarmPreviewConflict
	if errors.As(err, &conflict) {
		writeSwarmJSON(w, 409, map[string]any{"error": "The delivery changed. Review the new preview.", "preview": view(conflict.Preview)})
		return
	}
	if err != nil {
		writeNeedError(w, err)
		return
	}
	s.plant.mu.Lock()
	select {
	case s.plant.refresh <- struct{}{}:
	default:
	}
	s.plant.mu.Unlock()
	writeSwarmJSON(w, 200, map[string]string{"outcome": result.Outcome})
}

var needCredentialURL = regexp.MustCompile(`(?i)[a-z][a-z0-9+.-]*://[^/\s?#]*@`)

var fullGitObjectID = regexp.MustCompile(`^(?:[[:xdigit:]]{40}|[[:xdigit:]]{64})$`)

func (s *swarmServer) needSafeBody(ctx context.Context, body string) bool {
	if strings.Contains(body, "```board-card") || needCredentialURL.MatchString(body) ||
		swarmPromptMaskCredentials(body) != body || s.plantNameHasToken(body) {
		return false
	}
	var candidates []string
	for _, run := range swarmPromptLongToken.FindAllString(body, -1) {
		if !swarmPromptTokenLike(run) {
			continue
		}
		if !fullGitObjectID.MatchString(run) {
			return false
		}
		candidates = append(candidates, strings.ToLower(run))
	}
	return len(candidates) == 0 || verifiedBodyCommits(ctx, s.collection, candidates)
}

// Check object type and full ID together, using only the configured repository.
// A missing repository, unavailable Git, or incomplete batch withholds the body.
func verifiedBodyCommits(ctx context.Context, repo string, ids []string) bool {
	dir, err := filepath.Abs(repo)
	if err != nil || repo == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "--no-lazy-fetch", "--no-replace-objects",
		"-c", "protocol.allow=never", "cat-file", "--batch-check=%(objectname) %(objecttype)")
	cmd.Dir = dir
	cmd.Env = []string{"GIT_CEILING_DIRECTORIES=" + filepath.Dir(dir), "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1"}
	cmd.Stdin = strings.NewReader(strings.Join(ids, "\n") + "\n")
	output, err := cmd.Output()
	if err != nil {
		return false
	}
	var expected strings.Builder
	for _, id := range ids {
		fmt.Fprintln(&expected, id, "commit")
	}
	return string(output) == expected.String()
}

// New view routes expose fixed failure text. Database and collector errors can
// carry service details that belong neither in an HTTP answer nor in a log.
func writeNeedError(w http.ResponseWriter, err error) {
	if errors.Is(err, context.Canceled) || errors.Is(err, errSwarmSessionEnded) {
		swarmRefuse(w, 401, "UNAUTHENTICATED", "The session ended.")
		return
	}
	switch code := core.Code(err); code {
	case "NOT_FOUND", "AUTHORITY_DENIED":
		swarmRefuse(w, 404, "NOT_FOUND", "This delivery is unavailable.")
	case "INVALID_REQUEST":
		swarmRefuse(w, 400, code, "Invalid request.")
	case "VERSION_CONFLICT", "IDEMPOTENCY_CONFLICT":
		swarmRefuse(w, 409, code, "The inbox changed. Read its current head.")
	case "UNSUPPORTED_CONTROL":
		// A cancel that a live lease or an agent's turn refuses.
		swarmRefuse(w, 409, code, "A session or a turn holds this delivery.")
	default:
		swarmRefuse(w, 503, "UNAVAILABLE", "Store not readable.")
	}
}
