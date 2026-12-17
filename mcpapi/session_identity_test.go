package mcpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/localapi"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestHarnessSessionIdentityAcrossTools(t *testing.T) {
	const claudeID, sessionID, malformedID = "native-claude", "native-session", "bad session"
	claude := fixtureAgent(1, uuid.NewString(), uuid.NewString(), claudeID, true, false)
	current := fixtureAgent(2, selfAgent, selfExecution, sessionID, true, false)
	second := fixtureAgent(3, peerAgent, peerExecution, "native-second", true, false)
	// A registered conversation can contain spaces. The metadata and environment
	// sources must still refuse the same string.
	registeredWithSpace := fixtureAgent(4, uuid.NewString(), uuid.NewString(), malformedID, true, false)
	agents := []core.AgentInstance{claude, current, second, registeredWithSpace}
	for _, harness := range []string{"claude", "muse", "codex", "opencode", "agy", "hermes"} {
		t.Run(harness, func(t *testing.T) {
			for _, scenario := range []struct {
				name string
				id   string
			}{
				{"valid", sessionID}, {"missing", ""}, {"malformed", malformedID},
			} {
				t.Run(scenario.name, func(t *testing.T) {
					t.Setenv("CLAUDE_CODE_SESSION_ID", claudeID)
					t.Setenv("MUSE_SESSION_ID", sessionID)
					config := Config{ClientHarness: harness, Messaging: true, AvailableTokens: 32000,
						Scope: core.Scope{Repo: "repo", TaskID: "task", RunID: "run"}}
					meta := mcp.Meta{"threadId": claudeID, "ai.opencode/sessionID": claudeID}
					switch harness {
					case "claude":
						t.Setenv("CLAUDE_CODE_SESSION_ID", scenario.id)
					case "muse":
						t.Setenv("MUSE_SESSION_ID", scenario.id)
					case "codex", "opencode":
						key := "threadId"
						if harness == "opencode" {
							key = "ai.opencode/sessionID"
						}
						delete(meta, key)
						if scenario.id != "" {
							meta[key] = scenario.id
						}
					case "hermes":
						config.NativeSessionID = scenario.id
						meta["threadId"], meta["ai.opencode/sessionID"] = scenario.id, scenario.id
					}

					root := t.TempDir()
					proc := HostProcess{PID: 2001, Start: 500, Boot: "test-boot"}
					if harness == "agy" {
						config.HostAncestors = func() ([]HostProcess, error) { return []HostProcess{proc}, nil }
						if scenario.id == sessionID {
							writeCoordinationState(t, root, "binding", registeredWithSpace.NativeSessionID, registeredWithSpace.AgentID, registeredWithSpace.ExecutionID, proc, nil)
						} else if scenario.id != "" {
							writeCoordinationState(t, root, "binding", "", registeredWithSpace.AgentID, registeredWithSpace.ExecutionID, proc, nil)
						}
					}
					if harness == "hermes" {
						config.CoordinationStateRoot = root
						config.HostAncestors = func() ([]HostProcess, error) { return []HostProcess{proc}, nil }
						writeCoordinationState(t, root, "binding", current.NativeSessionID, current.AgentID, current.ExecutionID, proc, nil)
					}
					config.ConfigureSessionIdentity(func() string { return root })
					api := &fakeAPI{t: t, handler: func(call fakeCall) (any, *core.Error) {
						switch call.Operation {
						case "agent-directory":
							return fixtureDirectory(agents, call.Body), nil
						case "create":
							return core.Record{RecordID: sourceRecord, Version: 1}, nil
						case "index":
							return core.IndexResult{Package: core.Package{Semantic: core.SemanticPackage{Schema: "cairn.semantic/19", Scope: config.Scope}}}, nil
						case "session-inbox-pending":
							return core.SessionInboxPending{}, nil
						default:
							t.Errorf("unexpected API operation %s", call.Operation)
							return nil, &core.Error{Code: "INVALID_REQUEST", Message: "unexpected operation"}
						}
					}}
					client := serveAPI(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						if r.URL.Path == "/v1/version" {
							if err := json.NewEncoder(w).Encode(map[string]any{"schema": "cairn.response/1", "ok": true, "status": "OK",
								"data": map[string]any{"schema": "cairn.build/1", "go_version": "go1.25.0"}}); err != nil {
								t.Error(err)
							}
							return
						}
						api.ServeHTTP(w, r)
					}))
					server, err := NewServer(client, config)
					if err != nil {
						t.Fatal(err)
					}
					f := &messagingFixture{api: api, session: connect(t, context.Background(), server)}
					var want core.AgentInstance
					if scenario.id == sessionID && harness != "hermes" {
						want = current
						if harness == "agy" {
							want = registeredWithSpace
						}
					}
					check := func(meta mcp.Meta, want core.AgentInstance) {
						t.Helper()
						var writer string
						if want.NativeSessionID != "" {
							binding := core.MemoryWriter{NativeSessionID: want.NativeSessionID}
							if harness == "agy" {
								binding = core.MemoryWriter{AgentID: want.AgentID, ExecutionID: want.ExecutionID}
							}
							writer = localapi.EncodeWriter(binding)
						}
						assertCall := func(name, operation string, args any, refusal string) {
							t.Helper()
							_, got := f.call(t, meta, name, args)
							if (refusal == "" && got != "") || (refusal != "" && !strings.Contains(got, refusal)) {
								t.Fatalf("%s refusal %q, want %q", name, got, refusal)
							}
							count := 0
							for _, call := range api.taken() {
								if call.Operation == operation {
									count++
									if call.Writer != writer {
										t.Fatalf("%s writer %q, want %q", operation, call.Writer, writer)
									}
								}
							}
							if (refusal == "" && count != 1) || (refusal != "" && count != 0) {
								t.Fatalf("%s made %d %s calls (refusal %q)", name, count, operation, got)
							}
						}
						searchRefusal := ""
						if harness == "codex" && writer == "" {
							searchRefusal = "requires tool-call _meta.threadId"
						}
						assertCall("cairn_search", "index", searchArgs{Query: "identity"}, searchRefusal)
						assertCall("cairn_remember", "create", rememberArgs{RequestID: uuid.NewString(), Body: "A selected note."}, "")
						result, refusal := f.call(t, meta, "cairn_agents", agentsArgs{Agent: "self"})
						if want.AgentID == "" {
							if !strings.Contains(refusal, "IDENTITY_UNKNOWN") || !strings.Contains(refusal, "agent_id and execution_id") {
								t.Fatalf("self refusal: %q", refusal)
							}
							return
						}
						if refusal != "" {
							t.Fatal(refusal)
						}
						found := result["agents"].([]any)[0].(map[string]any)
						if found["agent_id"] != want.AgentID || found["execution_id"] != want.ExecutionID {
							t.Fatalf("self resolved %+v, want %s / %s", found, want.AgentID, want.ExecutionID)
						}
					}
					check(meta, want)
					if harness == "opencode" && scenario.name == "valid" {
						meta["ai.opencode/sessionID"] = second.NativeSessionID
						check(meta, second)
						meta["ai.opencode/sessionID"] = current.NativeSessionID
						check(meta, current)
					}
					if harness == "hermes" {
						f.ok(t, "cairn_inbox", map[string]any{"peek": true, "agent_id": selfAgent, "execution_id": selfExecution})
					}
				})
			}
		})
	}
}
