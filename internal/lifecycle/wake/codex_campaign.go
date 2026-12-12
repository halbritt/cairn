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
	a.refreshDeadline(ctx, 15*time.Second)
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
	res, err := a.rpc.call("thread/start", params, false)
	if err != nil {
		return "", err
	}
	return extractThreadID(res)
}

func (a *CodexAppConn) ResumeThread(ctx context.Context, threadID, cwd string) (string, error) {
	a.refreshDeadline(ctx, 15*time.Second)
	params := map[string]any{"threadId": threadID}
	if cwd != "" {
		params["cwd"] = cwd
	}
	res, err := a.rpc.call("thread/resume", params, false)
	if err != nil {
		return "", err
	}
	return extractThreadID(res)
}

func (a *CodexAppConn) StartTurn(ctx context.Context, threadID, prompt string) (string, error) {
	a.refreshDeadline(ctx, 15*time.Second)
	res, err := a.rpc.call("turn/start", map[string]any{
		"threadId": threadID,
		"input": []any{
			map[string]any{
				"type":         "text",
				"text":         prompt,
				"textElements": []any{},
			},
		},
	}, false)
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

func (a *CodexAppConn) WaitTurn(ctx context.Context, threadID, turnID string, timeout time.Duration) (CodexTurnResult, error) {
	deadline := a.now().Add(timeout)
	var out CodexTurnResult
	out.TurnID = turnID
	for {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		left := deadline.Sub(a.now())
		if left <= 0 {
			return out, errors.New("timed out waiting for codex turn completion")
		}
		a.ws.setTimeout(min(left, 2*time.Second))
		raw, err := a.ws.recvText()
		if err != nil {
			if isTimeoutErr(err) {
				continue
			}
			return out, err
		}
		var msg map[string]any
		if json.Unmarshal(raw, &msg) != nil || msg == nil {
			continue
		}
		method, _ := msg["method"].(string)
		params, _ := msg["params"].(map[string]any)
		if tid, _ := params["threadId"].(string); tid != "" && tid != threadID {
			continue
		}
		switch method {
		case "error":
			code, text, quota := classifyCodexErrorParams(params)
			if text != "" {
				out.FailureCode = code
				out.FailureMessage = text
				out.ProviderQuota = out.ProviderQuota || quota
			}
		case "turn/failed", "turn/cancelled":
			if id := notificationTurnID(params); id != "" && turnID != "" && id != turnID {
				continue
			}
			out.TerminalClass = strings.TrimPrefix(method, "turn/")
			code, text, quota := classifyCodexErrorParams(params)
			if code != "" {
				out.FailureCode = code
			}
			if text != "" {
				out.FailureMessage = text
			}
			out.ProviderQuota = out.ProviderQuota || quota
			return out, nil
		case "turn/completed":
			if id := notificationTurnID(params); id != "" && turnID != "" && id != turnID {
				continue
			}
			turnMap, _ := params["turn"].(map[string]any)
			status, _ := turnMap["status"].(string)
			if status == "failed" {
				out.TerminalClass = "failed"
				code, text, quota := classifyCodexErrorParams(turnMap)
				out.FailureCode, out.FailureMessage, out.ProviderQuota = code, text, out.ProviderQuota || quota
			} else if status == "interrupted" || status == "cancelled" {
				out.TerminalClass = "cancelled"
			} else {
				out.TerminalClass = "completed"
			}
			return out, nil
		}
	}
}

func (a *CodexAppConn) refreshDeadline(ctx context.Context, d time.Duration) {
	deadline := a.now().Add(d)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	a.rpc.Deadline = deadline
}

func extractThreadID(res map[string]any) (string, error) {
	thread, _ := res["thread"].(map[string]any)
	id, _ := thread["id"].(string)
	if id == "" {
		return "", &CodexQueueError{Message: "native Codex returned no thread id"}
	}
	return id, nil
}

func notificationTurnID(params map[string]any) string {
	if turnMap, ok := params["turn"].(map[string]any); ok {
		if id, ok := turnMap["id"].(string); ok {
			return id
		}
	}
	if id, ok := params["turnId"].(string); ok {
		return id
	}
	return ""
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
