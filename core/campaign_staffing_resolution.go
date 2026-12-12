package core

import (
	"cmp"
	"slices"
)

type rankedStaffingAssignment struct {
	assignment CampaignStaffingAssignment
	harness    int
	model      int
	route      int
}

func staffingPreferenceRank(preferred []string, value string) int {
	if index := slices.Index(preferred, value); index >= 0 {
		return index
	}
	return len(preferred)
}

func staffingOptions(role string, prefs CampaignStaffingRolePreferences, candidates []CampaignStaffingCandidate) ([]CampaignStaffingAssignment, CampaignStaffingBlocker) {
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
				assignment: CampaignStaffingAssignment{
					Role: role, CandidateID: candidate.ID, CapacityKey: candidate.CapacityKey,
					Harness: candidate.Harness, Model: candidate.Model, ModelProvenance: candidate.ModelProvenance,
					RouteID: route.ID, RouteProvenance: route.Provenance,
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
	seen := make(map[string]bool, len(candidates))
	options := make([]CampaignStaffingAssignment, 0, len(candidates))
	for _, item := range ranked {
		if !seen[item.assignment.CapacityKey] {
			item.assignment.Rank = len(options) + 1
			options = append(options, item.assignment)
			seen[item.assignment.CapacityKey] = true
		}
	}
	return options, CampaignStaffingBlocker{
		Role: role, Code: "distinct_capacity_unavailable",
		Detail: "Eligible launch capacity is already needed for other roles.",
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
	if order := cmp.Compare(a.assignment.CandidateID, b.assignment.CandidateID); order != 0 {
		return order
	}
	return cmp.Compare(a.assignment.RouteID, b.assignment.RouteID)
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
// candidate that leaves that maximum achievable for the remaining roles.
// A greedy choice without the feasibility check can strand the only reviewer.
func selectStaffingAssignments(options [][]CampaignStaffingAssignment) []CampaignStaffingAssignment {
	selected := make([]CampaignStaffingAssignment, len(options))
	used := make(map[string]bool, len(options))
	remaining := staffingMatchingSize(options, used)
	for i, choices := range options {
		if remaining == 0 {
			break
		}
		for _, candidate := range choices {
			key := candidate.CapacityKey
			if used[key] {
				continue
			}
			used[key] = true
			if staffingMatchingSize(options[i+1:], used) >= remaining-1 {
				selected[i] = candidate
				remaining--
				break
			}
			delete(used, key)
		}
	}
	return selected
}

func staffingMatchingSize(options [][]CampaignStaffingAssignment, reserved map[string]bool) int {
	owners := make(map[string]int, len(options))
	var assign func(int, map[string]bool) bool
	assign = func(role int, seen map[string]bool) bool {
		for _, candidate := range options[role] {
			key := candidate.CapacityKey
			if reserved[key] || seen[key] {
				continue
			}
			seen[key] = true
			if existing, assigned := owners[key]; !assigned || assign(existing, seen) {
				owners[key] = role
				return true
			}
		}
		return false
	}
	for role := range options {
		assign(role, make(map[string]bool))
	}
	return len(owners)
}
