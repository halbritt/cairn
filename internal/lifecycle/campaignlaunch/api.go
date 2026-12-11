package campaignlaunch

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/localapi"
)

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
	if len(cfg.Slots) == 0 {
		return []string{"launcher:" + cfg.Name}
	}
	ids := make([]string, 0, len(cfg.Slots)+1)
	ids = append(ids, "launcher:"+cfg.Name)
	for _, slot := range cfg.Slots {
		ids = append(ids, "launcher:"+cfg.Name+":"+slot.ID)
	}
	return ids
}

type Client struct {
	API APICaller
}

func (c Client) RegisterLauncher(ctx context.Context, cfg Config, activeCount int, routeReady bool, routeReason string) (core.CampaignLauncherSlot, error) {
	var out core.CampaignLauncherSlot
	req := core.RegisterCampaignLauncherRequest{
		RequestID:   newUUID(),
		Repo:        cfg.Repo,
		Spec:        cfg.Spec(),
		ActiveCount: activeCount,
		RouteReady:  &routeReady,
		RouteReason: routeReason,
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
		RouteReason:  routeReason,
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
		Reason:           reason,
		RetryAt:          retryAt,
		RouteReady:       &routeReady,
		RouteReason:      routeReason,
	}
	err := c.API.Call(ctx, "campaign-launcher-health", req, &out)
	return out, err
}

func newUUID() string { return uuid.NewString() }

func (c Client) ListLaunches(ctx context.Context, cfg Config) ([]CampaignStartLaunch, error) {
	seen := make(map[string]bool)
	var out []CampaignStartLaunch
	for _, id := range LauncherIDs(cfg) {
		var resp LaunchListResponse
		err := c.API.Call(ctx, "campaign-launch-list", map[string]any{
			"repo":        cfg.Repo,
			"launcher_id": id,
			"limit":       128,
		}, &resp)
		if err != nil {
			return nil, err
		}
		for _, item := range resp.Launches {
			key := item.AttemptID
			if key == "" {
				key = item.StartID + ":" + item.Role
			}
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, item)
		}
	}
	return out, nil
}

func (c Client) ClaimLaunch(ctx context.Context, repo, startID, role, expectedBinding string, leaseSeconds int) (CampaignStartLaunch, error) {
	var out CampaignStartLaunch
	req := map[string]any{
		"request_id":    newUUID(),
		"repo":          repo,
		"start_id":      startID,
		"role":          role,
		"lease_seconds": leaseSeconds,
	}
	if expectedBinding != "" {
		req["expected_binding"] = expectedBinding
	}
	err := c.API.Call(ctx, "campaign-launch-claim", req, &out)
	return out, err
}

func (c Client) RenewLaunch(ctx context.Context, repo, startID, role, attemptID string, leaseSeconds int) (CampaignStartLaunch, error) {
	var out CampaignStartLaunch
	err := c.API.Call(ctx, "campaign-launch-renew", map[string]any{
		"request_id":    newUUID(),
		"repo":          repo,
		"start_id":      startID,
		"role":          role,
		"attempt_id":    attemptID,
		"lease_seconds": leaseSeconds,
	}, &out)
	return out, err
}

func (c Client) BindLaunch(ctx context.Context, repo, startID, role, attemptID, agentID, executionID string) (CampaignStartLaunch, error) {
	var out CampaignStartLaunch
	err := c.API.Call(ctx, "campaign-launch-bind", map[string]any{
		"request_id":   newUUID(),
		"repo":         repo,
		"start_id":     startID,
		"role":         role,
		"attempt_id":   attemptID,
		"agent_id":     agentID,
		"execution_id": executionID,
	}, &out)
	return out, err
}

func (c Client) FailLaunch(ctx context.Context, repo, startID, role, attemptID, code, detail string) (CampaignStartLaunch, error) {
	var out CampaignStartLaunch
	err := c.API.Call(ctx, "campaign-launch-fail", map[string]any{
		"request_id": newUUID(),
		"repo":       repo,
		"start_id":   startID,
		"role":       role,
		"attempt_id": attemptID,
		"code":       code,
		"detail":     detail,
	}, &out)
	return out, err
}

func (c Client) HeartbeatSession(ctx context.Context, session core.AgentSessionRef) error {
	var ignored map[string]any
	return c.API.CallSession(ctx, session, "agent-heartbeat", session, &ignored)
}

func (c Client) SessionInboxReady(ctx context.Context, session core.AgentSessionRef) (core.SessionInboxReadiness, error) {
	var out core.SessionInboxReadiness
	err := c.API.CallSession(ctx, session, "session-inbox-ready", session, &out)
	return out, err
}
