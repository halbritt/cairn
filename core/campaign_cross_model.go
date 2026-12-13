package core

import (
	"slices"
	"strings"
)

func crossModelBlocker(role string) CampaignStaffingBlocker {
	return CampaignStaffingBlocker{Role: role, Code: "cross_model_unavailable", Detail: "Cross-model review requires known, different builder and reviewer models on separate capacity."}
}

// A change of effort, context window or punctuation is not a second model.
// Compare the model ID, never a route, harness, slot or subscription name.
func reviewModel(id string) string {
	id = strings.ToLower(strings.TrimSpace(id))
	if i := strings.LastIndexByte(id, '['); i >= 0 && strings.HasSuffix(id, "]") {
		id = strings.TrimSpace(id[:i])
	}
	parts := strings.FieldsFunc(id, func(c rune) bool { return !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9') })
	if len(parts) > 1 {
		switch parts[len(parts)-1] {
		case "low", "medium", "high", "xhigh", "max", "ultra", "minimal":
			parts = parts[:len(parts)-1]
		}
	}
	name := strings.Join(parts, "-")
	switch name {
	case "unknown", "auto", "default", "unspecified", "none", "n-a":
		return ""
	}
	return name
}

func distinctReviewModels(a, b string) bool {
	a, b = reviewModel(a), reviewModel(b)
	return a != "" && b != "" && !campaignStartModelMatches(a, b) && !campaignStartModelMatches(b, a)
}

// The unrestricted optimum collided. Partition by builder model, exclude
// matching reviewers and reuse the capacity matcher for the remaining choices.
// Compare complete plans by coverage first, then the original per-role ranks.
// The no-builder case keeps a useful partial plan when no pair is available.
func selectCrossModelAssignments(options [][]staffingChoice, b, r int) []CampaignStaffingAssignment {
	trial := slices.Clone(options)
	trial[b] = nil
	best := selectStaffingAssignments(trial)
	seen := map[string]bool{}
	for _, builder := range options[b] {
		model := builder.assignment.Model
		if seen[model] {
			continue
		}
		seen[model] = true
		trial[b] = slices.DeleteFunc(slices.Clone(options[b]), func(c staffingChoice) bool { return c.assignment.Model != model })
		trial[r] = slices.DeleteFunc(slices.Clone(options[r]), func(c staffingChoice) bool { return !distinctReviewModels(model, c.assignment.Model) })
		candidate := selectStaffingAssignments(trial)
		if betterStaffingPlan(candidate, best) {
			best = candidate
		}
	}
	return best
}

func betterStaffingPlan(a, b []CampaignStaffingAssignment) bool {
	delta := 0
	for i := range a {
		if a[i].CandidateID != "" {
			delta++
		}
		if b[i].CandidateID != "" {
			delta--
		}
	}
	if delta != 0 {
		return delta > 0
	}
	for i := range a {
		if a[i].Rank != b[i].Rank {
			return b[i].Rank == 0 || (a[i].Rank > 0 && a[i].Rank < b[i].Rank)
		}
	}
	return false
}
