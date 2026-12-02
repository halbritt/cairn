package main

import (
	"os"
	"strings"
	"time"

	"github.com/halbritt/cairn/core"
)

// directoryAgent is the selected identity of one session. An empty field
// means the source did not report it; the page says so instead of guessing.
type directoryAgent struct {
	Label   string `json:"label"`
	Project string `json:"project"`
	Line    string `json:"line,omitempty"`
	Model   string `json:"model"`
	Harness string `json:"harness"`
	Host    string `json:"host"`
	Pane    string `json:"pane"`
	State   string `json:"state"`
	// Subscription is the name from the server's map, or empty when the
	// binding of the session has no entry there. Only the Station of an
	// online agent sends it.
	Subscription string `json:"subscription,omitempty"`
}

type agentDirectoryView struct {
	Agents  []directoryAgent `json:"agents"`
	Total   int              `json:"total"`
	Panes   string           `json:"panes"`
	Invalid string           `json:"invalid,omitempty"`
}

// directoryHost names the machine that registered the session. A session of
// another machine carries that machine's enrolled ID in its owner; any other
// registered session ran on this host.
func directoryHost(owner, local string) string {
	if remote, ok := strings.CutPrefix(owner, "machine:"); ok {
		name, _, ok := strings.Cut(remote, "/")
		if ok && machineIDPattern.MatchString(name) {
			return name
		}
		return ""
	}
	if owner == "" {
		return ""
	}
	return local
}

// directoryProject shows a project under the rule of its Plant line: a name
// that the line withholds is withheld here as well.
func (s *swarmServer) directoryProject(project string) string {
	if project == "" {
		return ""
	}
	if _, shown := s.plantLineName("project", project); shown == "" {
		return "Text withheld"
	}
	return s.lineSummary(project)
}

func (s *swarmServer) directoryIdentity(a core.PlantSession, panes swarmPaneView, now time.Time, local string) directoryAgent {
	row := directoryAgent{Label: a.Label, Project: s.directoryProject(a.Project), Harness: s.lineSummary(a.Harness), Model: s.lineSummary(a.Model), Host: s.lineSummary(directoryHost(a.Owner, local))}
	if plantPaneStatus(panes, now) == "live" {
		row.Pane = s.lineSummary(panes.Panes[a.ID].paneID)
	}
	return row
}

// agentDirectory lists exactly the agents of the census, so its count is the
// count of Plant. An invalid census lists nobody.
func (s *swarmServer) agentDirectory(f *core.PlantFacts, census plantCensus, panes swarmPaneView, now time.Time) agentDirectoryView {
	out := agentDirectoryView{Agents: []directoryAgent{}, Panes: plantPaneStatus(panes, now)}
	if census.Invalid != "" {
		out.Invalid = census.Invalid
		return out
	}
	type place struct{ state, line string }
	places := make(map[string]place, f.Total)
	for _, line := range census.Lines {
		name := line.Name
		if line.Withheld {
			name = "Text withheld"
		}
		for _, a := range line.Agents {
			places[a.id] = place{a.State, name}
		}
	}
	local, _ := os.Hostname()
	for _, a := range f.Sessions {
		p, ok := places[a.ID]
		if !ok {
			continue
		}
		row := s.directoryIdentity(a, panes, now, local)
		row.State, row.Line = p.state, p.line
		out.Agents = append(out.Agents, row)
	}
	out.Total = len(out.Agents)
	return out
}
