package main

import (
	"crypto/sha256"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/halbritt/cairn/core"
)

// The Plant wire projection contains no raw session IDs, task, prompt, pane
// title, service errors or message envelopes. Line names and editorial headlines are projected through their display filters.
type plantAgent struct {
	id    string // raw identity, used only to validate assignment before serialization
	Label string `json:"label"`
	State string `json:"state"`
}
type plantOther struct {
	Label     string `json:"label"`
	CountedIn string `json:"counted_in"`
}
type plantLine struct {
	Context              *capacityReading `json:"context,omitempty"`
	raw                  string
	ID                   string       `json:"id"`
	Name                 string       `json:"name,omitempty"`
	Kind                 string       `json:"kind"`
	Withheld             bool         `json:"withheld,omitempty"`
	Agents               []plantAgent `json:"agents"`
	Also                 []plantOther `json:"also,omitempty"`
	Offline              int          `json:"offline"`
	Queue                int          `json:"queue"`
	Oldest               *time.Time   `json:"oldest,omitempty"`
	Headline             string       `json:"headline,omitempty"`
	BriefAsOf            *time.Time   `json:"brief_as_of,omitempty"`
	ActiveAssignments    int          `json:"active_assignments,omitempty"`
	CompletedAssignments int          `json:"completed_assignments,omitempty"`
	Idle                 bool         `json:"idle"`
	problem              bool
	working              int
	gate                 bool
}

func (l *plantLine) addQueue(q core.PlantQueue) {
	l.Queue += q.Count
	if q.Count > 0 && (l.Oldest == nil || q.Oldest.Before(*l.Oldest)) {
		l.Oldest = &q.Oldest
	}
}

type plantCensus struct {
	Shift          *factoryShift    `json:"shift,omitempty"`
	Capacity       *capacityPreview `json:"capacity,omitempty"`
	Quota          *quotaPreview    `json:"quota,omitempty"`
	Needs          *needPreview     `json:"needs,omitempty"`
	Total          *int             `json:"total,omitempty"`
	Invalid        string           `json:"invalid,omitempty"`
	States         map[string]int   `json:"states,omitempty"`
	Lines          []*plantLine     `json:"lines"`
	Panes          string           `json:"panes"`
	Helpers        int              `json:"helpers"`
	HelpersUnknown bool             `json:"helpers_unknown,omitempty"`
}

var plantUUID = regexp.MustCompile(`(?i)[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}`)

// A withheld name still needs a stable opaque identity so two withheld names
// cannot combine lines, and none of their text can appear in a URL.
func (s *swarmServer) plantLineName(kind, name string) (string, string) {
	if kind == "no-project" {
		return kind, "No project"
	}
	if plantUUID.MatchString(name) || len(name) > 256 || strings.HasPrefix(name, "~") || strings.ContainsAny(name, "@?#\\") || strings.Contains(name, "://") || strings.Contains(name, "cairn ") || strings.Contains(name, "herdr agent focus") || swarmPromptMask(name) != name || s.plantNameHasToken(name) {
		digest := sha256.Sum256([]byte(kind + "\x00" + name))
		return fmt.Sprintf("%s:~%x", kind, digest[:12]), ""
	}
	return kind + ":" + name, name
}
func (s *swarmServer) plantNameHasToken(name string) bool {
	return s.plantTokenIndex(name) >= 0
}

func (s *swarmServer) plantTokenIndex(text string) int {
	n := s.plantTokenLength
	if n > 0 {
		for i := 0; i+n <= len(text); i++ {
			if sha256.Sum256([]byte(text[i:i+n])) == s.tokenHash {
				return i
			}
		}
	}
	return -1
}

func plantPaneStatus(p swarmPaneView, now time.Time) string {
	if p.Status == "pending" {
		return "waiting"
	}
	if p.Status != "ok" {
		return "not readable"
	}
	if p.ObservedAt.IsZero() || now.Sub(p.ObservedAt) > 30*time.Second {
		return "old"
	}
	return "live"
}

func (s *swarmServer) plantCensus(f core.PlantFacts, p swarmPaneView, now time.Time) plantCensus {
	status := plantPaneStatus(p, now)
	live := status == "live"
	out := plantCensus{Total: &f.Total, States: map[string]int{}, Lines: []*plantLine{}, Panes: status}
	lines := map[string]*plantLine{}
	lineFor := func(kind, name string) *plantLine {
		raw := name
		id, name := s.plantLineName(kind, name)
		if l := lines[id]; l != nil {
			return l
		}
		l := &plantLine{raw: raw, ID: id, Name: name, Kind: kind, Withheld: name == "" && strings.HasPrefix(id, kind+":~"), Agents: []plantAgent{}}
		lines[id] = l
		return l
	}
	online := map[string]bool{}
	seen := map[string]bool{}
	for _, a := range f.Sessions {
		if seen[a.ID] {
			out.Invalid = "duplicate session ID"
		}
		seen[a.ID] = true
		if a.Online {
			online["agent/"+a.ID] = true
		}
	}
	memberships := map[string][]*plantLine{}
	for _, m := range f.Campaigns {
		l := lineFor("campaign", m.Name)
		l.gate = m.Gate
		l.Headline, l.BriefAsOf = s.lineText(m.Headline), m.BriefAsOf
		l.ActiveAssignments, l.CompletedAssignments = m.ActiveAssignments, m.CompletedAssignments
		if m.Member != "" {
			memberships[m.Member] = append(memberships[m.Member], l)
			l.addQueue(f.Queues[m.Member])
			if !online[m.Member] {
				l.Offline++
			}
		}
	}
	for _, a := range f.Sessions {
		if !a.Online {
			continue
		}
		principal := "agent/" + a.ID
		member := memberships[principal]
		var l *plantLine
		if len(member) > 0 {
			l = member[0]
		} else {
			if a.Project == "" {
				l = lineFor("no-project", "")
			} else {
				l = lineFor("project", a.Project)
			}
			l.addQueue(f.Queues[principal])
		}
		if len(member) > 1 {
			for _, other := range member[1:] {
				other.Also = append(other.Also, plantOther{a.Label, l.ID})
			}
		}
		status := ""
		pane, hasPane := p.Panes[a.ID]
		if live {
			status = pane.AgentStatus
		}
		state := "idle"
		switch {
		case live && (a.OwnerTurn || status == "blocked"):
			state = "needs you"
		case a.Stalled:
			state = "stalled"
		case status == "working":
			state = "working"
		case (!live || !hasPane) && a.Reported == "busy":
			state = "busy"
		case status == "done":
			state = "finished"
		}
		l.Agents = append(l.Agents, plantAgent{id: a.ID, Label: a.Label, State: state})

		if state == "needs you" || state == "stalled" {
			l.problem = true
		}
		band := state
		if state == "busy" && live {
			band = "working"
		}
		out.States[band]++
		if band == "working" || band == "busy" {
			l.working++
		}
		if a.Harness == "agy" || a.Harness == "antigravity" {
			switch {
			case live && p.Helpers[a.ID] != "" && p.Helpers[a.ID] == a.Execution:
				out.Helpers++
			default:
				out.HelpersUnknown = true
			}
		}
	}
	lineTotal, stateTotal := 0, 0
	assigned := map[string]bool{}
	for _, l := range lines {
		l.Idle = !l.problem && l.working == 0 && l.Queue == 0 && !l.gate
		for _, a := range l.Agents {
			if (!online["agent/"+a.id] || assigned[a.id]) && out.Invalid == "" {
				out.Invalid = "session counted in multiple lines or absent from online sessions"
			}
			assigned[a.id] = true
			if a.State != "idle" {
				l.Idle = false
			}
		}
		lineTotal += len(l.Agents)
		out.Lines = append(out.Lines, l)
	}
	for _, n := range out.States {
		stateTotal += n
	}
	if out.Invalid == "" && (len(online) != f.Total || len(assigned) != len(online) || stateTotal != f.Total || lineTotal != f.Total) {
		out.Invalid = "line or state total differs from the session count"
	}
	if out.Invalid != "" {
		out.Total = nil
		out.States = nil
	}
	sortPlantLines(out.Lines)
	return out
}

func sortPlantLines(lines []*plantLine) {
	sort.Slice(lines, func(i, j int) bool {
		a, b := lines[i], lines[j]
		if a.problem != b.problem {
			return a.problem
		}
		if a.working != b.working {
			return a.working > b.working
		}
		if len(a.Agents) != len(b.Agents) {
			return len(a.Agents) > len(b.Agents)
		}
		return a.ID < b.ID
	})
}
