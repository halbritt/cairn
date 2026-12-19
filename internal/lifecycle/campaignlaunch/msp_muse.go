package campaignlaunch

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
)

// Version, epoch and stable schema are one compatibility decision. Never
// accept a new epoch based on the executable name or version alone.
func supportedMuseProtocol(version string, epoch int, fingerprint string) bool {
	switch version {
	case "1.4.28":
		return epoch == 0 && fingerprint == "sha256:ae5eb5f0dea7d3019da71f157f9e703120d4d43648fdd367bef9d15218e21ed5"
	case "1.5.1":
		return epoch == 2 && fingerprint == "sha256:33703b4303bfe0605a52bb2b29607a34709f1cc25acc4e429b320079c97759d2"
	default:
		return false
	}
}

// The host may finish processing a turn even if the provider truncated
// or refused the answer. Use the same evidence on the wire and on resume.
type museTurnOutcome struct {
	TurnID       string    `json:"turnId"`
	Terminal     string    `json:"terminal"`
	FinishReason string    `json:"finishReason"`
	Refusal      *struct{} `json:"refusal"`
}

func (o museTurnOutcome) completed() bool {
	return o.Terminal == "completed" && o.Refusal == nil &&
		o.FinishReason != "length" && o.FinishReason != "content_filter"
}

var errMuseTransport = errors.New("Muse MSP process connection ended")

type museRPC struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      uint64          `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *museRPCError   `json:"error,omitempty"`
}

type museRPCError struct {
	Message string `json:"message"`
	Data    struct {
		Kind string `json:"kind"`
	} `json:"data"`
}

type museMSP struct {
	cmd      *exec.Cmd
	input    io.WriteCloser
	output   io.ReadCloser
	messages chan museRPC
	exited   chan struct{}
	closing  chan struct{}
	nextID   uint64
	events   []museRPC
}

func startMuseMSP(cfg Config, eff EffectiveExecution, rec AttemptRecord, opts RunOptions) (*museMSP, error) {
	cmd := exec.Command(cfg.Command[0], "serve", "--provider", museProvider, "--model", eff.Model,
		"--contributor-mode", "off", "--disable-request-user-input")
	cmd.Dir = rec.Workspace
	cmd.Env = museProcessEnv(cfg, opts.LookupEnv, os.Environ())
	// Keep the runner's retained sessions outside the interactive Muse store.
	root := filepath.Join(cfg.StateDirectory, "muse-native", rec.AttemptID)
	if err := os.MkdirAll(root, 0700); err != nil {
		return nil, err
	}
	cmd.Env = append(cmd.Env, "MUSE_SESSIONS_DIR="+filepath.Join(root, "sessions"),
		"MUSE_PROJECTS_HOME="+filepath.Join(root, "projects"))
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Stderr = nil
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		_ = in.Close()
		return nil, err
	}
	cmd.Stdout = writer
	if err := cmd.Start(); err != nil {
		_ = in.Close()
		_ = reader.Close()
		_ = writer.Close()
		return nil, err
	}
	_ = writer.Close()
	process := &museMSP{
		cmd: cmd, input: in, output: reader, messages: make(chan museRPC, 16),
		exited: make(chan struct{}), closing: make(chan struct{}),
	}
	go process.readMessages()
	go func() {
		_ = cmd.Wait()
		// The explicitly owned group can still have children after its leader exits.
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		close(process.exited)
	}()
	return process, nil
}

func (m *museMSP) readMessages() {
	defer close(m.messages)
	scanner := bufio.NewScanner(m.output)
	scanner.Buffer(make([]byte, 64*1024), 8*1024*1024)
	for scanner.Scan() {
		var message museRPC
		if json.Unmarshal(scanner.Bytes(), &message) != nil || message.JSONRPC != "2.0" {
			return
		}
		if message.ID == 0 && !slices.Contains([]string{"turn/completed", "turn/modelRetryScheduled", "turn/retryScheduled"}, message.Method) {
			continue
		}
		select {
		case m.messages <- message:
		case <-m.closing:
			return
		}
	}
}

func (m *museMSP) close() {
	close(m.closing)
	_ = m.input.Close()
	_ = m.output.Close()
	select {
	case <-m.exited:
		return
	case <-time.After(100 * time.Millisecond):
	}
	select {
	case <-m.exited:
	default:
		_ = syscall.Kill(-m.cmd.Process.Pid, syscall.SIGTERM)
		select {
		case <-m.exited:
		case <-time.After(350 * time.Millisecond):
			_ = syscall.Kill(-m.cmd.Process.Pid, syscall.SIGKILL)
			<-m.exited
		}
	}
}

func (m *museMSP) write(ctx context.Context, id uint64, method string, params any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() {
		done <- json.NewEncoder(m.input).Encode(museRPC{JSONRPC: "2.0", ID: id, Method: method, Params: raw})
	}()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-done:
		if err != nil {
			return errMuseTransport
		}
		return nil
	}
}

func (m *museMSP) read(ctx context.Context) (museRPC, error) {
	select {
	case <-ctx.Done():
		return museRPC{}, ctx.Err()
	case message, ok := <-m.messages:
		if !ok {
			return museRPC{}, errMuseTransport
		}
		return message, nil
	}
}

func (m *museMSP) call(ctx context.Context, method string, params, result any) error {
	m.nextID++
	id := m.nextID
	if err := m.write(ctx, id, method, params); err != nil {
		return err
	}
	for {
		message, err := m.read(ctx)
		if err != nil {
			return err
		}
		if message.ID == 0 {
			if len(m.events) >= 16 {
				return errors.New("Muse MSP exceeded the pre-response event limit")
			}
			m.events = append(m.events, message)
			continue
		}
		if message.ID != id || message.Method != "" {
			return errors.New("Muse MSP returned an unexpected response ID")
		}
		if message.Error != nil {
			var provider *ProviderFailureError
			err := museProviderFailure(message.Error.Data.Kind, message.Error.Message, false, 0, "Muse MSP request failed")
			if errors.As(err, &provider) {
				return provider
			}
			return &museMSPRefusal{method: method, kind: message.Error.Data.Kind}
		}
		if len(message.Result) == 0 || (result != nil && json.Unmarshal(message.Result, result) != nil) {
			return fmt.Errorf("Muse MSP returned an invalid result for %s", method)
		}
		return nil
	}
}

func (m *museMSP) initialize(ctx context.Context) error {
	var result struct {
		Server struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"serverInfo"`
		Schema struct {
			Version     int    `json:"version"`
			Epoch       *int   `json:"compatibilityEpoch"`
			Fingerprint string `json:"fingerprint"`
		} `json:"schema"`
		Durability   string   `json:"sessionDurability"`
		Capabilities []string `json:"grantedCapabilities"`
	}
	params := map[string]any{
		"clientInfo": map[string]string{"name": "cairn_campaign_launcher", "version": "1"},
		"capabilities": map[string]any{
			"userInputDialogs":      false,
			"requestedCapabilities": []string{"sessionMcp"},
		},
	}
	if err := m.call(ctx, "initialize", params, &result); err != nil {
		return err
	}
	if result.Server.Name != "muse" || result.Schema.Version != 1 || result.Schema.Epoch == nil ||
		!supportedMuseProtocol(result.Server.Version, *result.Schema.Epoch, result.Schema.Fingerprint) ||
		result.Durability != "durable" ||
		!slices.Contains(result.Capabilities, "sessionMcp") {
		return errors.New("Muse MSP protocol, durability or session MCP capability does not match the pinned image")
	}
	return m.write(ctx, 0, "initialized", struct{}{})
}

func museNewCommandID() (string, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return "", err
	}
	return id.String(), nil
}

func museCanonicalID(id string) bool {
	parsed, err := uuid.Parse(id)
	return err == nil && parsed != uuid.Nil && parsed.String() == id
}

func museProviderFailure(kind, detail string, quota bool, httpStatus int, fallback string) error {
	switch {
	case kind == "authRequired", httpStatus == 401, httpStatus == 403:
		return &ProviderFailureError{Code: "authentication_failed", Message: "Muse subscription authentication failed", Quota: true}
	case quota, httpStatus == 429:
		return &ProviderFailureError{Code: "quota_exhausted", Message: "Muse subscription quota or rate limit refused the turn", Quota: true}
	}
	var provider *ProviderFailureError
	err := classifyCommandFailure(kind+" "+detail, errors.New(fallback))
	if errors.As(err, &provider) {
		return &ProviderFailureError{Code: provider.Code, Message: "Muse subscription refused the request (" + provider.Code + ")", Quota: true}
	}
	return errors.New(fallback)
}

type museMSPRefusal struct {
	method string
	kind   string
}

func (e *museMSPRefusal) Error() string {
	return "Muse MSP refused " + e.method
}

func executeMuseTurn(
	ctx context.Context, process *museMSP, sessionID, prompt, reasoningEffort string,
	submission *museSubmission, persist func() error, client Client, ref core.AgentSessionRef,
) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	go func() {
		ticker := time.NewTicker(20 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				instance, err := client.HeartbeatSession(ctx, ref)
				if err != nil && (isTerminalSessionErr(err) || isFatalSessionProtocolErr(err)) {
					cancel(err)
					return
				}
				if instance.Stopped {
					cancel(errRoleReleased)
					return
				}
			}
		}
	}()
	params := map[string]any{
		"commandId": submission.CommandID, "sessionId": sessionID,
		"input": []map[string]string{{"type": "text", "text": prompt}},
	}
	if reasoningEffort != "" {
		params["reasoningEffort"] = reasoningEffort
	}
	var result struct {
		CommandID      string `json:"commandId"`
		Status         string `json:"status"`
		Disposition    string `json:"disposition"`
		StartedNewTurn bool   `json:"startedNewTurn"`
		TurnID         string `json:"turnId"`
	}
	if err := process.call(ctx, "turn/start", params, &result); err != nil {
		if cause := context.Cause(ctx); cause != nil {
			return cause
		}
		return err
	}
	if result.CommandID != submission.CommandID || result.Status != "accepted" || result.Disposition != "started" ||
		!result.StartedNewTurn || !museCanonicalID(result.TurnID) {
		return museAmbiguousTurn()
	}
	submission.TurnID = result.TurnID
	done := false
	defer func() {
		if !done {
			cancelCtx, stop := context.WithTimeout(context.Background(), 500*time.Millisecond)
			defer stop()
			commandID, err := museNewCommandID()
			if err == nil {
				_ = process.call(cancelCtx, "turn/cancel", map[string]string{
					"commandId": commandID, "sessionId": sessionID, "turnId": result.TurnID,
				}, nil)
			}
		}
	}()
	if err := persist(); err != nil {
		return err
	}
	for {
		var msg museRPC
		if len(process.events) != 0 {
			msg = process.events[0]
			process.events = process.events[1:]
		} else {
			var err error
			msg, err = process.read(ctx)
			if err != nil {
				if cause := context.Cause(ctx); cause != nil {
					return cause
				}
				return err
			}
		}
		var event struct {
			museTurnOutcome
			SessionID  string `json:"sessionId"`
			HTTPStatus int    `json:"httpStatus"`
			ErrorKind  string `json:"errorKind"`
			Error      *struct {
				Kind          string          `json:"kind"`
				Message       string          `json:"message"`
				Quota         json.RawMessage `json:"quota"`
				RequestDenied bool            `json:"requestDenied"`
			} `json:"error"`
		}
		if msg.ID != 0 || json.Unmarshal(msg.Params, &event) != nil || event.TurnID != result.TurnID || event.SessionID != sessionID {
			return museAmbiguousTurn()
		}
		switch msg.Method {
		case "turn/modelRetryScheduled", "turn/retryScheduled":
			var provider *ProviderFailureError
			failure := museProviderFailure(event.ErrorKind, "", false, event.HTTPStatus, "Muse provider retry")
			if errors.As(failure, &provider) {
				return provider
			}
		case "turn/completed":
			done = true
			switch event.Terminal {
			case "completed":
				if !event.completed() {
					return museAmbiguousTurn()
				}
				return nil
			case "failed":
				if event.Error != nil {
					quota := len(event.Error.Quota) > 0 && string(event.Error.Quota) != "null"
					return museProviderFailure(event.Error.Kind, event.Error.Message, quota, 0, "Muse turn failed")
				}
				return errors.New("Muse turn failed")
			case "cancelled":
				return errors.New("Muse turn was cancelled")
			}
			return museAmbiguousTurn()
		}
	}
}
