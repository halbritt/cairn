package campaignlaunch

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/halbritt/cairn/core"
)

type museJournal struct {
	AttemptID      string          `json:"attempt_id"`
	NativeID       string          `json:"native_id"`
	StartCommandID string          `json:"start_command_id"`
	RegistrationID string          `json:"registration_id"`
	Started        bool            `json:"started"`
	Initial        bool            `json:"initial"`
	Deliveries     map[string]bool `json:"deliveries,omitempty"`
	Pending        *museSubmission `json:"pending,omitempty"`
}

type museSubmission struct {
	CommandID string `json:"command_id"`
	TurnID    string `json:"turn_id,omitempty"`
}

func museJournalPath(stateDir, attemptID string) string {
	return filepath.Join(stateDir, attemptID+".muse.json")
}

func loadMuseJournal(path string, rec AttemptRecord) (museJournal, bool, error) {
	var journal museJournal
	raw, readErr := readPrivateJSONFile(path, 1<<20)
	if os.IsNotExist(readErr) {
		if rec.NativeSessionID != "" {
			return journal, false, errors.New("Muse recovery journal is missing for the bound session")
		}
		var err error
		journal.NativeID, err = museNewCommandID()
		if err != nil {
			return journal, false, err
		}
		journal.StartCommandID, err = museNewCommandID()
		if err != nil {
			return journal, false, err
		}
		journal.AttemptID = rec.AttemptID
		journal.RegistrationID = newUUID()
		journal.Deliveries = make(map[string]bool)
		return journal, true, writeJSONAtomic(path, journal)
	}
	if readErr != nil || json.Unmarshal(raw, &journal) != nil || journal.AttemptID != rec.AttemptID ||
		!museCanonicalID(journal.NativeID) || !museCanonicalID(journal.StartCommandID) ||
		!museCanonicalID(journal.RegistrationID) || rec.NativeSessionID != "" && rec.NativeSessionID != journal.NativeID ||
		journal.Pending != nil && (!museCanonicalID(journal.Pending.CommandID) ||
			journal.Pending.TurnID != "" && !museCanonicalID(journal.Pending.TurnID)) {
		return journal, false, errors.New("Muse recovery journal does not match the campaign attempt")
	}
	if journal.Deliveries == nil {
		journal.Deliveries = make(map[string]bool)
	}
	return journal, false, nil
}

type museSessionResult struct {
	Session struct {
		ID        string `json:"sessionId"`
		Provider  string `json:"providerId"`
		Model     string `json:"modelId"`
		Workspace string `json:"workspaceRoot"`
		Status    string `json:"status"`
		Approval  struct {
			Mode string `json:"mode"`
		} `json:"approvalMode"`
		ActiveTurnID *string `json:"activeTurnId"`
	} `json:"session"`
	LastTurn *struct {
		ID       string `json:"turnId"`
		Terminal string `json:"terminal"`
	} `json:"lastTurn"`
	Pending []json.RawMessage `json:"pendingRequests"`
}

func (m *museMSP) openSession(ctx context.Context, cfg Config, eff EffectiveExecution, rec AttemptRecord, journal museJournal, fresh bool) (museSessionResult, error) {
	config := map[string]any{"mcpServers": map[string]any{
		"cairn_campaign": map[string]any{
			"transport": "stdio", "mode": "required", "framing": "lineDelimitedJson",
			"command": cfg.CommandEnv["CAIRN_BIN"],
			"args": []string{
				"mcp", "--socket", cfg.Socket, "--token-file", cfg.SessionTokenFile,
				"--repo", cfg.Repo, "--task", rec.AttemptID, "--run", rec.AttemptID,
				"--binding", cfg.CoordinationBinding, "--client-harness", "muse",
				"--messaging", "--native-session", journal.NativeID,
			},
		},
	}}
	var result museSessionResult
	if !fresh {
		resumeID, err := museNewCommandID()
		if err != nil {
			return result, err
		}
		err = m.call(ctx, "session/resume", map[string]any{
			"commandId": resumeID, "sessionId": journal.NativeID, "excludeItems": true,
			"recoveryMode": "off", "config": config,
		}, &result)
		var refusal *museMSPRefusal
		if err != nil && (journal.Started || !errors.As(err, &refusal) || refusal.kind != "sessionNotFound") {
			return result, err
		}
		fresh = err != nil
	}
	if fresh {
		if err := m.call(ctx, "session/start", map[string]any{
			"commandId": journal.StartCommandID, "sessionId": journal.NativeID, "workspaceRoot": rec.Workspace,
			"providerId": museProvider, "modelId": eff.Model, "approvalMode": "denyUnmatched", "recoveryMode": "off",
			"config": config,
		}, &result); err != nil {
			return result, err
		}
	}
	session := result.Session
	if session.ID != journal.NativeID || session.Provider != museProvider || session.Model != eff.Model ||
		session.Workspace != rec.Workspace || session.Approval.Mode != "denyUnmatched" {
		return result, &TerminalFailureError{Code: "session_mismatch", Message: "Muse MSP returned a different session, workspace, provider, model or approval mode"}
	}
	if session.Status != "idle" || session.ActiveTurnID != nil || len(result.Pending) != 0 {
		return result, museAmbiguousTurn()
	}
	return result, nil
}

func registerMuseSession(ctx context.Context, cfg Config, eff EffectiveExecution, rec AttemptRecord, journal museJournal, client Client) error {
	rc, err := readRoleContext(rec.ContextFile)
	if err != nil {
		return err
	}
	if rc.Schema != RoleLaunchContextSchema || rc.AttemptID != rec.AttemptID || rc.StartID != rec.StartID ||
		rc.Role != rec.Role || rc.Collection != cfg.Repo || rc.NativeSessionID != "" && rc.NativeSessionID != journal.NativeID {
		return errors.New("Muse role context differs from the managed session")
	}
	if rc.Session != nil {
		if rc.NativeSessionID != journal.NativeID || !museCanonicalID(rc.Session.AgentID) || !museCanonicalID(rc.Session.ExecutionID) {
			return errors.New("Muse role context has an invalid native receipt")
		}
		return nil
	}
	req := core.RegisterAgentRequest{
		RequestID: journal.RegistrationID, Repo: cfg.Repo, Binding: cfg.CoordinationBinding,
		NativeSessionID: journal.NativeID, RoleAttemptID: rec.AttemptID,
		Metadata: core.AgentMetadata{
			Harness: "muse", Model: eff.Model, ObservedModel: eff.Model, Project: filepath.Base(rec.Workspace),
			Workspace: rec.Workspace, State: "idle", DeliveryMode: "existing-session",
		},
	}
	var inst core.AgentInstance
	native := Client{API: client.nativeAPI()}
	if err := native.submit(ctx, "agent-register", req, &inst); err != nil {
		return err
	}
	if inst.Repo != cfg.Repo || inst.NativeSessionID != journal.NativeID || !museCanonicalID(inst.AgentID) ||
		!museCanonicalID(inst.ExecutionID) || rec.AgentID != "" && inst.AgentID != rec.AgentID ||
		rec.ExecutionID != "" && inst.ExecutionID != rec.ExecutionID {
		return errors.New("Muse registration returned a different native identity")
	}
	rc.NativeSessionID = journal.NativeID
	rc.Session = &SessionReceipt{AgentID: inst.AgentID, ExecutionID: inst.ExecutionID}
	rc.SessionInbox = inst.Inbox
	if err := writeJSONAtomic(rec.ContextFile, rc); err != nil {
		_ = client.LeaveSession(ctx, core.AgentSessionRef{AgentID: inst.AgentID, ExecutionID: inst.ExecutionID})
		return err
	}
	return nil
}

func museAmbiguousTurn() error {
	return &TerminalFailureError{Code: "muse_turn_unsettled", Message: "Muse turn disposition is uncertain. Reconcile the assignment before restarting the role."}
}

func runMuseRole(ctx context.Context, cfg Config, eff EffectiveExecution, state *attemptState, client Client, opts RunOptions) error {
	if opts.LookupEnv == nil {
		opts.LookupEnv = os.Getenv
	}
	rec := state.snapshot()
	if ready, code := checkMuseRouteReady(cfg, eff, opts.LookupEnv, rec.Workspace); !ready {
		return &TerminalFailureError{Code: code, Message: code}
	}
	path := museJournalPath(cfg.StateDirectory, rec.AttemptID)
	journal, fresh, err := loadMuseJournal(path, rec)
	if err != nil {
		return err
	}
	var process *museMSP
	open := func(fresh bool) error {
		if ready, code := checkMuseRouteReady(cfg, eff, opts.LookupEnv, rec.Workspace); !ready {
			return &TerminalFailureError{Code: code, Message: code}
		}
		newProcess, err := startMuseMSP(cfg, eff, rec, opts)
		if err != nil {
			return err
		}
		process = newProcess
		openCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		if err := process.initialize(openCtx); err != nil {
			return err
		}
		result, err := process.openSession(openCtx, cfg, eff, rec, journal, fresh)
		if err != nil {
			return err
		}
		if journal.Pending != nil {
			if journal.Pending.TurnID == "" || result.LastTurn == nil ||
				result.LastTurn.ID != journal.Pending.TurnID || result.LastTurn.Terminal != "completed" {
				return museAmbiguousTurn()
			}
			journal.Pending = nil
		}
		journal.Started = true
		return writeJSONAtomic(path, journal)
	}
	defer func() {
		if process != nil {
			process.close()
		}
	}()
	recovered := false
	reopen := func() error {
		if recovered {
			return errMuseTransport
		}
		recovered = true
		process.close()
		process = nil
		return open(false)
	}
	if err := open(fresh); err != nil {
		if !errors.Is(err, errMuseTransport) {
			return err
		}
		if err := reopen(); err != nil {
			return err
		}
	}
	if err := registerMuseSession(ctx, cfg, eff, rec, journal, client); err != nil {
		return err
	}
	if err := state.finishBinding(ctx, cfg, client, journal.NativeID); err != nil {
		state.absorbHookSessionForCleanup(journal.NativeID)
		return err
	}
	if !state.isBound() {
		return errors.New("Muse campaign session did not bind")
	}
	timeout := 5 * time.Minute
	if cfg.TurnTimeoutSeconds > 0 {
		timeout = time.Duration(cfg.TurnTimeoutSeconds) * time.Second
	}
	runTurn := func(parent context.Context, prompt, delivery string) error {
		if ready, code := checkMuseRouteReady(cfg, eff, opts.LookupEnv, rec.Workspace); !ready {
			return &TerminalFailureError{Code: code, Message: code}
		}
		select {
		case <-process.exited:
			if err := reopen(); err != nil {
				return err
			}
		default:
		}
		if delivery == "" {
			journal.Initial = true
		} else {
			if journal.Deliveries[delivery] || len(journal.Deliveries) >= 10000 {
				return museAmbiguousTurn()
			}
			journal.Deliveries[delivery] = true
		}
		commandID, err := museNewCommandID()
		if err != nil {
			return err
		}
		journal.Pending = &museSubmission{CommandID: commandID}
		if err := writeJSONAtomic(path, journal); err != nil {
			return err
		}
		turnCtx, cancel := context.WithTimeout(parent, timeout)
		defer cancel()
		cur := state.snapshot()
		err = executeMuseTurn(turnCtx, process, journal.NativeID, prompt, cfg.CommandEnv["MUSE_REASONING_EFFORT"],
			journal.Pending, func() error { return writeJSONAtomic(path, journal) },
			client, core.AgentSessionRef{AgentID: cur.AgentID, ExecutionID: cur.ExecutionID})
		if errors.Is(err, errMuseTransport) {
			return reopen()
		}
		if err != nil {
			return err
		}
		journal.Pending = nil
		return writeJSONAtomic(path, journal)
	}
	if !journal.Initial {
		if err := runTurn(ctx, buildRolePrompt(cfg, eff, rec), ""); err != nil {
			return err
		}
	}
	return runContinuingInboxLoop(ctx, cfg, state, client, opts, func(turnCtx context.Context, wakeText, delivery string) error {
		if !museCanonicalID(delivery) {
			return errors.New("Muse campaign wake did not identify the exact delivery")
		}
		return runTurn(turnCtx, wakeText, delivery)
	})
}
