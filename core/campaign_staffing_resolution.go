package core

import (
	"cmp"
	"slices"
)

type staffingChoice struct {
	assignment CampaignStaffingAssignment
	group      string
	groupLimit int
}

type rankedStaffingAssignment struct {
	choice  staffingChoice
	harness int
	model   int
	route   int
}

func staffingPreferenceRank(preferred []string, value string) int {
	if index := slices.Index(preferred, value); index >= 0 {
		return index
	}
	return len(preferred)
}

func staffingOptions(role string, prefs CampaignStaffingRolePreferences, candidates []CampaignStaffingCandidate, cross bool) ([]staffingChoice, CampaignStaffingBlocker) {
	var ranked []rankedStaffingAssignment
	var capabilitiesMatched, selectorsMatched, routesMatched bool
	var routeReasons []string
	for _, candidate := range candidates {
		if !staffingCapabilitiesMatch(prefs.RequiredCapabilities, candidate.Capabilities) {
			continue
		}
		capabilitiesMatched = true
		if !staffingSelectorMatches(prefs.RequiredHarness, candidate.Harness) ||
			!staffingSelectorMatches(prefs.RequiredModel, candidate.Model) {
			continue
		}
		selectorsMatched = true
		for _, route := range candidate.Routes {
			if len(prefs.AllowedRoutes) != 0 && !slices.Contains(prefs.AllowedRoutes, route.ID) {
				continue
			}
			routesMatched = true
			if !route.Ready {
				if route.Reason != "" {
					routeReasons = append(routeReasons, route.Reason)
				}
				continue
			}
			ranked = append(ranked, rankedStaffingAssignment{
				choice: staffingChoice{
					assignment: CampaignStaffingAssignment{
						Role: role, CandidateID: candidate.ID, CapacityKey: candidate.CapacityKey,
						Harness: candidate.Harness, Model: candidate.Model, ModelProvenance: candidate.ModelProvenance,
						RouteID: route.ID, RouteProvenance: route.Provenance,
					},
					group:      candidate.CapacityGroup,
					groupLimit: candidate.CapacityGroupLimit,
				},
				harness: staffingPreferenceRank(prefs.PreferredHarnesses, candidate.Harness),
				model:   staffingPreferenceRank(prefs.PreferredModels, candidate.Model),
				route:   staffingPreferenceRank(prefs.PreferredRoutes, route.ID),
			})
		}
	}
	if len(ranked) == 0 {
		slices.Sort(routeReasons)
		return nil, staffingBlocker(role, len(candidates) != 0, capabilitiesMatched, selectorsMatched, routesMatched, slices.Compact(routeReasons))
	}
	slices.SortFunc(ranked, compareStaffingAssignment)
	seen := make(map[[2]string]bool, len(candidates))
	options := make([]staffingChoice, 0, len(candidates))
	for _, item := range ranked {
		a := item.choice.assignment
		key := [2]string{a.CapacityKey, ""}
		if cross {
			if a.ModelProvenance == "session_configured" || reviewModel(a.Model) == "" {
				continue
			}
			// A single slot can offer more than one model. Keep each option for the pair search.
			key[1] = a.Model
		}
		if !seen[key] {
			item.choice.assignment.Rank = len(options) + 1
			options = append(options, item.choice)
			seen[key] = true
		}
	}
	if cross && len(options) == 0 {
		return nil, crossModelBlocker(role)
	}
	return options, CampaignStaffingBlocker{
		Role: role, Code: "distinct_capacity_unavailable",
		Detail: "Eligible launch capacity is already needed for other roles or at its concurrency limit.",
	}
}

func staffingCapabilitiesMatch(required, available []string) bool {
	for _, capability := range required {
		if !slices.Contains(available, capability) {
			return false
		}
	}
	return true
}

func staffingSelectorMatches(required *string, available string) bool {
	return required == nil || *required == "" || *required == available
}

func compareStaffingAssignment(a, b rankedStaffingAssignment) int {
	if order := cmp.Compare(a.harness, b.harness); order != 0 {
		return order
	}
	if order := cmp.Compare(a.model, b.model); order != 0 {
		return order
	}
	if order := cmp.Compare(a.route, b.route); order != 0 {
		return order
	}
	if order := cmp.Compare(a.choice.assignment.CandidateID, b.choice.assignment.CandidateID); order != 0 {
		return order
	}
	return cmp.Compare(a.choice.assignment.RouteID, b.choice.assignment.RouteID)
}

func staffingBlocker(role string, hasCandidates, capabilitiesMatched, selectorsMatched, routesMatched bool, reasons []string) CampaignStaffingBlocker {
	out := CampaignStaffingBlocker{Role: role}
	switch {
	case !hasCandidates:
		out.Code = "capacity_unavailable"
		out.Detail = "No headless launch candidates are available for this workspace."
	case !capabilitiesMatched:
		out.Code = "required_capability_unavailable"
		out.Detail = "No candidate has all required capabilities."
	case !selectorsMatched:
		out.Code = "required_selector_unavailable"
		out.Detail = "No candidate with the required capabilities matches the required harness and model."
	case !routesMatched:
		out.Code = "permission_route_unavailable"
		out.Detail = "No matching candidate has an allowed permission route."
	default:
		out.Code = "launch_unavailable"
		out.Detail = "Matching permission routes are currently unavailable for launch."
		out.RouteReasons = reasons
	}
	return out
}

// Fill as many roles as possible. In role order, select the highest-ranked
// candidate that leaves that maximum achievable for the remaining roles under
// both distinct capacity keys and aggregate launcher concurrency groups.
// A greedy choice without the feasibility check can strand the only reviewer.
func selectStaffingAssignments(options [][]staffingChoice) []CampaignStaffingAssignment {
	selected := make([]CampaignStaffingAssignment, len(options))
	usedCap := make(map[string]bool, len(options))
	usedGroup := make(map[string]int, len(options))
	remaining := staffingMatchingSize(options, usedCap, usedGroup)
	for i, choices := range options {
		if remaining == 0 {
			break
		}
		for _, choice := range choices {
			key := choice.assignment.CapacityKey
			if usedCap[key] {
				continue
			}
			if choice.group != "" && usedGroup[choice.group] >= choice.groupLimit {
				continue
			}
			usedCap[key] = true
			if choice.group != "" {
				usedGroup[choice.group]++
			}
			if staffingMatchingSize(options[i+1:], usedCap, usedGroup) >= remaining-1 {
				selected[i] = choice.assignment
				remaining--
				break
			}
			delete(usedCap, key)
			if choice.group != "" {
				usedGroup[choice.group]--
				if usedGroup[choice.group] == 0 {
					delete(usedGroup, choice.group)
				}
			}
		}
	}
	return selected
}

type staffingFlowEdge struct {
	to  int
	rev int
	cap int
}

func staffingMatchingSize(options [][]staffingChoice, reservedCap map[string]bool, reservedGroup map[string]int) int {
	if len(options) == 0 {
		return 0
	}
	const source, sink = 0, 1
	roleOffset := 2
	adj := make([][]staffingFlowEdge, roleOffset+len(options))
	addEdge := func(from, to, cap int) {
		adj[from] = append(adj[from], staffingFlowEdge{to: to, rev: len(adj[to]), cap: cap})
		adj[to] = append(adj[to], staffingFlowEdge{to: from, rev: len(adj[from]) - 1, cap: 0})
	}
	addNode := func() int {
		adj = append(adj, nil)
		return len(adj) - 1
	}
	capNode := make(map[string]int)
	groupNode := make(map[string]int)
	for r, choices := range options {
		rNode := roleOffset + r
		addEdge(source, rNode, 1)
		seenRoleCap := make(map[string]bool, len(choices))
		for _, ch := range choices {
			key := ch.assignment.CapacityKey
			if reservedCap[key] || seenRoleCap[key] {
				continue
			}
			remGroup := 0
			if ch.group != "" {
				remGroup = ch.groupLimit - reservedGroup[ch.group]
				if remGroup <= 0 {
					continue
				}
			}
			seenRoleCap[key] = true
			cNode, ok := capNode[key]
			if !ok {
				cNode = addNode()
				capNode[key] = cNode
				if ch.group == "" {
					addEdge(cNode, sink, 1)
				} else {
					gNode, gOK := groupNode[ch.group]
					if !gOK {
						gNode = addNode()
						groupNode[ch.group] = gNode
						addEdge(gNode, sink, remGroup)
					}
					addEdge(cNode, gNode, 1)
				}
			}
			addEdge(rNode, cNode, 1)
		}
	}
	flow := 0
	for {
		visited := make([]bool, len(adj))
		var dfs func(u int) bool
		dfs = func(u int) bool {
			if u == sink {
				return true
			}
			visited[u] = true
			for i := range adj[u] {
				e := &adj[u][i]
				if e.cap <= 0 || visited[e.to] {
					continue
				}
				if dfs(e.to) {
					e.cap--
					adj[e.to][e.rev].cap++
					return true
				}
			}
			return false
		}
		if !dfs(source) {
			break
		}
		flow++
	}
	return flow
}
