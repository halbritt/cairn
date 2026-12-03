package main

import (
	"context"
	"encoding/json"
	"flag"
	"strings"

	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/internal/jsontext"
	"github.com/halbritt/cairn/localapi"
)

type ledgerConnectionFlags struct {
	token, profile, socket, repo, collection, sessionFlag, agentID, executionID *string
	operatorMode                                                                *bool
}

func registerLedgerConnectionFlags(f *flag.FlagSet) ledgerConnectionFlags {
	return ledgerConnectionFlags{
		token:        f.String("token-file", "", "API token file"),
		profile:      f.String("profile", "", "provisioned event profile name"),
		socket:       f.String("socket", "", "API socket"),
		operatorMode: f.Bool("operator", false, "run directly against the local operator database"),
		repo:         f.String("repo", "", "collection repository, defaults to profile"),
		collection:   f.String("collection", "", "alias for --repo"),
		sessionFlag:  f.String("session", "", "registered AGENT_UUID:EXECUTION_UUID"),
		agentID:      f.String("agent-id", "", "registered agent UUID"),
		executionID:  f.String("execution-id", "", "registered execution UUID"),
	}
}

func isLedgerConnectionFlag(name string) bool {
	switch name {
	case "token-file", "profile", "socket", "operator", "repo", "collection", "session", "agent-id", "execution-id":
		return true
	default:
		return false
	}
}

func (c ledgerConnectionFlags) operation(ctx context.Context, command string, provided map[string]bool, client *localapi.Client, callerSession *core.AgentSessionRef) (string, func(string, any) (any, error), error) {
	if provided["repo"] && provided["collection"] && *c.repo != *c.collection {
		return "", nil, invalid("conflicting --repo and --collection values")
	}
	scopeRepo := *c.repo
	if scopeRepo == "" {
		scopeRepo = *c.collection
	}
	if client != nil && (provided["token-file"] || provided["profile"] || provided["socket"] || provided["operator"]) {
		return "", nil, invalid("agent connection flags must precede " + command)
	}
	if provided["token-file"] && *c.token == "" {
		return "", nil, invalid("empty token file path")
	}
	if provided["socket"] && *c.socket == "" {
		return "", nil, invalid("empty socket path")
	}
	if *c.operatorMode && (provided["token-file"] || provided["profile"] || provided["socket"] || provided["session"] || provided["agent-id"] || provided["execution-id"] || callerSession != nil) {
		return "", nil, invalid("--operator cannot combine with API connection or session flags")
	}
	if provided["profile"] && *c.profile == "" {
		return "", nil, invalid("empty profile name")
	}
	if *c.profile != "" {
		var err error
		*c.token, err = agentProfileToken(*c.profile, *c.token)
		if err != nil {
			return "", nil, err
		}
	}
	if provided["session"] && (provided["agent-id"] || provided["execution-id"]) {
		return "", nil, invalid("cannot combine --session with --agent-id or --execution-id")
	}
	if *c.sessionFlag != "" {
		parts := strings.SplitN(*c.sessionFlag, ":", 2)
		if len(parts) != 2 {
			return "", nil, invalid("--session must be AGENT_UUID:EXECUTION_UUID")
		}
		*c.agentID, *c.executionID = parts[0], parts[1]
	}
	sessionRef := callerSession
	if provided["session"] || provided["agent-id"] || provided["execution-id"] {
		ref := core.AgentSessionRef{AgentID: *c.agentID, ExecutionID: *c.executionID}
		if err := ref.Validate(); err != nil {
			return "", nil, err
		}
		if callerSession != nil && ref != *callerSession {
			return "", nil, invalid("conflicting agent session flags")
		}
		sessionRef = &ref
	}
	callOp := func(opName string, payload any) (any, error) {
		if err := jsontext.CheckValue(payload); err != nil {
			return nil, invalid(err.Error())
		}
		encoded, mErr := json.Marshal(payload)
		if mErr != nil {
			return nil, mErr
		}
		if *c.operatorMode {
			return run(ctx, []string{opName}, strings.NewReader(string(encoded)))
		}
		if client == nil {
			connArgs := []string{}
			if *c.token != "" {
				connArgs = append(connArgs, "--token-file", *c.token)
			}
			if *c.socket != "" {
				connArgs = append(connArgs, "--socket", *c.socket)
			}
			if sessionRef != nil {
				connArgs = append(connArgs, "--agent-id", sessionRef.AgentID, "--execution-id", sessionRef.ExecutionID)
			}
			return agentRequest(ctx, append(connArgs, opName), strings.NewReader(string(encoded)))
		}
		c := client
		if sessionRef != nil {
			c = c.ForAgentSession(*sessionRef)
		}
		var out json.RawMessage
		if err := c.Call(ctx, opName, payload, &out); err != nil {
			return nil, err
		}
		return out, nil
	}
	return scopeRepo, callOp, nil
}
