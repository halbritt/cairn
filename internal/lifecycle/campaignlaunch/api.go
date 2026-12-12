package campaignlaunch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/localapi"
)

func truncateUTF8(s string, maxBytes int) string {
	s = strings.ToValidUTF8(strings.ReplaceAll(s, "\x00", ""), "")
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	n := maxBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// APICaller abstracts localapi.Client so supervisor/runner logic can be tested
// without requiring a Unix socket, while production passes *localapi.Client.
type APICaller interface {
	Call(ctx context.Context, operation string, request, response any) error
	CallSession(ctx context.Context, session core.AgentSessionRef, operation string, request, response any) error
}

type LocalAPICaller struct {
	Client *localapi.Client
}

func (c LocalAPICaller) Call(ctx context.Context, operation string, request, response any) error {
	return c.Client.Call(ctx, operation, request, response)
}

func (c LocalAPICaller) CallSession(ctx context.Context, session core.AgentSessionRef, operation string, request, response any) error {
	return c.Client.ForAgentSession(session).Call(ctx, operation, request, response)
}

type CampaignStartLaunch struct {
	AttemptID       string     `json:"attempt_id"`
	StartID         string     `json:"start_id"`
	Campaign        string     `json:"campaign,omitempty"`
	Role            string     `json:"role"`
	RoleLabel       string     `json:"role_label,omitempty"`
	LauncherID      string     `json:"launcher_id,omitempty"`
	CandidateID     string     `json:"candidate_id,omitempty"`
	CapacityKey     string     `json:"capacity_key,omitempty"`
	Harness         string     `json:"harness,omitempty"`
	Model           string     `json:"model,omitempty"`
	RouteID         string     `json:"route_id,omitempty"`
	Workspace       string     `json:"workspace,omitempty"`
	State           string     `json:"state,omitempty"`
	ExpectedBinding string     `json:"expected_binding,omitempty"`
	InitialPrompt   string     `json:"initial_prompt,omitempty"`
	NativeSessionID string     `json:"native_session_id,omitempty"`
	AgentID         string     `json:"agent_id,omitempty"`
	ExecutionID     string     `json:"execution_id,omitempty"`
	LeaseExpiresAt  *time.Time `json:"lease_expires_at,omitempty"`
}

type LaunchListResponse struct {
	Launches []CampaignStartLaunch `json:"launches"`
}

func LauncherIDs(cfg Config) []string {
	return []string{cfg.Name}
}

type Client struct {
	API    APICaller
	Native APICaller
}

func (c Client) nativeAPI() APICaller {
	if c.Native != nil {
		return c.Native
	}
	return c.API
}

func (c Client) RegisterLauncher(ctx context.Context, cfg Config, activeCount int, routeReady bool, routeReason string) (core.CampaignLauncherSlot, error) {
	var out core.CampaignLauncherSlot
	req := core.RegisterCampaignLauncherRequest{
		RequestID:   newUUID(),
		Repo:        cfg.Repo,
		Spec:        cfg.Spec(),
		ActiveCount: activeCount,
		RouteReady:  &routeReady,
		RouteReason: truncateUTF8(routeReason, 280),
	}
	err := c.API.Call(ctx, "campaign-launcher-register", req, &out)
	return out, err
}

func (c Client) HeartbeatLauncher(ctx context.Context, repo, name, supervisorID string, activeCount int, routeReady bool, routeReason string) (core.CampaignLauncherSlot, error) {
	var out core.CampaignLauncherSlot
	req := core.HeartbeatCampaignLauncherRequest{
		Repo:         repo,
		Name:         name,
		SupervisorID: supervisorID,
		ActiveCount:  &activeCount,
		RouteReady:   &routeReady,
		RouteReason:  truncateUTF8(routeReason, 280),
	}
	err := c.API.Call(ctx, "campaign-launcher-heartbeat", req, &out)
	return out, err
}

func (c Client) ChangeLauncherHealth(ctx context.Context, repo, name, supervisorID string, expectedRev int64, health, reason string, retryAt *time.Time, routeReady bool, routeReason string) (core.CampaignLauncherSlot, error) {
	var out core.CampaignLauncherSlot
	req := core.CampaignLauncherHealthRequest{
		RequestID:        newUUID(),
		Repo:             repo,
		Name:             name,
		SupervisorID:     supervisorID,
		ExpectedRevision: expectedRev,
		Health:           health,
		Reason:           truncateUTF8(reason, 280),
		RetryAt:          retryAt,
		RouteReady:       &routeReady,
		RouteReason:      truncateUTF8(routeReason, 280),
	}
	err := c.submit(ctx, "campaign-launcher-health", req, &out)
	return out, err
}

func newUUID() string { return uuid.NewString() }

func (c Client) ListLaunches(ctx context.Context, cfg Config) ([]CampaignStartLaunch, error) {
	seen := make(map[string]bool)
	var out []CampaignStartLaunch
	for _, id := range LauncherIDs(cfg) {
		var resp core.CampaignStartLaunchList
		err := c.API.Call(ctx, "campaign-launch-list", core.CampaignStartLaunchQuery{
			Repo:       cfg.Repo,
			LauncherID: id,
			Limit:      core.MaxCampaignStartListLimit,
		}, &resp)
		if err != nil {
			return nil, err
		}
		for _, item := range resp.Launches {
			if item.StartID == "" || item.Role.Role == "" {
				return nil, fmt.Errorf("campaign-launch-list returned item missing start_id or role identity")
			}
			mapped := launchFromRole(item.StartID, item.Campaign, "", item.Role)
			key := mapped.StartID + ":" + mapped.Role
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, mapped)
		}
	}
	return out, nil
}

// A lost response may mean the mutation committed. Repeat that exact
// request once on a transport failure. An API refusal is a final answer.
func (c Client) submit(ctx context.Context, op string, req, out any) error {
	err := c.API.Call(ctx, op, req, out)
	var transport net.Error
	if err != nil && ctx.Err() == nil && (errors.As(err, &transport) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)) {
		return c.API.Call(ctx, op, req, out)
	}
	return err
}

func (c Client) ClaimLaunch(ctx context.Context, repo, startID, role, expectedBinding string, leaseSeconds int) (CampaignStartLaunch, error) {
	req := core.ClaimCampaignStartLaunchRequest{
		RequestID:       newUUID(),
		Repo:            repo,
		StartID:         startID,
		Role:            role,
		LeaseSeconds:    leaseSeconds,
		ExpectedBinding: expectedBinding,
	}
	var claim core.CampaignStartLaunchClaim
	if err := c.submit(ctx, "campaign-launch-claim", req, &claim); err != nil {
		return CampaignStartLaunch{}, err
	}
	return launchFromClaim(claim, role)
}

func (c Client) RenewLaunch(ctx context.Context, repo, startID, role, attemptID string, leaseSeconds int) (CampaignStartLaunch, error) {
	req := core.RenewCampaignStartLaunchRequest{
		RequestID:    newUUID(),
		Repo:         repo,
		StartID:      startID,
		Role:         role,
		AttemptID:    attemptID,
		LeaseSeconds: leaseSeconds,
	}
	var claim core.CampaignStartLaunchClaim
	if err := c.submit(ctx, "campaign-launch-renew", req, &claim); err != nil {
		return CampaignStartLaunch{}, err
	}
	return launchFromClaim(claim, role)
}

func (c Client) BindLaunch(ctx context.Context, repo, startID, role, attemptID, agentID, executionID string) (CampaignStartLaunch, error) {
	return c.BindLaunchWithRequestID(ctx, newUUID(), repo, startID, role, attemptID, agentID, executionID)
}

func (c Client) BindLaunchWithRequestID(ctx context.Context, requestID, repo, startID, role, attemptID, agentID, executionID string) (CampaignStartLaunch, error) {
	if strings.TrimSpace(requestID) == "" {
		requestID = newUUID()
	}
	// A role can only be bound if its native hook registered under the
	// ordinary session profile. Readiness is non-claiming and checks both
	// session identifiers against the authenticated caller.
	if c.Native != nil {
		if _, err := c.SessionInboxReady(ctx, core.AgentSessionRef{AgentID: agentID, ExecutionID: executionID}); err != nil {
			return CampaignStartLaunch{}, fmt.Errorf("verify session_token_file for native role: %w", err)
		}
	}
	req := core.BindCampaignStartRoleRequest{
		RequestID:   requestID,
		Repo:        repo,
		StartID:     startID,
		Role:        role,
		AttemptID:   attemptID,
		AgentID:     agentID,
		ExecutionID: executionID,
	}
	var st core.CampaignStart
	if err := c.API.Call(ctx, "campaign-launch-bind", req, &st); err != nil {
		return CampaignStartLaunch{}, err
	}
	out, err := launchFromStart(st, role)
	if err != nil {
		return CampaignStartLaunch{}, err
	}
	if out.State == core.CampaignRoleReleased {
		return out, nil
	}
	if out.AgentID == "" || out.ExecutionID == "" {
		return CampaignStartLaunch{}, fmt.Errorf("campaign-launch-bind returned role %q missing bound session identity", role)
	}
	return out, nil
}

func (c Client) FailLaunch(ctx context.Context, repo, startID, role, attemptID, code, detail string) (CampaignStartLaunch, error) {
	return c.FailLaunchForExecution(ctx, repo, startID, role, attemptID, "", code, detail)
}

func (c Client) FailLaunchForExecution(ctx context.Context, repo, startID, role, attemptID, executionID, code, detail string) (CampaignStartLaunch, error) {
	req := core.FailCampaignStartRoleRequest{
		RequestID:   newUUID(),
		Repo:        repo,
		StartID:     startID,
		Role:        role,
		AttemptID:   attemptID,
		ExecutionID: executionID,
		Code:        code,
		Detail:      truncateUTF8(strings.ReplaceAll(strings.ReplaceAll(detail, "\r", " "), "\n", " "), 2048),
	}
	var st core.CampaignStart
	if err := c.submit(ctx, "campaign-launch-fail", req, &st); err != nil {
		return CampaignStartLaunch{}, err
	}
	return launchFromStart(st, role)
}

func (c Client) LeaveSession(ctx context.Context, session core.AgentSessionRef) error {
	var out core.AgentInstance
	return c.nativeAPI().Call(ctx, "agent-leave", session, &out)
}

func launchFromClaim(claim core.CampaignStartLaunchClaim, wantRole string) (CampaignStartLaunch, error) {
	targetRole := claim.Role
	if targetRole == "" {
		targetRole = wantRole
	}
	if claim.Start.StartID == "" || targetRole == "" || claim.Launch.AttemptID == "" {
		return CampaignStartLaunch{}, fmt.Errorf("campaign launch claim missing start_id, role, or attempt_id identity")
	}
	var roleObj core.CampaignStartRole
	for _, r := range claim.Start.Roles {
		if r.Role == targetRole {
			roleObj = r
			break
		}
	}
	if roleObj.Role == "" {
		return CampaignStartLaunch{}, fmt.Errorf("campaign launch claim missing role %q in start %s", targetRole, claim.Start.StartID)
	}
	if roleObj.Launch == nil {
		l := claim.Launch
		roleObj.Launch = &l
	}
	out := launchFromRole(claim.Start.StartID, claim.Start.Campaign, claim.Start.Workspace, roleObj)
	out.InitialPrompt = buildRoleInitialPrompt(claim.Start, roleObj)
	return out, nil
}

func launchFromStart(st core.CampaignStart, role string) (CampaignStartLaunch, error) {
	if st.StartID == "" || role == "" {
		return CampaignStartLaunch{}, fmt.Errorf("campaign start response missing start_id or role identity")
	}
	for _, r := range st.Roles {
		if r.Role == role {
			return launchFromRole(st.StartID, st.Campaign, st.Workspace, r), nil
		}
	}
	return CampaignStartLaunch{}, fmt.Errorf("campaign start %s missing role %q", st.StartID, role)
}

func launchFromRole(startID, campaign, fallbackWS string, r core.CampaignStartRole) CampaignStartLaunch {
	ws := r.Workspace
	if ws == "" {
		ws = fallbackWS
	}
	out := CampaignStartLaunch{
		StartID:     startID,
		Campaign:    campaign,
		Role:        r.Role,
		RoleLabel:   r.RoleLabel,
		LauncherID:  r.LauncherID,
		CandidateID: r.CandidateID,
		CapacityKey: r.CapacityKey,
		Harness:     r.Harness,
		Model:       r.Model,
		RouteID:     r.RouteID,
		Workspace:   ws,
		State:       r.State,
		AgentID:     strings.TrimPrefix(r.Principal, "agent/"),
		ExecutionID: r.ExecutionID,
	}
	if r.Launch != nil {
		out.AttemptID = r.Launch.AttemptID
		out.ExpectedBinding = r.Launch.ExpectedBinding
		out.NativeSessionID = r.Launch.ExpectedNativeSession
		exp := r.Launch.LeaseExpiresAt
		out.LeaseExpiresAt = &exp
	}
	return out
}

func buildRoleInitialPrompt(st core.CampaignStart, r core.CampaignStartRole) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You are the %s role (%s) for Cairn campaign %s (start_id %s).", r.Role, r.RoleLabel, st.Campaign, st.StartID)
	if st.Workspace != "" {
		fmt.Fprintf(&b, "\nWorkspace: %s", st.Workspace)
	}
	if st.Description != "" {
		fmt.Fprintf(&b, "\nObjective:\n%s", st.Description)
	}
	if r.Role == "lead" {
		fmt.Fprintf(&b, "\nComplete this initial session turn so the launcher binds your session; accept campaign %s (start_id %s) only after the campaign invitation arrives in your Cairn session inbox.", st.Campaign, st.StartID)
	} else {
		fmt.Fprintf(&b, "\nStay available on your Cairn session inbox for campaign %s assignments from the campaign lead.", st.Campaign)
	}
	return b.String()
}

func (c Client) GetStart(ctx context.Context, repo, startID string) (core.CampaignStart, error) {
	var out core.CampaignStart
	err := c.API.Call(ctx, "campaign-start-get", core.GetCampaignStartRequest{
		Repo:    repo,
		StartID: startID,
	}, &out)
	return out, err
}

func (c Client) HeartbeatSession(ctx context.Context, session core.AgentSessionRef) (core.AgentInstance, error) {
	var out core.AgentInstance
	if err := c.nativeAPI().Call(ctx, "agent-heartbeat", session, &out); err != nil {
		return core.AgentInstance{}, err
	}
	if out.AgentID != "" && out.AgentID != session.AgentID {
		return core.AgentInstance{}, &core.Error{Code: "SESSION_MISMATCH", Message: fmt.Sprintf("agent-heartbeat returned agent_id %q for expected %q", out.AgentID, session.AgentID)}
	}
	if out.ExecutionID != "" && out.ExecutionID != session.ExecutionID {
		return core.AgentInstance{}, &core.Error{Code: "STALE_SESSION", Message: fmt.Sprintf("agent-heartbeat returned execution_id %q for expected %q", out.ExecutionID, session.ExecutionID)}
	}
	return out, nil
}

func (c Client) SessionInboxReady(ctx context.Context, session core.AgentSessionRef) (core.SessionInboxReadiness, error) {
	var out core.SessionInboxReadiness
	err := c.nativeAPI().Call(ctx, "session-inbox-ready", session, &out)
	return out, err
}
