package core

import (
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// SwarmDecision is a scoped choice on one request in the operator's inbox
// (CAIRN-1098, plan C09). It is sent with a reply instead of free text, and
// the store validates it against the exact delivery, request event and
// request revision (the record version the request carries) for the
// authenticated operator. The reply it produces is an ordinary response: it
// names the request as its cause, so existing clients read it as a plain
// reply. A recorded decision is evidence for the requester only. It starts
// nothing and grants no authority: any action that follows needs its own.
type SwarmDecision struct {
	Choice string `json:"choice"`
	Reason string `json:"reason,omitempty"`
	// RequestEventID and Revision name the prompt the operator saw. A
	// decision meant for another request, or for another revision of it, is
	// refused instead of being applied to the delivery it was sent with.
	RequestEventID string `json:"request_event_id"`
	Revision       int    `json:"revision"`
}

// SwarmDecisionChoices is the fixed vocabulary. The page shows the same set.
var SwarmDecisionChoices = []string{"accept", "revise", "defer"}

// SwarmDecisionReasonLimit bounds the reason in characters.
const SwarmDecisionReasonLimit = 280

// SwarmDecisionMismatch is the refusal for a decision whose request or
// revision is not the delivery's.
const SwarmDecisionMismatch = "the decision is for another request or revision; read the request again"

// swarmDecisionLineBreak reports a rune that cannot appear in a one-line
// reason: a control character (C0, DEL, C1) or a Unicode line or paragraph
// separator (U+2028, U+2029). The page applies the same rule.
func swarmDecisionLineBreak(r rune) bool {
	return unicode.IsControl(r) || r == '\u2028' || r == '\u2029'
}

// The reason limit counts Unicode code points, here and on the page (not
// UTF-16 units, so a supplementary character counts once).
func validateSwarmDecision(d *SwarmDecision) error {
	if !slices.Contains(SwarmDecisionChoices, d.Choice) {
		return failure("INVALID_REQUEST", "a decision is one of "+strings.Join(SwarmDecisionChoices, ", "))
	}
	if !utf8.ValidString(d.Reason) {
		return failure("INVALID_REQUEST", "a decision reason must be UTF-8 text")
	}
	if strings.IndexFunc(d.Reason, swarmDecisionLineBreak) >= 0 {
		return failure("INVALID_REQUEST", "a decision reason is one line of text")
	}
	if d.Reason != strings.TrimSpace(d.Reason) {
		return failure("INVALID_REQUEST", "a decision reason has no leading or trailing spaces")
	}
	if utf8.RuneCountInString(d.Reason) > SwarmDecisionReasonLimit {
		return failure("INVALID_REQUEST", fmt.Sprintf("a decision reason has at most %d characters", SwarmDecisionReasonLimit))
	}
	if d.Choice == "revise" && d.Reason == "" {
		return failure("INVALID_REQUEST", "a revise decision needs a reason")
	}
	if err := validID(d.RequestEventID); err != nil {
		return err
	}
	if d.Revision < 1 {
		return failure("INVALID_REQUEST", "a decision names the request revision it answers")
	}
	return nil
}

// swarmDecisionReply is the summary and body the store writes for a
// decision. The body is plain text that existing clients show as a reply;
// the last line states what the decision is not.
func swarmDecisionReply(d SwarmDecision) (string, string) {
	summary := "Decision: " + d.Choice
	lines := []string{summary}
	if d.Reason != "" {
		lines = append(lines, "Reason: "+d.Reason)
	}
	lines = append(lines, fmt.Sprintf("Request %s, revision %d.", d.RequestEventID, d.Revision),
		"This records the operator's decision as evidence. It starts no action and grants no authority.")
	return summary, strings.Join(lines, "\n")
}
