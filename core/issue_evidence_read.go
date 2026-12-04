package core

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"
)

type IssueSummary struct {
	IssueReference
	Key   string `json:"key"`
	State string `json:"state"`
}

type issueRead struct {
	issue      IssueEvidence
	incomplete bool
	bound      bool
	source     string
}
type IssueTextPolicy func(string) bool

// Form the source set from current explicit associations and the operator's
// causal response. Do not join on message wording, agent label or correlation
// alone. Anchor and member bodies never leave the store on inventory reads.
const issueReadSQL = `WITH scopes AS (
 SELECT i.*,a.event_id AS anchor,a.publisher AS executor,a.correlation_id
 FROM cairn.issue_evidence i JOIN cairn.agent_delivery d USING(delivery_id)
 JOIN cairn.agent_event a USING(event_id)
 WHERE i.repo=$1 AND i.owner=$2 AND d.consumer=i.owner AND a.repo=i.repo
 AND a.kind='request' AND a.destination_type='agent' AND a.destination_name=i.owner
 AND ($3::uuid IS NULL OR i.delivery_id=$3)
), links AS (
 SELECT DISTINCT ON(l.issue_id,l.event_id) l.* FROM scopes s JOIN cairn.issue_evidence_link l USING(issue_id)
 ORDER BY l.issue_id,l.event_id,l.revision DESC
), sources AS (
 SELECT s.issue_id,s.anchor event_id,'request' role,'Decision request' reason, false bound FROM scopes s
 UNION ALL SELECT l.issue_id,l.event_id,'member',l.reason,false FROM links l WHERE l.linked
 UNION ALL SELECT s.issue_id,r.event_id,'instruction','Causal reply to request',ei.event_id IS NOT NULL FROM scopes s
 CROSS JOIN LATERAL (SELECT e.event_id FROM cairn.agent_event e
 WHERE e.repo=s.repo AND e.publisher=s.owner AND e.kind='response' AND e.destination_type='agent' AND e.destination_name=s.executor
 AND e.causation_id=s.anchor AND e.correlation_id IS NOT DISTINCT FROM s.correlation_id
 ORDER BY e.position LIMIT 1) r
 LEFT JOIN cairn.issue_evidence_instruction ei ON ei.issue_id=s.issue_id AND ei.event_id=r.event_id
), revisions AS (SELECT issue_id,max(revision) revision FROM links GROUP BY issue_id)
SELECT s.issue_id::text,s.delivery_id::text,coalesce(revisions.revision,1),s.objective,s.artifact,s.artifact_revision,s.operation,s.postcondition,s.additional_conditions,s.verifier,s.executor,
 x.role,x.reason,x.bound,e.event_id::text,e.record_id::text,e.version,e.publisher,e.created_at,v.written_at,
 greatest(CASE WHEN latest.version<>e.version THEN latest.written_at END, CASE WHEN d.superseded_by IS NOT NULL THEN d.completed_at END),
 v.observed_writer=e.publisher, m.current_version=e.version AND d.superseded_by IS NULL,CASE WHEN ` + issueSourceAvailable + ` THEN v.body END,
 d.delivery_id::text,d.consumer,CASE WHEN d.state='leased' AND d.lease_until<=transaction_timestamp() THEN 'lease_expired' ELSE d.state END
FROM scopes s JOIN sources x USING(issue_id) LEFT JOIN revisions USING(issue_id)
JOIN cairn.agent_event e ON e.event_id=x.event_id AND e.repo=s.repo ` + issueSourceJoins + `
JOIN cairn.agent_delivery d ON d.event_id=e.event_id AND e.destination_type='agent' AND d.consumer=e.destination_name
 AND d.consumer=CASE WHEN x.role='instruction' THEN s.executor ELSE s.owner END
ORDER BY s.issue_id,e.position`

func (s *Store) readIssues(ctx context.Context, repo, id, event string, safe IssueTextPolicy) ([]issueRead, error) {
	repo, err := s.swarmRepo(repo)
	if err != nil {
		return nil, err
	}
	if safe == nil || (id != "" && validID(id) != nil) || (event != "" && validID(event) != nil) {
		return nil, swarmDeliveryNotFound()
	}
	tx, err := s.beginSwarmRead(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(context.Background())
	var gen int64
	var at time.Time
	if err = tx.QueryRow(ctx, "SELECT generation,transaction_timestamp() FROM cairn.retrieval_generation WHERE singleton").Scan(&gen, &at); err != nil {
		return nil, err
	}
	var filter *string
	if id != "" {
		filter = &id
	}
	rows, err := tx.Query(ctx, issueReadSQL, repo, s.channel.Principal, filter)
	if err != nil {
		return nil, err
	}
	var out []issueRead
	var current *issueRead
	for rows.Next() {
		var it IssueEvidence
		var m IssueMember
		var d IssueCustody
		var delivery, role string
		var bound, original bool
		var body *string
		if err = rows.Scan(&it.IssueID, &delivery, &it.Revision, &it.Objective, &it.Artifact, &it.ArtifactRevision, &it.Operation, &it.Condition, &it.AdditionalConditions, &it.Verifier, &it.Executor, &role, &m.Reason, &bound, &m.EventID, &m.Record.RecordID, &m.Record.Version, &m.Producer, &m.RecordedAt, &m.SourceWrittenAt, &m.SupersededAt, &original, &m.Current, &body, &d.DeliveryID, &d.Recipient, &d.State); err != nil {
			rows.Close()
			return nil, err
		}
		if current == nil || current.issue.IssueID != it.IssueID {
			it.Key = "sent:" + delivery
			it.Generation = gen
			it.ReadAt = at
			it.Members = []IssueMember{}
			out = append(out, issueRead{issue: it})
			current = &out[len(out)-1]
		}
		if body == nil || !safe(*body) || !safe(m.Producer) || !safe(m.Reason) {
			current.incomplete = true
			continue
		}
		m.Kind = role
		m.Qualification = "observed"
		switch role {
		case "request":
			current.issue.Request = m
		case "instruction":
			current.issue.Instruction = &m
			current.issue.Custody = &d
			current.bound = bound
		default:
			m.IssueReport = parseIssueReport(*body)
			if !original {
				m.IssueReport = IssueReport{Kind: "observation"}
			}
			if !safe(m.Artifact) || !safe(m.ArtifactRevision) || !safe(m.Operation) || !safe(m.Condition) || !safe(m.Method) || !safe(m.Result) {
				current.incomplete = true
				continue
			}
			current.issue.Members = append(current.issue.Members, m)
		}
		// Raw source inspection keeps the existing open-inbox gate. The owner can
		// also inspect their own reply. A historical member retains its safe typed
		// fields, but acknowledging the delivery ends raw inbound body access.
		if m.EventID == event && (role == "instruction" || d.State == "pending" || d.State == "leased") {
			current.source = *body
		}
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return nil, err
	}
	visible := out[:0]
	for i := range out {
		r := &out[i]
		it := &r.issue
		if it.Request.EventID == "" || !safe(it.Objective) || !safe(it.Artifact) || !safe(it.ArtifactRevision) || !safe(it.Operation) || !safe(it.Condition) || !safe(it.Verifier) || slices.ContainsFunc(it.AdditionalConditions, func(c string) bool { return !safe(c) }) {
			continue
		}
		it.evaluate(r.bound, r.incomplete)
		visible = append(visible, *r)
	}
	return visible, tx.Commit(ctx)
}

func parseIssueReport(body string) IssueReport {
	var r IssueReport
	// Free-form and malformed payloads remain observations. Only this exact
	// schema can express an execution or check.
	d := json.NewDecoder(strings.NewReader(body))
	d.DisallowUnknownFields()
	if !json.Valid([]byte(body)) || d.Decode(&r) != nil {
		return IssueReport{Kind: "observation"}
	}
	knownKind := r.Kind == "execution" || r.Kind == "check" || r.Kind == "claim"
	validScope := issueText(r.Artifact) && issueText(r.ArtifactRevision) && issueText(r.Condition) && issueText(r.Operation)
	if r.Schema != "cairn.issue-report/1" || !knownKind || !validScope || !issueText(r.Result) ||
		r.ObservedAt == nil || (r.Kind == "check" && !issueText(r.Method)) || (r.After != "" && validID(r.After) != nil) {
		return IssueReport{Kind: "observation"}
	}
	return r
}

func (s *Store) IssueInventory(ctx context.Context, repo string, safe IssueTextPolicy) ([]IssueSummary, error) {
	rows, err := s.readIssues(ctx, repo, "", "", safe)
	if err != nil {
		return nil, err
	}
	out := make([]IssueSummary, 0, len(rows))
	for _, r := range rows {
		it := r.issue
		out = append(out, IssueSummary{it.IssueReference, it.Key, it.State})
	}
	return out, nil
}
func (s *Store) ReadIssueEvidence(ctx context.Context, repo, id string, safe IssueTextPolicy) (IssueEvidence, error) {
	if validID(id) != nil {
		return IssueEvidence{}, swarmDeliveryNotFound()
	}
	rows, err := s.readIssues(ctx, repo, id, "", safe)
	if err != nil {
		return IssueEvidence{}, err
	}
	if len(rows) != 1 {
		return IssueEvidence{}, swarmDeliveryNotFound()
	}
	return rows[0].issue, nil
}
func (s *Store) IssueSource(ctx context.Context, repo, id, event string, safe IssueTextPolicy) (string, error) {
	if validID(id) != nil || validID(event) != nil {
		return "", swarmDeliveryNotFound()
	}
	rows, err := s.readIssues(ctx, repo, id, event, safe)
	if err != nil {
		return "", err
	}
	if len(rows) != 1 || rows[0].source == "" {
		return "", swarmDeliveryNotFound()
	}
	return rows[0].source, nil
}

// Observations are processed in durable event order. A new execution has
// its own checks; late delivery of an older observation cannot supersede a
// later check of the same execution. Each postcondition keeps its own result.
type issueConditionEvidence struct {
	claim, independent, qualified *IssueMember
	material                      time.Time
	stale                         bool
}

func (r *IssueMember) laterThan(prior *IssueMember) bool {
	return prior == nil || r.ObservedAt.After(*prior.ObservedAt) || r.ObservedAt.Equal(*prior.ObservedAt) && r.Result == "fail"
}

func (it *IssueEvidence) evaluate(bound, incomplete bool) {
	it.State = "open"
	it.Coverage = "complete"
	it.Conflict = nil
	if it.Instruction != nil {
		it.State = "instructed"
		it.Instruction.Qualification = "ordinary_reply"
		if bound {
			it.Instruction.Qualification = "bound_instruction"
		}
	}

	conditions := map[string]*issueConditionEvidence{it.Condition: {}}
	for _, c := range it.AdditionalConditions {
		conditions[c] = &issueConditionEvidence{}
	}
	var execution *IssueMember
	for i := range it.Members {
		m := &it.Members[i]
		c := conditions[m.Condition]
		switch {
		case m.Kind == "observation":
			m.Qualification = "observation"
		case m.Artifact != it.Artifact || m.ArtifactRevision != it.ArtifactRevision || c == nil || m.Operation != it.Operation:
			m.Qualification = "outside_scope"
		case !m.Current:
			m.Qualification = "superseded"
			if m.Producer == it.Executor || m.Producer == it.Verifier {
				if m.SupersededAt == nil {
					c.stale = true
				} else if m.SupersededAt.After(c.material) {
					c.material = *m.SupersededAt
				}
			}
		case m.ObservedAt == nil || m.ObservedAt.After(m.SourceWrittenAt) || m.ObservedAt.After(m.RecordedAt):
			m.Qualification = "uncertain_time"
		case m.Kind == "claim":
			m.Qualification = "attributed_claim"
			if m.Producer == it.Executor {
				if (m.Result == "pass" || m.Result == "fail") && m.laterThan(c.claim) {
					c.claim = m
				}
				if m.ObservedAt.After(c.material) {
					c.material = *m.ObservedAt
				}
			}
		case m.Kind == "execution":
			matchesInstruction := bound && it.Instruction != nil && m.After == it.Instruction.EventID && m.ObservedAt.After(it.Instruction.RecordedAt)
			laterExecution := execution == nil || m.ObservedAt.After(*execution.ObservedAt)
			if !matchesInstruction || !laterExecution || m.Producer != it.Executor || m.Result != "applied" || m.Condition != it.Condition {
				m.Qualification = "unqualified_execution"
				continue
			}
			execution = m
			for _, cc := range conditions {
				cc.qualified = nil
				if m.ObservedAt.After(cc.material) {
					cc.material = *m.ObservedAt
				}
			}
			m.Qualification = "qualified_execution"
		case m.Kind == "check":
			m.Qualification = "unqualified_check"
			if m.Producer != it.Verifier || m.Producer == it.Executor || (m.Result != "pass" && m.Result != "fail") {
				continue
			}
			if m.laterThan(c.independent) {
				c.independent = m
			}
			if execution == nil || m.After != execution.EventID || !m.ObservedAt.After(c.material) || !m.laterThan(c.qualified) {
				continue
			}
			c.qualified = m
			m.Qualification = "qualified_check"
		}
	}

	passed, failed := 0, false
	// Prefer the primary condition when several sources disagree.
	for _, name := range append([]string{it.Condition}, it.AdditionalConditions...) {
		c := conditions[name]
		if it.Conflict == nil && c.claim != nil && c.independent != nil && c.claim.Result != c.independent.Result {
			it.Conflict = &IssueConflict{ClaimEvent: c.claim.EventID, CheckEvent: c.independent.EventID}
		}
		if c.qualified == nil {
			continue
		}
		if c.qualified.Result == "fail" {
			failed = true
		} else if !c.stale && c.qualified.ObservedAt.After(c.material) {
			passed++
		}
	}

	if execution != nil {
		switch {
		case failed:
			it.State = "reopened"
		case passed == len(conditions):
			it.State = "verified"
		default:
			it.State = "executed"
		}
	}
	if incomplete {
		it.Coverage = "partial"
		// A journal revision can disclose the number of restricted associations.
		it.Revision = 0
	}
	if incomplete || !it.Request.Current || it.Instruction != nil && !it.Instruction.Current {
		it.State = "unknown"
	}
}
