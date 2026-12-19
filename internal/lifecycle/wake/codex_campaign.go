package wake

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/halbritt/cairn/internal/procpeer"
)

var codexHTTP401Pattern = regexp.MustCompile(`(?i)(?:^|[^a-z0-9-])401(?:[^a-z0-9-]|$)|http[_ ]?401|status[_ :=]*401`)

// CodexAppConn maintains one peer-verified WebSocket JSON-RPC session with a
// supervised codex app-server child for continuing campaign roles.
type CodexAppConn struct {
	ws  *codexWSConn
	rpc *codexRPC
	now func() time.Time
}

type CodexTurnResult struct {
	TurnID         string
	TerminalClass  string // "completed", "failed", "cancelled"
	FailureCode    string
	FailureMessage string
	ProviderQuota  bool
}

func OpenCodexAppServer(ctx context.Context, endpoint string, process ProcessRef, clientName string) (*CodexAppConn, error) {
	c := CodexQueueClient{ConnectTimeout: 10 * time.Second, RPCTimeout: 15 * time.Second, NoLifetimeReadLimit: true}
	ws, _, err := c.open(ctx, endpoint, process, procpeer.ProcessOwner)
	if err != nil {
		return nil, err
	}
	rpc := &codexRPC{
		ws:       ws,
		Deadline: c.now().Add(15 * time.Second),
		now:      c.now,
	}
	if _, err := rpc.call("initialize", map[string]any{
		"clientInfo":   map[string]any{"name": clientName, "version": "1"},
		"capabilities": map[string]any{"experimentalApi": true},
	}, false); err != nil {
		_ = ws.Close()
		return nil, err
	}
	if err := ws.sendText([]byte(`{"method":"initialized"}`)); err != nil {
		_ = ws.Close()
		return nil, err
	}
	return &CodexAppConn{ws: ws, rpc: rpc, now: c.now}, nil
}

func (a *CodexAppConn) Close() error {
	if a == nil || a.ws == nil {
		return nil
	}
	return a.ws.Close()
}

func (a *CodexAppConn) StartThread(ctx context.Context, cwd, model, approvalPolicy, sandbox string) (string, error) {
	params := map[string]any{
		"cwd":       cwd,
		"ephemeral": false,
	}
	if model != "" {
		params["model"] = model
	}
	if approvalPolicy != "" {
		params["approvalPolicy"] = approvalPolicy
	}
	if sandbox != "" {
		params["sandbox"] = sandbox
	}
	res, err := a.call(ctx, "thread/start", params)
	if err != nil {
		return "", err
	}
	return extractThreadID(res)
}

func (a *CodexAppConn) ResumeThread(ctx context.Context, threadID, cwd string) (string, error) {
	params := map[string]any{"threadId": threadID}
	if cwd != "" {
		params["cwd"] = cwd
	}
	res, err := a.call(ctx, "thread/resume", params)
	if err != nil {
		return "", err
	}
	return extractThreadID(res)
}

func (a *CodexAppConn) StartTurn(ctx context.Context, threadID, prompt string) (string, error) {
	res, err := a.call(ctx, "turn/start", map[string]any{
		"threadId": threadID,
		"input": []any{
			map[string]any{
				"type":         "text",
				"text":         prompt,
				"textElements": []any{},
			},
		},
	})
	if err != nil {
		return "", err
	}
	turn, _ := res["turn"].(map[string]any)
	turnID, _ := turn["id"].(string)
	if turnID == "" {
		return "", &CodexQueueError{Message: "native Codex returned no turn id"}
	}
	return turnID, nil
}

// A campaign keeps one app-server connection across many turns. A single
// completion may contain all its tool items. Bound each assembled message,
// including continuation frames, independently of the ordinary wake budget.
const codexCampaignMessageBytes = 8 << 20

// Poll inside the reader used by io.ReadFull. A poll timeout is not the
// start of another WebSocket frame, even if the previous read was short.
type campaignReader struct {
	ctx      context.Context
	ws       *codexWSConn
	now      func() time.Time
	deadline time.Time
}

func (r campaignReader) Read(p []byte) (int, error) {
	for {
		if err := r.ctx.Err(); err != nil {
			return 0, err
		}
		left := r.deadline.Sub(r.now())
		if left <= 0 {
			return 0, context.DeadlineExceeded
		}
		if d, ok := r.ctx.Deadline(); ok {
			left = min(left, time.Until(d))
		}
		if left <= 0 {
			return 0, context.DeadlineExceeded
		}
		r.ws.setTimeout(min(left, 2*time.Second))
		n, err := r.ws.reader.Read(p)
		if !isTimeoutErr(err) {
			return n, err
		}
		if n > 0 {
			return n, nil
		}
	}
}

// Decode just the control fields. A large completed turn may include all
// prior tool output, which the launcher does not need to retain or log.
type codexTurnNotice struct {
	Method string
	Params struct {
		ThreadID string
		TurnID   string
		codexProblem
		Turn struct {
			ID     string
			Status string
			codexProblem
		}
	}
}

type codexProblem struct {
	Error          map[string]any
	Message        string
	Code           any
	CodexErrorInfo any
}

func (r *CodexTurnResult) observeProblem(p codexProblem) {
	code, text, quota := classifyCodexErrorParams(map[string]any{
		"message": p.Message, "code": p.Code, "codexErrorInfo": p.CodexErrorInfo,
	})
	if p.Error != nil {
		code, text, quota = classifyCodexErrorParams(p.Error)
	}
	if r.ProviderQuota && !quota {
		return
	}
	if code != "" {
		r.FailureCode = code
	}
	if text != "" {
		r.FailureMessage = text
	}
	r.ProviderQuota = r.ProviderQuota || quota
}

func (a *CodexAppConn) WaitTurn(ctx context.Context, threadID, turnID string, timeout time.Duration) (CodexTurnResult, error) {
	out := CodexTurnResult{TurnID: turnID}
	if threadID == "" || turnID == "" {
		return out, &CodexQueueError{Message: "native Codex requires a thread and turn id"}
	}
	r := campaignReader{ctx: ctx, ws: a.ws, now: a.now, deadline: a.now().Add(timeout)}
	for {
		raw, err := a.ws.recvTextFrom(r, codexCampaignMessageBytes)
		if err != nil {
			if ctx.Err() != nil {
				return out, ctx.Err()
			}
			if errors.Is(err, context.DeadlineExceeded) {
				return out, errors.New("timed out waiting for codex turn completion")
			}
			return out, err
		}
		var msg codexTurnNotice
		if json.Unmarshal(raw, &msg) != nil {
			continue
		}
		if err := ctx.Err(); err != nil {
			return out, err
		}
		if !a.now().Before(r.deadline) {
			return out, errors.New("timed out waiting for codex turn completion")
		}
		p := msg.Params
		if p.ThreadID != threadID || (p.Turn.ID == "" && p.TurnID == "") ||
			(p.Turn.ID != "" && p.Turn.ID != turnID) || (p.TurnID != "" && p.TurnID != turnID) {
			continue
		}
		switch msg.Method {
		case "error":
			out.observeProblem(p.codexProblem)
		case "turn/failed", "turn/cancelled":
			out.TerminalClass = strings.TrimPrefix(msg.Method, "turn/")
			out.observeProblem(p.codexProblem)
			out.observeProblem(p.Turn.codexProblem)
			return out, nil
		case "turn/completed":
			switch p.Turn.Status {
			case "failed":
				out.TerminalClass = "failed"
				out.observeProblem(p.codexProblem)
				out.observeProblem(p.Turn.codexProblem)
			case "interrupted", "cancelled":
				out.TerminalClass = "cancelled"
			case "completed":
				out.TerminalClass = "completed"
			default:
				return out, &CodexQueueError{Message: "native Codex returned an unknown turn status"}
			}
			return out, nil
		}
	}
}

func (a *CodexAppConn) call(ctx context.Context, method string, params map[string]any) (map[string]any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	deadline := a.now().Add(15 * time.Second)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	a.rpc.Deadline = deadline
	r := campaignReader{ctx: ctx, ws: a.ws, now: a.now, deadline: deadline}
	return a.rpc.callWithReader(method, params, false, func() ([]byte, error) {
		return a.ws.recvTextFrom(r, codexCampaignMessageBytes)
	})
}

func extractThreadID(res map[string]any) (string, error) {
	thread, _ := res["thread"].(map[string]any)
	id, _ := thread["id"].(string)
	if id == "" {
		return "", &CodexQueueError{Message: "native Codex returned no thread id"}
	}
	return id, nil
}

func classifyCodexErrorParams(m map[string]any) (string, string, bool) {
	if m == nil {
		return "", "", false
	}
	errObj, _ := m["error"].(map[string]any)
	if errObj == nil {
		errObj = m
	}
	msg, _ := errObj["message"].(string)
	code, _ := errObj["code"].(string)
	if info, ok := errObj["codexErrorInfo"].(string); ok && code == "" {
		code = info
	}
	low := strings.ToLower(msg + " " + code)
	auth := codexHTTP401Pattern.MatchString(low) ||
		strings.Contains(low, "unauthorized") ||
		strings.Contains(low, "authentication") ||
		strings.Contains(low, "invalid_api_key") ||
		strings.Contains(low, "invalid api key") ||
		strings.Contains(low, "invalid_token") ||
		strings.Contains(low, "token expired") ||
		strings.Contains(low, "expired_token") ||
		strings.Contains(low, "auth_error")
	quota := auth ||
		strings.Contains(low, "quota") ||
		strings.Contains(low, "rate limit") ||
		strings.Contains(low, "rate_limit") ||
		strings.Contains(low, "429") ||
		strings.Contains(low, "billing") ||
		strings.Contains(low, "usage limit") ||
		strings.Contains(low, "insufficient_quota")
	if auth && (code == "" || strings.HasPrefix(strings.ToLower(code), "http_")) {
		code = "authentication_failed"
	} else if quota && code == "" {
		code = "quota_exhausted"
	}
	return code, msg, quota
}

func isTimeoutErr(err error) bool {
	type timeout interface{ Timeout() bool }
	var te timeout
	return errors.As(err, &te) && te.Timeout()
}
