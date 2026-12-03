package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/localapi"
	"github.com/halbritt/cairn/mcpapi"
)

// Only fields needed to identify the host callback and cross-check a quota
// marker are decoded. No provider message or transcript text leaves the hook.
type claudeFailureEvent struct {
	Event      string `json:"hook_event_name"`
	Session    string `json:"session_id"`
	AgentID    string `json:"agent_id"`
	Error      string `json:"error"`
	Transcript string `json:"transcript_path"`
	PromptID   string `json:"prompt_id"`
}

func (e claudeFailureEvent) kind() string {
	switch e.Error {
	case "authentication_failed", "oauth_org_not_allowed", "verification_required", "account_on_hold":
		return "authentication"
	case "billing_error":
		return "billing"
	case "rate_limit":
		return "rate_limit"
	default:
		return ""
	}
}

// Claude reports both transient rate limits and subscription exhaustion as
// StopFailure.error=rate_limit. Its matching assistant API-error record carries
// the structured usage_limit_reached discriminator for exhausted subscriptions.
func (e claudeFailureEvent) exhaustedSubscription() bool {
	if _, err := uuid.Parse(e.PromptID); e.Error != "rate_limit" || err != nil {
		return false
	}
	home := os.Getenv("CLAUDE_CONFIG_DIR")
	if home == "" {
		user, err := os.UserHomeDir()
		if err != nil {
			return false
		}
		home = filepath.Join(user, ".claude")
	}
	projects := filepath.Join(home, "projects")
	rel, err := filepath.Rel(projects, e.Transcript)
	if err != nil || !filepath.IsLocal(rel) || filepath.Base(rel) != e.Session+".jsonl" || strings.Count(rel, string(os.PathSeparator)) != 1 {
		return false
	}
	root, err := os.OpenRoot(projects)
	if err != nil {
		return false
	}
	defer root.Close()
	file, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return false
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	const limit = 64 * 1024
	offset := max(int64(0), info.Size()-limit)
	raw, err := io.ReadAll(io.NewSectionReader(file, offset, limit))
	if err != nil {
		return false
	}
	if offset != 0 {
		_, raw, _ = bytes.Cut(raw, []byte{'\n'})
	}
	lines := bytes.Split(bytes.TrimSpace(raw), []byte{'\n'})
	parent := ""
	for i := len(lines) - 1; i >= 0; i-- {
		var row struct {
			Type            string `json:"type"`
			Session         string `json:"sessionId"`
			UUID            string `json:"uuid"`
			Parent          string `json:"parentUuid"`
			PromptID        string `json:"promptId"`
			Sidechain       bool   `json:"isSidechain"`
			APIErrorMessage bool   `json:"isApiErrorMessage"`
			APIError        string `json:"apiError"`
			Error           string `json:"error"`
		}
		if json.Unmarshal(lines[i], &row) != nil {
			return false
		}
		if row.Sidechain || row.Session != e.Session {
			continue
		}
		if parent == "" {
			if row.Type != "assistant" && row.Type != "user" {
				continue
			}
			if row.Type != "assistant" || !row.APIErrorMessage || row.Error != "rate_limit" || row.APIError != "usage_limit_reached" {
				return false
			}
		} else {
			if row.UUID != parent {
				continue
			}
			if row.Type == "user" && row.PromptID != "" {
				return row.PromptID == e.PromptID
			}
		}
		if row.Parent == "" {
			return false
		}
		parent = row.Parent
	}
	return false
}

func claudeDocumentarianStopFailure(ctx context.Context, client *localapi.Client, session *core.AgentSessionRef, _, _ string, args []string, input io.Reader) (any, error) {
	if session != nil {
		return nil, invalid("native callback resolves its own host execution")
	}
	flags := flag.NewFlagSet("claude-documentarian-stop-failure", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	repo := flags.String("repo", "", "Cairn collection")
	campaign := flags.String("campaign", "", "campaign")
	root := flags.String("coordination-state-root", "", "native coordination state root")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 || *repo == "" || *campaign == "" {
		return nil, invalid("a collection and campaign are required")
	}
	if *root == "" {
		*root = defaultCoordinationStateRoot()
	}
	const limit = 1024 * 1024
	data, err := io.ReadAll(io.LimitReader(input, limit+1))
	var e claudeFailureEvent
	if err != nil || len(data) > limit || json.Unmarshal(data, &e) != nil || e.Event != "StopFailure" {
		return nil, invalid("invalid or oversized Claude StopFailure")
	}
	id, err := uuid.Parse(e.Session)
	if err != nil || id.String() != e.Session {
		return nil, invalid("invalid Claude callback session")
	}
	kind := e.kind()
	if kind == "" || e.AgentID != "" {
		return struct{}{}, nil
	}
	ref, err := mcpapi.ResolveClaudeHookSession(ctx, client, *root, *repo, e.Session)
	if err != nil {
		return nil, err
	}
	if e.exhaustedSubscription() {
		kind = "quota"
	}
	req := core.DocumentarianProviderFailureRequest{RequestID: uuid.NewString(), Repo: *repo, Campaign: *campaign, Kind: kind}
	var result core.DocumentarianFailure
	err = client.ForAgentSession(ref).Call(ctx, "documentarian-provider-failure", req, &result)
	return result, err
}
