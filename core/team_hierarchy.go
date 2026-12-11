package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

const (
	MaxTeamHierarchyDepth            = 16
	MaxCampaignMembers               = 256
	MaxCampaignDescriptionBytes      = 8192
	MaxTeamRoleLabelBytes            = 160
	DefaultMaxCoordinatorAgeSeconds  = 14400
	DefaultMaxCoordinatorCompactions = 3
)

// DefaultCampaignSubscriptionFilter returns the recommended scoped subscription
// filter for a campaign role so team topic broadcasts do not fan out routine
// chatter while preserving blockers and decisions.
func DefaultCampaignSubscriptionFilter(role string) *SubscriptionFilter {
	switch role {
	case "root":
		return &SubscriptionFilter{Actions: []string{"decide", "complete"}, IncludeBlockers: true}
	case "lead", "dispatch":
		return &SubscriptionFilter{DirectReportsOnly: true, IncludeBlockers: true}
	default:
		return &SubscriptionFilter{DirectReportsOnly: true}
	}
}

type SubscriptionFilter struct {
	Kinds             []string `json:"kinds,omitempty"`
	Actions           []string `json:"actions,omitempty"`
	Urgencies         []string `json:"urgencies,omitempty"`
	IncludeBlockers   bool     `json:"include_blockers,omitempty"`
	DirectReportsOnly bool     `json:"direct_reports_only,omitempty"`
	SubtreeOnly       bool     `json:"subtree_only,omitempty"`
}

type EventRouting struct {
	Campaign             string            `json:"campaign,omitempty"`
	RoleAddress          string            `json:"role_address,omitempty"`
	Policy               string            `json:"policy"`
	OutOfChain           bool              `json:"out_of_chain"`
	Rerouted             bool              `json:"rerouted,omitempty"`
	OriginalDestination  *EventDestination `json:"original_destination,omitempty"`
	EffectiveDestination EventDestination  `json:"effective_destination"`
	Lead                 string            `json:"lead,omitempty"`
	Warning              string            `json:"warning,omitempty"`
	LocalOnly            bool              `json:"local_only,omitempty"`
}

type TeamMember struct {
	Repo       string    `json:"repo"`
	Campaign   string    `json:"campaign"`
	Member     string    `json:"member"`
	Lead       string    `json:"lead,omitempty"`
	Role       string    `json:"role"`
	RoleLabel  string    `json:"role_label,omitempty"`
	AssignedBy string    `json:"assigned_by"`
	Active     bool      `json:"active"`
	UpdatedAt  time.Time `json:"updated_at"`
}

type TeamCampaign struct {
	Repo                      string                `json:"repo"`
	Campaign                  string                `json:"campaign"`
	Description               string                `json:"description,omitempty"`
	RoleAddress               string                `json:"role_address"`
	RootAgent                 string                `json:"root_agent"`
	OutOfChainPolicy          string                `json:"out_of_chain_policy"`
	Sensitivity               string                `json:"sensitivity"`
	MaxCoordinatorAgeSeconds  *int                  `json:"max_coordinator_age_seconds,omitempty"`
	MaxCoordinatorCompactions *int                  `json:"max_coordinator_compactions,omitempty"`
	Active                    bool                  `json:"active"`
	Revision                  int64                 `json:"revision"`
	CreatedAt                 time.Time             `json:"created_at"`
	UpdatedAt                 time.Time             `json:"updated_at"`
	Documentarian             *DocumentarianBinding `json:"documentarian,omitempty"`
	Dispatch                  *CampaignRoleBinding  `json:"dispatch,omitempty"`
	Members                   []TeamMember          `json:"members,omitempty"`
}

type SetTeamCampaignRequest struct {
	RequestID                 string  `json:"request_id"`
	Repo                      string  `json:"repo,omitempty"`
	Campaign                  string  `json:"campaign"`
	Description               *string `json:"description,omitempty"`
	RootAgent                 string  `json:"root_agent,omitempty"`
	OutOfChainPolicy          string  `json:"out_of_chain_policy,omitempty"`
	Sensitivity               string  `json:"sensitivity,omitempty"`
	MaxCoordinatorAgeSeconds  *int    `json:"max_coordinator_age_seconds,omitempty"`
	MaxCoordinatorCompactions *int    `json:"max_coordinator_compactions,omitempty"`
	Active                    *bool   `json:"active,omitempty"`
	ExpectedRevision          int64   `json:"expected_revision,omitempty"`
}

type SetTeamMemberRequest struct {
	ExpectedBindingRevision int64             `json:"expected_binding_revision,omitempty"`
	RequestID               string            `json:"request_id"`
	Repo                    string            `json:"repo,omitempty"`
	Campaign                string            `json:"campaign"`
	Member                  string            `json:"member"`
	Lead                    string            `json:"lead,omitempty"`
	Role                    string            `json:"role,omitempty"`
	RoleLabel               *string           `json:"role_label,omitempty"`
	Mandate                 *RecordVersionRef `json:"mandate,omitempty"`
	Active                  *bool             `json:"active,omitempty"`
}

type GetTeamCampaignRequest struct {
	Repo     string `json:"repo,omitempty"`
	Campaign string `json:"campaign"`
}

type ListTeamCampaignsRequest struct {
	Repo       string `json:"repo,omitempty"`
	ActiveOnly bool   `json:"active_only,omitempty"`
	After      string `json:"after,omitempty"`
	Limit      int    `json:"limit,omitempty"`
}

type TeamCampaignPage struct {
	Repo      string         `json:"repo"`
	Campaigns []TeamCampaign `json:"campaigns"`
	NextAfter string         `json:"next_after,omitempty"`
	More      bool           `json:"more"`
}

func NormalizeSubscriptionFilter(f *SubscriptionFilter) (*SubscriptionFilter, error) {
	if f == nil {
		return nil, nil
	}
	if f.DirectReportsOnly && f.SubtreeOnly {
		return nil, failure("INVALID_REQUEST", "choose at most one of direct_reports_only and subtree_only")
	}
	normList := func(items []string, maxItems int, valid func(string) bool, label string) ([]string, error) {
		if len(items) > maxItems {
			return nil, failure("INVALID_REQUEST", label+" exceeds maximum filter cardinality")
		}
		seen := make(map[string]bool, len(items))
		var out []string
		for _, raw := range items {
			v := strings.TrimSpace(raw)
			if !valid(v) {
				return nil, failure("INVALID_REQUEST", "invalid "+label+" filter value")
			}
			if !seen[v] {
				seen[v] = true
				out = append(out, v)
			}
		}
		sort.Strings(out)
		return out, nil
	}
	kinds, err := normList(f.Kinds, 16, func(s string) bool { return eventName.MatchString(s) }, "kinds")
	if err != nil {
		return nil, err
	}
	actions, err := normList(f.Actions, 8, func(s string) bool {
		return s == "none" || s == "review" || s == "decide" || s == "complete"
	}, "actions")
	if err != nil {
		return nil, err
	}
	urgencies, err := normList(f.Urgencies, 4, func(s string) bool {
		return s == "routine" || s == "urgent"
	}, "urgencies")
	if err != nil {
		return nil, err
	}
	if len(kinds) == 0 && len(actions) == 0 && len(urgencies) == 0 && !f.IncludeBlockers && !f.DirectReportsOnly && !f.SubtreeOnly {
		return nil, nil
	}
	return &SubscriptionFilter{
		Kinds:             kinds,
		Actions:           actions,
		Urgencies:         urgencies,
		IncludeBlockers:   f.IncludeBlockers,
		DirectReportsOnly: f.DirectReportsOnly,
		SubtreeOnly:       f.SubtreeOnly,
	}, nil
}

func subscriptionFilterEqual(a, b *SubscriptionFilter) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return slices.Equal(a.Kinds, b.Kinds) &&
		slices.Equal(a.Actions, b.Actions) &&
		slices.Equal(a.Urgencies, b.Urgencies) &&
		a.IncludeBlockers == b.IncludeBlockers &&
		a.DirectReportsOnly == b.DirectReportsOnly &&
		a.SubtreeOnly == b.SubtreeOnly
}

type teamNode struct {
	lead string
	role string
}

func isAncestorOrSelf(ancestor, target string, members map[string]teamNode) bool {
	if ancestor == "" || target == "" {
		return false
	}
	cur := target
	for depth := 0; depth <= MaxTeamHierarchyDepth; depth++ {
		if cur == ancestor {
			return true
		}
		n, ok := members[cur]
		if !ok || n.lead == "" {
			return false
		}
		cur = n.lead
	}
	return false
}

func isStrictAncestor(ancestor, target string, members map[string]teamNode) bool {
	if ancestor == "" || target == "" || ancestor == target {
		return false
	}
	return isAncestorOrSelf(ancestor, target, members)
}

func nextHopDownToward(ancestor, descendant string, members map[string]teamNode) string {
	if ancestor == "" || descendant == "" || ancestor == descendant {
		return ""
	}
	cur := descendant
	for depth := 0; depth <= MaxTeamHierarchyDepth; depth++ {
		n, ok := members[cur]
		if !ok || n.lead == "" {
			return ""
		}
		if n.lead == ancestor {
			return cur
		}
		cur = n.lead
	}
	return ""
}

func validateCampaignTree(rootAgent string, members map[string]teamNode) error {
	if len(members) > MaxCampaignMembers {
		return failure("BUDGET_REFUSED", "campaign exceeds maximum active member limit (256)")
	}
	root, ok := members[rootAgent]
	if !ok || root.role != "root" || root.lead != "" {
		return failure("INVALID_REQUEST", "campaign root_agent must remain the root member")
	}
	for m := range members {
		if m == rootAgent {
			continue
		}
		cur := m
		reached := false
		for depth := 0; depth < MaxTeamHierarchyDepth; depth++ {
			n, exists := members[cur]
			if !exists || n.lead == "" {
				return failure("INVALID_REQUEST", "team member chain does not reach campaign root")
			}
			parent, pExists := members[n.lead]
			if !pExists || !isLeaderLikeRole(parent.role) {
				return failure("INVALID_REQUEST", "team member lead must be an active root, lead or dispatch in the same campaign")
			}
			cur = n.lead
			if cur == rootAgent {
				reached = true
				break
			}
		}
		if !reached {
			return failure("INVALID_REQUEST", "team hierarchy contains a cycle or exceeds maximum depth 16")
		}
	}
	return nil
}

const teamMemberColumns = `repo, campaign, member, COALESCE(lead, ''), role, COALESCE(role_label, ''), assigned_by, active, updated_at`

func scanTeamMember(row pgx.Row) (TeamMember, error) {
	var m TeamMember
	err := row.Scan(&m.Repo, &m.Campaign, &m.Member, &m.Lead, &m.Role, &m.RoleLabel, &m.AssignedBy, &m.Active, &m.UpdatedAt)
	return m, err
}

func loadCampaignMembersTx(ctx context.Context, tx pgx.Tx, repo, campaign string, activeOnly bool) ([]TeamMember, map[string]teamNode, error) {
	q := `SELECT ` + teamMemberColumns + ` FROM cairn.agent_team_member WHERE repo=$1 AND campaign=$2`
	if activeOnly {
		q += ` AND active`
	}
	q += ` ORDER BY CASE role WHEN 'root' THEN 0 WHEN 'lead' THEN 1 ELSE 2 END, member`
	rows, err := tx.Query(ctx, q, repo, campaign)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	out := []TeamMember{}
	nodes := map[string]teamNode{}
	for rows.Next() {
		m, err := scanTeamMember(rows)
		if err != nil {
			return nil, nil, err
		}
		out = append(out, m)
		if m.Active {
			nodes[m.Member] = teamNode{lead: m.Lead, role: m.Role}
		}
	}
	return out, nodes, rows.Err()
}

func campaignRootRoleAddress(campaign string) string {
	return "role/" + campaign + "/root"
}

const teamCampaignColumns = `repo, campaign, COALESCE(description, ''), root_agent, out_of_chain_policy, sensitivity, max_coordinator_age_seconds, max_coordinator_compactions, active, revision, created_at, updated_at`

func scanTeamCampaign(row pgx.Row) (TeamCampaign, error) {
	var c TeamCampaign
	err := row.Scan(&c.Repo, &c.Campaign, &c.Description, &c.RootAgent, &c.OutOfChainPolicy, &c.Sensitivity, &c.MaxCoordinatorAgeSeconds, &c.MaxCoordinatorCompactions, &c.Active, &c.Revision, &c.CreatedAt, &c.UpdatedAt)
	if err == nil {
		c.RoleAddress = campaignRootRoleAddress(c.Campaign)
	}
	return c, err
}

func readTeamCampaignTx(ctx context.Context, tx pgx.Tx, repo, campaign string, allowLocal, withMembers bool) (TeamCampaign, error) {
	c, err := scanTeamCampaign(tx.QueryRow(ctx, `SELECT `+teamCampaignColumns+` FROM cairn.agent_team_campaign WHERE repo=$1 AND campaign=$2 AND (sensitivity='shareable' OR $3)`, repo, campaign, allowLocal))
	if errors.Is(err, pgx.ErrNoRows) {
		return c, failure("NOT_FOUND", "team campaign not found")
	}
	if err != nil || !withMembers {
		return c, err
	}
	members, _, err := loadCampaignMembersTx(ctx, tx, repo, campaign, false)
	c.Members = members
	if err == nil {
		c.Documentarian, err = readDocumentarianBindingTx(ctx, tx, repo, campaign, allowLocal)
	}
	if err == nil {
		c.Dispatch, err = readSpecialRoleBindingTx(ctx, tx, repo, campaign, "dispatch", allowLocal)
	}
	return c, err
}

func ensurePrincipalFreeInOtherCampaignsTx(ctx context.Context, tx pgx.Tx, repo, campaign, member string) error {
	var other string
	err := tx.QueryRow(ctx, `SELECT m.campaign FROM cairn.agent_team_member m JOIN cairn.agent_team_campaign c USING(repo, campaign) WHERE m.repo=$1 AND m.member=$2 AND m.active AND c.active AND m.campaign<>$3 LIMIT 1`, repo, member, campaign).Scan(&other)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return failure("VERSION_CONFLICT", fmt.Sprintf("principal %s already belongs to active campaign %s", member, other))
}

func validTeamPrincipal(p string) bool {
	if !validWorkstreamPrincipal(p) {
		return false
	}
	if p == "local" || p == "hosted" || p == "system" {
		return false
	}
	for _, prefix := range []string{"operator:", "operator/", "system:", "daemon:", "scheduler:", "role/", "agent/role/"} {
		if strings.HasPrefix(p, prefix) {
			return false
		}
	}
	return true
}

// newTeamCampaign is a validated campaign creation. SetTeamCampaign and the
// campaign start acceptance share it so a started campaign has exactly the
// rows, root binding and coordinator defaults of a directly created one.
type newTeamCampaign struct {
	Repo, Campaign, RootAgent, Policy, Sensitivity, Description string
	RootLabel                                                   string
	MaxAge, MaxCompactions                                      *int
	Active                                                      bool
	AssignedBy                                                  string
}

// Caller holds the collection event lock and has authorized the root.
func createTeamCampaignTx(ctx context.Context, tx pgx.Tx, c newTeamCampaign) error {
	if c.Active {
		if err := ensurePrincipalFreeInOtherCampaignsTx(ctx, tx, c.Repo, c.Campaign, c.RootAgent); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO cairn.agent_team_campaign(repo, campaign, root_agent, out_of_chain_policy, sensitivity, max_coordinator_age_seconds, max_coordinator_compactions, active, revision, description) VALUES($1,$2,$3,$4,$5,$6,$7,$8,1,NULLIF($9,''))`, c.Repo, c.Campaign, c.RootAgent, c.Policy, c.Sensitivity, c.MaxAge, c.MaxCompactions, c.Active, c.Description); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO cairn.agent_team_member(repo, campaign, member, lead, role, assigned_by, active, role_label) VALUES($1,$2,$3,NULL,'root',$4,true,NULLIF($5,''))`, c.Repo, c.Campaign, c.RootAgent, c.AssignedBy, c.RootLabel); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO cairn.campaign_role_binding(repo, campaign, role_name, role_address, holder_principal) VALUES($1,$2,'root',$3,$4) ON CONFLICT(repo, campaign, role_name) DO UPDATE SET holder_principal=$4, updated_at=clock_timestamp()`, c.Repo, c.Campaign, campaignRootRoleAddress(c.Campaign), c.RootAgent)
	return err
}

func (s *Store) SetTeamCampaign(ctx context.Context, req SetTeamCampaignRequest, dest Destination) (TeamCampaign, error) {
	var empty TeamCampaign
	if err := validEventDestination(dest); err != nil {
		return empty, err
	}
	if validID(req.RequestID) != nil {
		return empty, failure("INVALID_REQUEST", "stable request UUID required")
	}
	repo, err := s.eventScope(req.Repo, "")
	if err != nil {
		return empty, err
	}
	req.Repo = repo
	if !workstreamNamePattern.MatchString(req.Campaign) {
		return empty, failure("INVALID_REQUEST", "campaign must be 1..64 ASCII letters, digits or _.-")
	}
	if req.Description != nil && (len(*req.Description) > MaxCampaignDescriptionBytes ||
		!utf8.ValidString(*req.Description) || strings.ContainsRune(*req.Description, 0)) {
		return empty, failure("INVALID_REQUEST", "description must be valid UTF-8, at most 8192 bytes, with no NUL")
	}
	if req.RootAgent != "" && !validTeamPrincipal(req.RootAgent) {
		return empty, failure("INVALID_REQUEST", "invalid root_agent principal")
	}
	if !s.channel.Operator && req.RootAgent != "" && req.RootAgent != s.channel.Principal {
		return empty, failure("AUTHORITY_DENIED", "only the root_agent or an operator can create or update a team campaign")
	}
	if req.OutOfChainPolicy != "" && req.OutOfChainPolicy != "allow" && req.OutOfChainPolicy != "warn" && req.OutOfChainPolicy != "reroute" {
		return empty, failure("INVALID_REQUEST", "out_of_chain_policy must be allow, warn or reroute")
	}
	if req.Sensitivity != "" && req.Sensitivity != "shareable" && req.Sensitivity != "local" {
		return empty, failure("INVALID_REQUEST", "sensitivity must be shareable or local")
	}
	if req.Sensitivity == "local" && !dest.AllowLocal {
		return empty, failure("DESTINATION_PROHIBITED", "hosted destination cannot write local team campaign")
	}
	if req.ExpectedRevision < 0 {
		return empty, failure("INVALID_REQUEST", "expected_revision must be nonnegative")
	}
	if req.MaxCoordinatorAgeSeconds != nil && *req.MaxCoordinatorAgeSeconds != 0 && (*req.MaxCoordinatorAgeSeconds < 60 || *req.MaxCoordinatorAgeSeconds > 604800) {
		return empty, failure("INVALID_REQUEST", "max_coordinator_age_seconds must be 0 (to clear) or 60..604800")
	}
	if req.MaxCoordinatorCompactions != nil && *req.MaxCoordinatorCompactions != 0 && (*req.MaxCoordinatorCompactions < 1 || *req.MaxCoordinatorCompactions > 1000) {
		return empty, failure("INVALID_REQUEST", "max_coordinator_compactions must be 0 (to clear) or 1..1000")
	}
	input := struct {
		SetTeamCampaignRequest
		Destination string `json:"destination"`
		AllowLocal  bool   `json:"allow_local"`
	}{req, dest.Name, dest.AllowLocal}
	guard := func(tx pgx.Tx) error {
		var curRoot, curSens string
		err := tx.QueryRow(ctx, `SELECT root_agent, sensitivity FROM cairn.agent_team_campaign WHERE repo=$1 AND campaign=$2`, req.Repo, req.Campaign).Scan(&curRoot, &curSens)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if curSens == "local" && !dest.AllowLocal {
			if !s.channel.Operator && s.channel.Principal != curRoot {
				return failure("AUTHORITY_DENIED", "only the campaign root_agent or an operator can update a team campaign")
			}
			return failure("AUTHORITY_DENIED", "local team campaign cannot be updated from a hosted destination")
		}
		return nil
	}
	return mutate(ctx, s.eventTransaction(req.Repo), "team-campaign-set", req.RequestID, input, func(tx pgx.Tx) (TeamCampaign, error) {
		caller := s.channel.Principal
		var curRoot, curPolicy, curSens, description string
		var curMaxAge, curMaxComp *int
		var curActive bool
		var curRev int64
		err := tx.QueryRow(ctx, `SELECT root_agent, out_of_chain_policy, sensitivity, COALESCE(description, ''), max_coordinator_age_seconds, max_coordinator_compactions, active, revision FROM cairn.agent_team_campaign WHERE repo=$1 AND campaign=$2 FOR UPDATE`, req.Repo, req.Campaign).Scan(
			&curRoot, &curPolicy, &curSens, &description, &curMaxAge, &curMaxComp, &curActive, &curRev,
		)
		if req.Description != nil {
			description = *req.Description
		}
		var maxAgePtr, maxCompPtr *int
		if req.MaxCoordinatorAgeSeconds != nil && *req.MaxCoordinatorAgeSeconds > 0 {
			v := *req.MaxCoordinatorAgeSeconds
			maxAgePtr = &v
		}
		if req.MaxCoordinatorCompactions != nil && *req.MaxCoordinatorCompactions > 0 {
			v := *req.MaxCoordinatorCompactions
			maxCompPtr = &v
		}
		if errors.Is(err, pgx.ErrNoRows) {
			if req.ExpectedRevision != 0 {
				return empty, failure("VERSION_CONFLICT", "team campaign does not exist for expected_revision")
			}
			if req.MaxCoordinatorAgeSeconds == nil {
				v := DefaultMaxCoordinatorAgeSeconds
				maxAgePtr = &v
			}
			if req.MaxCoordinatorCompactions == nil {
				v := DefaultMaxCoordinatorCompactions
				maxCompPtr = &v
			}
			rootAgent := req.RootAgent
			if rootAgent == "" {
				rootAgent = caller
			}
			if s.channel.Operator && req.RootAgent == "" {
				return empty, failure("INVALID_REQUEST", "operator must specify an explicit agent root_agent")
			}
			if !validTeamPrincipal(rootAgent) {
				return empty, failure("INVALID_REQUEST", "campaign root_agent must be an agent principal")
			}
			if !s.channel.Operator && caller != rootAgent {
				return empty, failure("AUTHORITY_DENIED", "only the root_agent or an operator can create a team campaign")
			}
			policy := req.OutOfChainPolicy
			if policy == "" {
				policy = "warn"
			}
			sens := req.Sensitivity
			if sens == "" {
				sens = "shareable"
			}
			active := true
			if req.Active != nil {
				active = *req.Active
			}
			if err = createTeamCampaignTx(ctx, tx, newTeamCampaign{
				Repo: req.Repo, Campaign: req.Campaign, RootAgent: rootAgent, Policy: policy, Sensitivity: sens,
				Description: description, MaxAge: maxAgePtr, MaxCompactions: maxCompPtr, Active: active, AssignedBy: caller,
			}); err != nil {
				return empty, err
			}
			return readTeamCampaignTx(ctx, tx, req.Repo, req.Campaign, dest.AllowLocal, true)
		}
		if err != nil {
			return empty, err
		}
		if !s.channel.Operator && caller != curRoot {
			return empty, failure("AUTHORITY_DENIED", "only the campaign root_agent or an operator can update a team campaign")
		}
		if curSens == "local" && !dest.AllowLocal {
			return empty, failure("AUTHORITY_DENIED", "local team campaign cannot be updated from a hosted destination")
		}
		if req.RootAgent != "" && req.RootAgent != curRoot {
			return empty, failure("INVALID_REQUEST", "campaign root_agent cannot be changed once created")
		}
		if req.ExpectedRevision > 0 && req.ExpectedRevision != curRev {
			return empty, failure("VERSION_CONFLICT", "team campaign revision changed")
		}
		if curSens == "local" && req.Sensitivity == "shareable" {
			return empty, failure("DESTINATION_PROHIBITED", "cannot downgrade local team campaign sensitivity to shareable")
		}
		policy := curPolicy
		if req.OutOfChainPolicy != "" {
			policy = req.OutOfChainPolicy
		}
		sens := curSens
		if req.Sensitivity != "" {
			sens = req.Sensitivity
		}
		maxAge := curMaxAge
		if req.MaxCoordinatorAgeSeconds != nil {
			maxAge = maxAgePtr
		}
		maxComp := curMaxComp
		if req.MaxCoordinatorCompactions != nil {
			maxComp = maxCompPtr
		}
		active := curActive
		if req.Active != nil {
			active = *req.Active
		}
		if active && !curActive {
			if _, err = tx.Exec(ctx, `INSERT INTO cairn.agent_team_member(repo, campaign, member, lead, role, assigned_by, active, updated_at) VALUES($1,$2,$3,NULL,'root',$4,true,clock_timestamp()) ON CONFLICT(repo, campaign, member) DO UPDATE SET lead=NULL, role='root', active=true, updated_at=clock_timestamp()`, req.Repo, req.Campaign, curRoot, caller); err != nil {
				return empty, err
			}
			activeMembers, nodes, mErr := loadCampaignMembersTx(ctx, tx, req.Repo, req.Campaign, true)
			if mErr != nil {
				return empty, mErr
			}
			if err = validateCampaignTree(curRoot, nodes); err != nil {
				return empty, err
			}
			for _, m := range activeMembers {
				if err = ensurePrincipalFreeInOtherCampaignsTx(ctx, tx, req.Repo, req.Campaign, m.Member); err != nil {
					return empty, err
				}
			}
		}
		if !active && curActive {
			if err = checkCampaignTicketClosure(ctx, tx, req.Repo, req.Campaign); err != nil {
				return empty, err
			}
			for _, spec := range specialRoleSpecs {
				if err = s.retireSpecialRoleTx(ctx, tx, spec, req.Repo, req.Campaign, curRoot, 0); err != nil {
					return empty, err
				}
			}
		}
		if active && sens == "local" && curSens != sens {
			var incompatible bool
			if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM cairn.campaign_role_binding b LEFT JOIN cairn.agent_session a
                ON a.repo=b.repo AND 'agent/'||a.agent_id::text=b.holder_principal AND a.execution_id=b.holder_execution_id
                WHERE b.repo=$1 AND b.campaign=$2 AND b.role_name IN ('documentarian','dispatch') AND b.binding_active
                AND a.visibility IS DISTINCT FROM 'local')`, req.Repo, req.Campaign).Scan(&incompatible); err != nil {
				return empty, err
			}
			if incompatible {
				return empty, failure("DESTINATION_PROHIBITED", "unenroll hosted special-role holders before making the campaign local")
			}
		}
		if _, err = tx.Exec(ctx, `UPDATE cairn.agent_team_campaign SET out_of_chain_policy=$3, sensitivity=$4, max_coordinator_age_seconds=$5, max_coordinator_compactions=$6, active=$7, description=NULLIF($8,''), revision=revision+1, updated_at=clock_timestamp() WHERE repo=$1 AND campaign=$2`, req.Repo, req.Campaign, policy, sens, maxAge, maxComp, active, description); err != nil {
			return empty, err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO cairn.campaign_role_binding(repo, campaign, role_name, role_address, holder_principal) VALUES($1,$2,'root',$3,$4) ON CONFLICT(repo, campaign, role_name) DO UPDATE SET holder_principal=$4, updated_at=clock_timestamp()`, req.Repo, req.Campaign, campaignRootRoleAddress(req.Campaign), curRoot); err != nil {
			return empty, err
		}
		return readTeamCampaignTx(ctx, tx, req.Repo, req.Campaign, dest.AllowLocal, true)
	}, guard)
}

func (s *Store) SetTeamMember(ctx context.Context, req SetTeamMemberRequest, dest Destination) (TeamMember, error) {
	var empty TeamMember
	if err := validEventDestination(dest); err != nil {
		return empty, err
	}
	if validID(req.RequestID) != nil {
		return empty, failure("INVALID_REQUEST", "stable request UUID required")
	}
	repo, err := s.eventScope(req.Repo, "")
	if err != nil {
		return empty, err
	}
	req.Repo = repo
	if !workstreamNamePattern.MatchString(req.Campaign) {
		return empty, failure("INVALID_REQUEST", "campaign must be 1..64 ASCII letters, digits or _.-")
	}
	if !validTeamPrincipal(req.Member) {
		return empty, failure("INVALID_REQUEST", "invalid member principal")
	}
	if req.Lead != "" && (!validTeamPrincipal(req.Lead) || req.Lead == req.Member) {
		return empty, failure("INVALID_REQUEST", "lead must be a valid agent principal distinct from member")
	}
	if req.ExpectedBindingRevision < 0 {
		return empty, failure("INVALID_REQUEST", "expected_binding_revision must be nonnegative")
	}
	if req.Role != "" && req.Role != "lead" && req.Role != "worker" && !isSpecialRole(req.Role) {
		return empty, failure("INVALID_REQUEST", "role must be lead, worker, documentarian or dispatch")
	}
	if req.Mandate != nil && (validID(req.Mandate.RecordID) != nil || req.Mandate.Version < 1) {
		return empty, failure("INVALID_REQUEST", "mandate must be an exact record version reference")
	}
	if req.RoleLabel != nil && (len(*req.RoleLabel) > MaxTeamRoleLabelBytes || !utf8.ValidString(*req.RoleLabel) ||
		strings.ContainsFunc(*req.RoleLabel, func(r rune) bool {
			return unicode.IsControl(r) || r == '\u2028' || r == '\u2029'
		})) {
		return empty, failure("INVALID_REQUEST", "role_label must be valid UTF-8, at most 160 bytes, on one line with no control characters")
	}
	input := struct {
		SetTeamMemberRequest
		Destination string `json:"destination"`
		AllowLocal  bool   `json:"allow_local"`
	}{req, dest.Name, dest.AllowLocal}
	guard := func(tx pgx.Tx) error {
		var curSens string
		err := tx.QueryRow(ctx, `SELECT sensitivity FROM cairn.agent_team_campaign WHERE repo=$1 AND campaign=$2`, req.Repo, req.Campaign).Scan(&curSens)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if curSens == "local" && !dest.AllowLocal {
			return failure("NOT_FOUND", "team campaign not found")
		}
		return nil
	}
	return mutate(ctx, s.eventTransaction(req.Repo), "team-member-set", req.RequestID, input, func(tx pgx.Tx) (TeamMember, error) {
		return s.setTeamMemberTx(ctx, tx, req, dest, teamActor{Principal: s.channel.Principal, Operator: s.channel.Operator})
	}, guard)
}

// teamActor is the authority a member change runs under. RootDelegated is set
// only by store workflows that already verified a root decision covering this
// exact change, such as an accepted campaign start enrolling its planned
// roster; assigned_by still records the principal that caused the change.
type teamActor struct {
	Principal     string
	Operator      bool
	RootDelegated bool
}

// Caller holds the collection event lock and has validated req.
func (s *Store) setTeamMemberTx(ctx context.Context, tx pgx.Tx, req SetTeamMemberRequest, dest Destination, actor teamActor) (TeamMember, error) {
	var empty TeamMember
	var campRoot, campSens string
	var campActive bool
	err := tx.QueryRow(ctx, `SELECT root_agent, sensitivity, active FROM cairn.agent_team_campaign WHERE repo=$1 AND campaign=$2 FOR UPDATE`, req.Repo, req.Campaign).Scan(&campRoot, &campSens, &campActive)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && campSens == "local" && !dest.AllowLocal) {
		return empty, failure("NOT_FOUND", "team campaign not found")
	}
	if err != nil {
		return empty, err
	}
	caller := actor.Principal
	if req.Member == campRoot {
		if req.RoleLabel == nil || req.Role != "" || req.Lead != "" || req.Active != nil || req.ExpectedBindingRevision != 0 || req.Mandate != nil {
			return empty, failure("INVALID_REQUEST", "only role_label can be changed on the campaign root_agent")
		}
		if !s.channel.Operator && caller != campRoot {
			return empty, failure("AUTHORITY_DENIED", "only the campaign root_agent or an operator can change the root role_label")
		}
		return scanTeamMember(tx.QueryRow(ctx, `UPDATE cairn.agent_team_member SET role_label=NULLIF($4,''), updated_at=clock_timestamp() WHERE repo=$1 AND campaign=$2 AND member=$3 RETURNING `+teamMemberColumns,
			req.Repo, req.Campaign, req.Member, *req.RoleLabel))
	}
	active := true
	if req.Active != nil {
		active = *req.Active
	}
	if active && !campActive {
		return empty, failure("INVALID_REQUEST", "cannot add active members to an inactive campaign")
	}
	allMembers, nodes, err := loadCampaignMembersTx(ctx, tx, req.Repo, req.Campaign, false)
	if err != nil {
		return empty, err
	}
	var existedRow, existedActive bool
	var prevLead, prevRole, roleLabel string
	for _, m := range allMembers {
		if m.Member == req.Member {
			existedRow = true
			existedActive = m.Active
			prevLead = m.Lead
			prevRole = m.Role
			roleLabel = m.RoleLabel
			break
		}
	}
	if req.RoleLabel != nil {
		roleLabel = *req.RoleLabel
	}
	role := req.Role
	if role == "" {
		if existedRow {
			role = prevRole
		} else {
			role = "worker"
		}
	}
	if req.Mandate != nil && role != "dispatch" {
		return empty, failure("INVALID_REQUEST", "mandate applies only to the dispatch role")
	}
	if req.Mandate != nil && !active {
		return empty, failure("INVALID_REQUEST", "mandate applies only to an active dispatch holder")
	}
	lead := req.Lead
	if lead == "" && isSpecialRole(role) {
		lead = campRoot
	}
	if lead == "" && existedRow {
		lead = prevLead
	}
	authorized := actor.Operator || actor.RootDelegated || caller == campRoot
	if isSpecialRole(role) || isSpecialRole(prevRole) {
		managed := role
		if !isSpecialRole(managed) {
			managed = prevRole
		}
		if !authorized {
			return empty, failure("AUTHORITY_DENIED", "only the campaign root or operator can manage a "+managed)
		}
		if active && isSpecialRole(role) && lead != campRoot {
			return empty, failure("INVALID_REQUEST", role+" must report directly to campaign root")
		}
	} else if req.ExpectedBindingRevision != 0 {
		return empty, failure("INVALID_REQUEST", "expected_binding_revision applies to special-role changes")
	}
	if !authorized {
		if !existedRow && active && caller == req.Member && role == "worker" {
			if leadNode, ok := nodes[lead]; ok && isLeaderLikeRole(leadNode.role) {
				authorized = true
			}
		} else if existedRow {
			if callerNode, ok := nodes[caller]; ok && (callerNode.role == "lead" || callerNode.role == "dispatch") {
				existingAllowed := false
				if existedActive {
					existingAllowed = isStrictAncestor(caller, req.Member, nodes)
				} else if prevLead != "" {
					existingAllowed = isAncestorOrSelf(caller, prevLead, nodes)
				}
				newAllowed := !active || (lead != "" && isAncestorOrSelf(caller, lead, nodes))
				authorized = existingAllowed && newAllowed
			}
		}
	}
	if !authorized {
		return empty, failure("AUTHORITY_DENIED", "only the campaign root_agent, a self-enrolling worker, an ancestor lead of an enrolled member, or an operator can manage team members")
	}
	if err = s.authorizeDispatchExecutionTx(ctx, tx, req.Repo); err != nil {
		return empty, err
	}
	hasActiveChildren := false
	for child, cn := range nodes {
		if child != req.Member && cn.lead == req.Member {
			hasActiveChildren = true
			break
		}
	}
	retiredSpecial := false
	if isSpecialRole(prevRole) && existedActive && !(active && role == prevRole) {
		spec, _ := specialRole(prevRole)
		if err = s.retireSpecialRoleTx(ctx, tx, spec, req.Repo, req.Campaign, campRoot, req.ExpectedBindingRevision); err != nil {
			return empty, err
		}
		retiredSpecial = true
		if spec.TransferResponses {
			// Retirement reparented the holder's reports to the root in
			// the same transaction, so the stale child count must not
			// refuse the deactivation below.
			hasActiveChildren = false
		}
	}
	if active && isSpecialRole(role) {
		spec, _ := specialRole(role)
		previous, err := s.bindSpecialRoleTx(ctx, tx, spec, req, campSens, dest, caller)
		if err != nil {
			return empty, err
		}
		if previous != req.Member {
			delete(nodes, previous)
			if spec.TransferResponses && previous != "" {
				// The transfer reparented the predecessor's reports to
				// the successor in the same transaction; mirror it in
				// the in-memory tree before validation.
				for member, node := range nodes {
					if node.lead == previous {
						node.lead = req.Member
						nodes[member] = node
					}
				}
			}
		}
	} else if req.ExpectedBindingRevision != 0 && !retiredSpecial {
		return empty, failure("VERSION_CONFLICT", "member does not hold an active special-role binding")
	}
	if !active {
		if hasActiveChildren {
			return empty, failure("INVALID_REQUEST", "member still has active subordinates; reassign or deactivate them first")
		}
		if !existedRow {
			return empty, failure("NOT_FOUND", "team member not found")
		}
		return scanTeamMember(tx.QueryRow(ctx, `UPDATE cairn.agent_team_member SET active=false, assigned_by=$4, role_label=NULLIF($5,''), updated_at=clock_timestamp() WHERE repo=$1 AND campaign=$2 AND member=$3 RETURNING `+teamMemberColumns,
			req.Repo, req.Campaign, req.Member, caller, roleLabel))
	}
	if role != "lead" && role != "dispatch" && hasActiveChildren {
		return empty, failure("INVALID_REQUEST", "member with active subordinates must have role lead or dispatch")
	}
	if lead == "" {
		return empty, failure("INVALID_REQUEST", "lead is required for active team members")
	}
	if err = ensurePrincipalFreeInOtherCampaignsTx(ctx, tx, req.Repo, req.Campaign, req.Member); err != nil {
		return empty, err
	}
	nodes[req.Member] = teamNode{lead: lead, role: role}
	if err = validateCampaignTree(campRoot, nodes); err != nil {
		return empty, err
	}
	return scanTeamMember(tx.QueryRow(ctx, `INSERT INTO cairn.agent_team_member(repo, campaign, member, lead, role, assigned_by, active, updated_at, role_label) VALUES($1,$2,$3,$4,$5,$6,true,clock_timestamp(),NULLIF($7,'')) ON CONFLICT(repo, campaign, member) DO UPDATE SET lead=$4, role=$5, assigned_by=$6, role_label=EXCLUDED.role_label, active=true, updated_at=clock_timestamp() RETURNING `+teamMemberColumns,
		req.Repo, req.Campaign, req.Member, lead, role, caller, roleLabel))
}

func (s *Store) GetTeamCampaign(ctx context.Context, req GetTeamCampaignRequest, dest Destination) (TeamCampaign, error) {
	var empty TeamCampaign
	if err := validEventDestination(dest); err != nil {
		return empty, err
	}
	repo, err := s.eventScope(req.Repo, "")
	if err != nil {
		return empty, err
	}
	if !workstreamNamePattern.MatchString(req.Campaign) {
		return empty, failure("INVALID_REQUEST", "campaign must be 1..64 ASCII letters, digits or _.-")
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return empty, err
	}
	defer tx.Rollback(ctx)
	return readTeamCampaignTx(ctx, tx, repo, req.Campaign, dest.AllowLocal, true)
}

func (s *Store) ListTeamCampaigns(ctx context.Context, req ListTeamCampaignsRequest, dest Destination) (TeamCampaignPage, error) {
	out := TeamCampaignPage{Campaigns: []TeamCampaign{}}
	if err := validEventDestination(dest); err != nil {
		return out, err
	}
	repo, err := s.eventScope(req.Repo, "")
	if err != nil {
		return out, err
	}
	out.Repo = repo
	limit, err := eventLimit(req.Limit)
	if err != nil {
		return out, err
	}
	if req.After != "" && !workstreamNamePattern.MatchString(req.After) {
		return out, failure("INVALID_REQUEST", "invalid campaign cursor")
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `SELECT `+teamCampaignColumns+` FROM cairn.agent_team_campaign WHERE repo=$1 AND (sensitivity='shareable' OR $2) AND (NOT $3 OR active) AND campaign>$4 ORDER BY campaign LIMIT $5`, repo, dest.AllowLocal, req.ActiveOnly, req.After, limit+1)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		c, err := scanTeamCampaign(rows)
		if err != nil {
			return out, err
		}
		if len(out.Campaigns) == limit {
			out.More = true
			break
		}
		out.Campaigns = append(out.Campaigns, c)
		out.NextAfter = c.Campaign
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return out, err
	}
	for i := range out.Campaigns {
		members, _, mErr := loadCampaignMembersTx(ctx, tx, repo, out.Campaigns[i].Campaign, false)
		if mErr != nil {
			return out, mErr
		}
		out.Campaigns[i].Members = members
		out.Campaigns[i].Documentarian, err = readDocumentarianBindingTx(ctx, tx, repo, out.Campaigns[i].Campaign, dest.AllowLocal)
		if err != nil {
			return out, err
		}
		out.Campaigns[i].Dispatch, err = readSpecialRoleBindingTx(ctx, tx, repo, out.Campaigns[i].Campaign, "dispatch", dest.AllowLocal)
		if err != nil {
			return out, err
		}
	}
	return out, nil
}

func evaluateHierarchyRoutingTx(ctx context.Context, tx pgx.Tx, repo, caller, kind, eventSensitivity string, origDest EventDestination) (*EventRouting, error) {
	if origDest.Type != "agent" || origDest.Name == caller {
		return nil, nil
	}
	var campaign, rootAgent, policy, sens, callerLead string
	err := tx.QueryRow(ctx, `SELECT c.campaign, c.root_agent, c.out_of_chain_policy, c.sensitivity, COALESCE(m.lead, '') FROM cairn.agent_team_member m JOIN cairn.agent_team_campaign c USING(repo, campaign) WHERE m.repo=$1 AND m.member=$2 AND m.active AND c.active`, repo, caller).Scan(
		&campaign, &rootAgent, &policy, &sens, &callerLead,
	)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && policy == "allow") {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if callerLead != "" && origDest.Name == callerLead {
		return nil, nil
	}
	_, nodes, err := loadCampaignMembersTx(ctx, tx, repo, campaign, true)
	if err != nil {
		return nil, err
	}
	if tn, ok := nodes[origDest.Name]; ok && tn.lead == caller {
		return nil, nil
	}
	origCopy := origDest
	routing := &EventRouting{
		Campaign:             campaign,
		Policy:               policy,
		OutOfChain:           true,
		OriginalDestination:  &origCopy,
		EffectiveDestination: origDest,
		Lead:                 callerLead,
		LocalOnly:            sens == "local",
	}
	if policy == "reroute" && (kind == "" || kind == "notice") && (sens == "shareable" || eventSensitivity == "local") {
		rerouteTo := ""
		if downHop := nextHopDownToward(caller, origDest.Name, nodes); downHop != "" {
			rerouteTo = downHop
		} else if callerLead != "" {
			rerouteTo = callerLead
		}
		if rerouteTo != "" && rerouteTo != origDest.Name {
			routing.Rerouted = true
			routing.EffectiveDestination = EventDestination{Type: "agent", Name: rerouteTo}
			routing.Warning = fmt.Sprintf("rerouted out-of-chain publication from %s to hierarchy hop %s in campaign %s", origDest.Name, rerouteTo, campaign)
			return routing, nil
		}
	}
	if callerLead != "" {
		routing.Warning = fmt.Sprintf("recipient %s is outside sender's immediate hierarchy chain (lead: %s) in campaign %s", origDest.Name, callerLead, campaign)
	} else {
		routing.Warning = fmt.Sprintf("recipient %s is outside sender's immediate hierarchy chain in campaign %s", origDest.Name, campaign)
	}
	return routing, nil
}

func encodeSubscriptionFilter(f *SubscriptionFilter) ([]byte, error) {
	if f == nil {
		return nil, nil
	}
	return json.Marshal(f)
}
