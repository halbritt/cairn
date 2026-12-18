package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/halbritt/cairn/core"
)

var stationLabel = regexp.MustCompile(`^agent-[1-9][0-9]{0,18}$`)

type stationScope struct {
	identity             core.StationIdentity
	deliveries, messages map[string]bool
	replies              map[string]bool
	// A record scopes reads to visible inbox messages and cancellations to
	// pending requests addressed to the session that left the census.
	record   bool
	requests map[string]string // delivery ID to its recipient principal

	labels map[string]string
}
type stationLink struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}
type stationTarget struct {
	Message string     `json:"message,omitempty"`
	Final   string     `json:"final,omitempty"`
	ID      string     `json:"id"`
	Kind    string     `json:"kind"`
	From    string     `json:"from"`
	Text    string     `json:"text,omitempty"`
	State   string     `json:"state"`
	At      *time.Time `json:"at,omitempty"`
	// Waiting names the online agents that wait on this delivery. Only the
	// record of a session that left the census fills it.
	Waiting []string `json:"waiting,omitempty"`
}
type stationWait struct {
	State string    `json:"state"`
	Guard string    `json:"guard,omitempty"`
	ID    string    `json:"id"`
	Owner string    `json:"owner"`
	On    []string  `json:"on"`
	Until time.Time `json:"until"`
	Own   bool      `json:"own"`
}
type stationMessage struct {
	lineMessage
	ID       string `json:"id"`
	Unseen   bool   `json:"unseen,omitempty"`
	Readable bool   `json:"readable"`
}
type stationLedgerItem struct {
	Kind    string        `json:"kind"`
	Key     string        `json:"key"`
	Status  string        `json:"status"`
	Summary string        `json:"summary"`
	Due     *time.Time    `json:"due,omitempty"`
	Tracker []stationLink `json:"tracker,omitempty"`
}
type stationSent struct {
	To      string    `json:"to"`
	Kind    string    `json:"kind"`
	State   string    `json:"state"`
	Summary string    `json:"summary,omitempty"`
	At      time.Time `json:"at"`
}
type stationHelper struct {
	Label string `json:"label"`
	State string `json:"state"`
}
type factoryStation struct {
	taskDetails
	Identity       directoryAgent      `json:"identity"`
	Ledger         []stationLedgerItem `json:"ledger,omitempty"`
	SentDeliveries []stationSent       `json:"sent_deliveries,omitempty"`
	CensusInvalid  bool                `json:"census_invalid,omitempty"`
	Label          string              `json:"label"`
	State          string              `json:"state"`
	Member         bool                `json:"member"`
	Line           stationLink         `json:"line"`
	Also           []stationLink       `json:"also,omitempty"`
	Role           string              `json:"role,omitempty"`
	Harness        string              `json:"harness,omitempty"`
	Model          string              `json:"model,omitempty"`
	Started        time.Time           `json:"started"`
	Task           string              `json:"task"`
	Source         string              `json:"source"`
	Tracker        []stationLink       `json:"tracker,omitempty"`
	Context        lineContext         `json:"context"`
	Used           int64               `json:"used_tokens"`
	Window         int64               `json:"window_tokens"`
	Injected       *int64              `json:"injected_bytes,omitempty"`
	Pane           string              `json:"pane"`
	Title          string              `json:"title,omitempty"`
	Helpers        []stationHelper     `json:"helpers,omitempty"`
	HelpersKnown   bool                `json:"helpers_known"`
	Held           []stationTarget     `json:"held"`
	Queue          []stationTarget     `json:"queue"`
	Ended          []stationTarget     `json:"ended"`
	Remaining      int                 `json:"remaining"`
	Eligible       int                 `json:"eligible"`
	Oldest         *time.Time          `json:"oldest,omitempty"`
	Outgoing       []lineRequest       `json:"outgoing"`
	Incoming       []lineRequest       `json:"incoming"`
	Waits          []stationWait       `json:"waits,omitempty"`
	Messages       []stationMessage    `json:"messages,omitempty"`
	Replacements   []stationTarget     `json:"replacements,omitempty"`
	// ToYou are this agent's open requests in the owner's inbox, each with
	// its own Reply (owner decision 3).
	ToYou     []stationRequest `json:"to_you,omitempty"`
	ToYouMore int              `json:"to_you_more,omitempty"`
	// Decisions are open decisions of the owner that this agent waits on.
	Decisions []stationLink `json:"decisions,omitempty"`
}

type stationRequest struct {
	ID      string     `json:"id"`
	Text    string     `json:"text,omitempty"`
	At      time.Time  `json:"at"`
	Replied *time.Time `json:"replied,omitempty"`
	Closed  bool       `json:"closed,omitempty"`
}

// stationEnding names how a delivery ended with a fixed word. A failed
// delivery that the owner ended, or that ended with its session, is not
// shown as a failure of the agent.
func stationEnding(final, code string) string {
	if final != "failed" {
		return final
	}
	switch code {
	case "operator_cancelled":
		return "cancelled by the owner"
	case "operator_released":
		return "released by the owner"
	case "consumer_retired":
		return "ended with its stopped session"
	}
	return final
}

func (s *swarmServer) stationSnapshot(ctx context.Context, label string, v plantObservation, last *core.StationFacts) (json.RawMessage, *stationScope, error) {
	var agent plantAgent
	var line *plantLine
	var also []stationLink
	link := func(l *plantLine) stationLink {
		name := l.Name
		if l.Withheld {
			name = "Text withheld"
		}
		return stationLink{name, "/line/" + url.PathEscape(l.ID)}
	}
	for _, l := range v.projection.Lines {
		for _, a := range l.Agents {
			if a.Label == label {
				agent = a
				line = l
			}
		}
		for _, a := range l.Also {
			if a.Label == label {
				also = append(also, link(l))
			}
		}
	}
	if line == nil {
		if v.store == "not readable" {
			return nil, nil, nil
		}
		*last = core.StationFacts{}
		history, err := s.readHistory(ctx, s.collection, label)
		if err != nil {
			return nil, nil, err
		}
		info := map[string]any{"invalid": history.State}
		if v.attention != nil {
			for key, d := range v.attention.details {
				if d.Row.Kind == "Stopped" && d.Row.Agent == label {
					info["needs_key"] = key
					break
				}
			}
		}
		if history.Session.ID != "" {
			host, _ := os.Hostname()
			info["identity"] = s.directoryIdentity(history.Session, swarmPaneView{}, s.now(), host)
			info["last_seen"] = history.Seen
			// An online agent waits on a delivery when it sent that request
			// and has no reply, or holds a registered wait on its event.
			online := map[string]string{}
			for _, a := range v.facts.Sessions {
				online["agent/"+a.ID] = a.Label
			}
			// One event can have a delivery in several inboxes. A registered
			// wait is on the event, so it marks every delivery of it; only the
			// deliveries of this inbox are looked up below.
			waiting := map[string][]string{}
			events := map[string][]string{}
			for _, pair := range v.facts.Attention.Pairs {
				events[pair.Event] = append(events[pair.Event], pair.Delivery)
				if name := online[pair.Sender]; name != "" && pair.Open() && pair.Group == "" {
					waiting[pair.Delivery] = append(waiting[pair.Delivery], name)
				}
			}
			for _, w := range v.facts.Attention.Waits {
				name := online[w.Owner]
				for _, delivery := range events[w.Event] {
					if name != "" && !slices.Contains(waiting[delivery], name) {
						waiting[delivery] = append(waiting[delivery], name)
					}
				}
			}
			// The snapshot carries summaries. Message IDs select a body on demand,
			// and delivery IDs select pending requests for cancellation.
			// Labels for a preview: the senders of this inbox and every agent
			// the plant read names, so the other recipients of a request are
			// named too.
			labels := maps.Clone(v.facts.Attention.Labels)
			if labels == nil {
				labels = map[string]string{}
			}
			for _, a := range v.facts.Sessions {
				labels["agent/"+a.ID] = a.Label
			}
			maps.Copy(labels, history.Labels)
			record := &stationScope{identity: core.StationIdentity{ID: history.Session.ID, Execution: history.Session.Execution, Label: label, Generation: v.facts.Generation},
				record: true, messages: map[string]bool{}, requests: map[string]string{}, labels: labels}
			targets := func(rows []core.StationDelivery) []stationTarget {
				list := []stationTarget{}
				for _, d := range rows {
					from := history.Labels[d.Sender]
					if d.Sender != "" && d.Sender == history.Inbox.Operator {
						from = "You"
					}
					if from == "" {
						from = "Unknown agent"
						if d.Sender != "" && !strings.HasPrefix(d.Sender, "agent/") && !plantUUID.MatchString(d.Sender) {
							from = s.lineSummary(d.Sender)
						}
					}
					t := stationTarget{Message: d.Message, Kind: d.Kind, From: from, State: d.State, Text: s.lineSummary(d.Summary), At: &d.Since}
					if d.Message != "" {
						record.messages[d.Message] = true
					}
					if d.State == "leased" || d.State == "held by a turn" {
						t.At = d.HoldSince
					}
					if d.State == "ended" {
						t.Final = stationEnding(d.Final, history.Codes[d.ID])
						// An ended request stays in scope, without its ID, so
						// a retry of its cancel reads back the outcome.
						if d.Kind == "request" {
							record.requests[d.ID] = "agent/" + history.Session.ID
						}
					} else {
						t.Waiting = waiting[d.ID]
						sort.Strings(t.Waiting)
						if d.Kind == "request" {
							t.ID = d.ID
							record.requests[d.ID] = "agent/" + history.Session.ID
						}
					}
					list = append(list, t)
				}
				return list
			}
			info["held"], info["queue"], info["ended"] = targets(history.Inbox.Held), targets(history.Inbox.Queue), targets(history.Inbox.Ended)
			info["remaining"] = history.Inbox.Remaining
			info["ended_total"] = history.EndedTotal
			data, err := json.Marshal(info)
			return data, record, err
		}
		data, err := json.Marshal(info)
		return data, nil, err
	}
	var identity core.PlantSession
	i := core.StationIdentity{ID: agent.id, Label: label, Generation: v.facts.Generation}
	for _, a := range v.facts.Sessions {
		if a.ID == agent.id {
			identity = a
			i.Execution = a.Execution
			break
		}
	}
	if line.Kind == "campaign" {
		i.Campaign = line.raw
	}
	// Store failure freezes the scoped facts. Host values still follow their own reader.
	f := *last
	if v.store != "not readable" {
		fresh, err := s.readStation(ctx, s.collection, i)
		if err != nil {
			return nil, nil, err
		}
		f = fresh
	}
	if f.Identity != i {
		return nil, nil, fmt.Errorf("station membership changed")
	}
	*last = f
	out := factoryStation{CensusInvalid: v.projection.Invalid != "", Label: label, State: agent.State, Member: i.Campaign != "", Line: link(line), Also: also, Role: s.lineSummary(f.Role), Harness: s.lineSummary(f.Harness), Model: s.lineSummary(f.Model), Started: f.Started, Remaining: f.Remaining}
	sc := &stationScope{identity: i, deliveries: map[string]bool{}, messages: map[string]bool{}, replies: map[string]bool{}, labels: maps.Clone(f.Requests.Labels)}
	name := func(p string) string {
		if p == f.Operator {
			return "You"
		}
		if n := sc.labels[p]; n != "" {
			return n
		}
		if p == "" || strings.HasPrefix(p, "agent/") || plantUUID.MatchString(p) {
			return "Unknown agent"
		}
		return s.lineSummary(p)
	}
	for _, a := range v.facts.Sessions {
		if sc.labels == nil {
			sc.labels = map[string]string{}
		}
		sc.labels["agent/"+a.ID] = a.Label
	}
	targets := func(rows []core.StationDelivery) []stationTarget {
		var list []stationTarget
		for _, d := range rows {
			t := stationTarget{ID: d.ID, Kind: d.Kind, From: name(d.Sender), Text: s.lineSummary(d.Summary), State: d.State, At: &d.Since}
			if d.State == "ended" {
				t.Final = stationEnding(d.Final, f.Codes[d.ID])
			}
			if d.State == "leased" || d.State == "held by a turn" {
				t.At = d.HoldSince
			}
			sc.deliveries[d.ID] = true
			list = append(list, t)
		}
		return list
	}
	out.Queue, out.Held, out.Ended = targets(f.Queue), targets(f.Held), targets(f.Ended)
	if len(f.Queue) > 0 {
		out.Oldest = &f.Queue[0].Since
		out.Eligible = f.Queue[0].Total
	}
	now := s.now()
	p := s.promptView(now)
	prompt := p.Prompts[i.ID]
	if p.Stale || p.Status != "ok" {
		prompt = swarmPrompt{}
	}
	held := ""
	for _, d := range f.Held {
		if d.Kind == "request" && d.Summary != "" {
			held = d.Summary
			break
		}
	}
	panes := s.paneView(now)
	local, _ := os.Hostname()
	out.Identity = s.directoryIdentity(identity, panes, now, local)
	out.Identity.Subscription = s.subscriptionOf(identity.Binding)
	family, observed := panes.family[i.ID+"/"+i.Execution]
	livePanes := plantPaneStatus(panes, now) == "live"
	agy := f.Harness == "agy" || f.Harness == "antigravity"
	out.Task, out.Source = s.lineTask(f.Assignment, f.Task, prompt, held, f.LastSent, p.Unknown[i.ID])
	helper := panes.Helpers[i.ID] == i.Execution
	unknownHelper := agy && (!livePanes || !observed)
	if helper {
		out.Task, out.Source = "Task withheld", "Helper conversation"
	} else if unknownHelper {
		out.Task, out.Source = "Task not known", "Helper status not known"
	} else {
		out.taskDetails = s.taskDetails(i.Campaign, f.Assignment, f.Task, f.LedgerSummary)
	}
	out.Tracker = s.stationTrackers(out.Task, out.ReportedTask)
	for _, item := range f.Ledger {
		key, summary := s.lineSummary(item.ItemKey), s.lineSummary(item.Summary)
		if item.Kind == "assignment" && (helper || unknownHelper) {
			summary = "Task withheld"
		}
		out.Ledger = append(out.Ledger, stationLedgerItem{item.Kind, key, item.Status, summary, item.DueAt, s.stationTrackers(key, summary)})
	}
	for _, d := range f.SentDeliveries {
		out.SentDeliveries = append(out.SentDeliveries, stationSent{name(d.To), d.Kind, d.State, s.lineSummary(d.Summary), d.Since})
	}
	windows := v.windowRead
	out.Context = s.lineContext(i.ID, windows, now)
	if w, ok := windows.Windows[i.ID]; ok && out.Context.Used != nil {
		out.Used, out.Window = w.UsedTokens, w.WindowTokens
	}
	if c := f.Context.Compactions; c != nil && (out.Context.Compactions == nil || *c >= *out.Context.Compactions) {
		out.Context.Compactions = c
		out.Context.Partial, out.Context.CompactionsUnknown = false, false
	}
	out.Injected = f.Context.InjectedBytes
	out.Pane = "Pane not known · pane reader " + plantPaneStatus(panes, now)
	if livePanes {
		out.Pane = "Pane not known · no matching Herdr pane"
		if pane, ok := panes.Panes[i.ID]; ok {
			out.Pane = "Pane not known · workspace or tab number unavailable"
			if !panes.namesRequested {
				out.Pane = "Pane not known · waiting for workspace and tab numbers"
			}
			if pane.workspaceNumber > 0 && pane.tabNumber > 0 {
				out.Pane = fmt.Sprintf("Herdr #%d · tab %d", pane.workspaceNumber, pane.tabNumber)
				for _, text := range []string{pane.workspaceLabel, pane.tabLabel} {
					if text != "" {
						out.Pane += " · " + s.lineSummary(text)
					}
				}
			}
			out.Title = s.lineSummary(pane.TerminalTitle)
		}
		out.HelpersKnown = observed && panes.SkippedStateFiles == 0 || !agy
		for _, helper := range family {
			for _, a := range v.facts.Sessions {
				if a.ID == helper.ID && a.Execution == helper.Execution {
					out.Helpers = append(out.Helpers, stationHelper{a.Label, helper.State})
					break
				}
			}
		}
		sort.Slice(out.Helpers, func(a, b int) bool { return out.Helpers[a].Label < out.Helpers[b].Label })
	}
	groups := s.lineRequests(f.Requests, name)
	index := 0
	for n := 0; n < len(f.Requests.Pairs); {
		first := f.Requests.Pairs[n]
		incoming := false
		end := n
		for end < len(f.Requests.Pairs) && f.Requests.Pairs[end].Event == first.Event {
			pair := f.Requests.Pairs[end]
			incoming = incoming || pair.Recipient == i.Principal() && pair.Open()
			end++
		}
		group := groups[index]
		if first.Sender == i.Principal() && (group.Group == "" || group.Group == "open") {
			out.Outgoing = append(out.Outgoing, group)
		}
		if incoming {
			out.Incoming = append(out.Incoming, group)
		}
		index++
		n = end
	}
	for _, w := range f.Waits {
		if len(out.Waits) == 0 || out.Waits[len(out.Waits)-1].ID != w.ID {
			out.Waits = append(out.Waits, stationWait{ID: w.ID, State: w.State, Owner: name(w.Owner), Until: w.Deadline, Own: w.Owner == i.Principal()})
		}
		row := &out.Waits[len(out.Waits)-1]
		if row.Own && w.State == "waiting" {
			row.Guard = s.waitGuard(i, w.ID)
		}
		if w.On != "" {
			row.On = append(row.On, name(w.On))
		}
	}
	for _, m := range f.Messages {
		sc.messages[m.ID] = m.Readable
		out.Messages = append(out.Messages, stationMessage{lineMessage: lineMessage{name(m.Sender), name(m.To), m.Kind, s.lineSummary(m.Summary), m.At}, ID: m.ID, Unseen: m.Unseen, Readable: m.Readable})
	}
	if v.attention != nil {
		for key, d := range v.attention.details {
			if d.Row.OwnerDecision && d.Row.Agent == label {
				out.Decisions = append(out.Decisions, stationLink{d.Row.Title, "/needs?row=" + url.QueryEscape(key)})
			}
		}
		sort.Slice(out.Decisions, func(a, b int) bool { return out.Decisions[a].URL < out.Decisions[b].URL })
	}
	out.ToYouMore = max(0, f.ToOwnerTotal-len(f.ToOwner))
	for _, r := range f.ToOwner {
		sc.replies[r.Delivery] = true
		out.ToYou = append(out.ToYou, stationRequest{ID: r.Delivery, Text: s.lineSummary(r.Summary), At: r.Since, Replied: r.Replied, Closed: r.Closed})
	}
	for _, r := range f.Replacements {

		out.Replacements = append(out.Replacements, stationTarget{ID: r.ID, Text: s.lineSummary(r.Summary)})
	}
	data, err := json.Marshal(out)
	return data, sc, err
}

func (s *swarmServer) stationTrackers(fields ...string) []stationLink {
	var links []stationLink
	for _, id := range core.SwarmPlaneIssues(fields...) {
		url := ""
		if s.planeURL != "" {
			url = strings.Replace(s.planeURL, "{id}", id, 1)
		}
		links = append(links, stationLink{id, url})
	}
	return links
}
