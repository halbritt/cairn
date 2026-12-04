package mcpapi

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/halbritt/cairn/core"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type eventRoundTrip func(*http.Request) (*http.Response, error)

func (rt eventRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return rt(r) }

func TestInboxEventSubscriptionLifecycle(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "subs")
	ref := core.AgentSessionRef{AgentID: selfAgent, ExecutionID: selfExecution}
	s := &eventSubscriptions{dir: dir, repo: "repo", self: func(context.Context) (core.AgentSessionRef, error) { return ref, nil }}
	s.authorize = func(context.Context, core.AgentSessionRef) error { return nil }
	if err := s.open(); err != nil {
		t.Fatal(err)
	}
	defer func() { s.lock.Close() }()
	key := make([]byte, 32)
	rand.Read(key)
	secret := "whsec_" + base64.StdEncoding.EncodeToString(key)
	p := eventParams{Name: inboxRequestEvent, Arguments: map[string]string{"summary": "Voice enrichment"}}
	p.Delivery.Mode = "webhook"
	p.Delivery.URL = "https://example.openai.com/events"
	p.Delivery.Secret = secret
	var verifications, offers int
	validEcho := false
	s.http = &http.Client{Transport: eventRoundTrip(func(r *http.Request) (*http.Response, error) {
		if r.Method != "POST" || r.URL.String() != p.Delivery.URL || r.Header.Get("X-MCP-Subscription-Id") == "" {
			t.Fatal("callback request")
		}
		raw, _ := io.ReadAll(r.Body)
		id := r.Header.Get("webhook-id")
		stamp := r.Header.Get("webhook-timestamp")
		mac := hmac.New(sha256.New, key)
		fmt.Fprintf(mac, "%s.%s.", id, stamp)
		mac.Write(raw)
		if want := "v1," + base64.StdEncoding.EncodeToString(mac.Sum(nil)); strings.Fields(r.Header.Get("webhook-signature"))[0] != want {
			t.Fatal("incorrect signature")
		}
		var msg map[string]any
		if err := json.Unmarshal(raw, &msg); err != nil {
			t.Fatal(err)
		}
		reply := "{}"
		if msg["type"] == "verification" {
			verifications++
			if validEcho {
				v, _ := json.Marshal(map[string]any{"challenge": msg["challenge"]})
				reply = string(v)
			}
		} else {
			offers++
			if msg["eventId"] != requestEvent || id != requestEvent || msg["name"] != inboxRequestEvent || len(msg["data"].(map[string]any)) != 2 || strings.Contains(string(raw), "private") {
				t.Fatal("unexpected delivered event")
			}
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(reply))}, nil
	})}
	change := func(method string) (string, error) {
		raw, _ := json.Marshal(p)
		res, err := s.change(ctx, method, raw)
		if err != nil {
			return "", err
		}
		id, _ := res.(map[string]any)["id"].(string)
		return id, nil
	}
	if _, err := change("events/subscribe"); err == nil || len(s.subs) != 0 {
		t.Fatal("wrong challenge activated")
	}
	validEcho = true
	id, err := change("events/subscribe")
	if err != nil {
		t.Fatal(err)
	}
	if id2, err := change("events/subscribe"); err != nil || id2 != id || len(s.subs) != 1 || verifications != 2 {
		t.Fatal("idempotency or bounded verification cache failed")
	}
	// Reopen the file as the process would after the tunnel supervisor rotates executions.
	s.lock.Close()
	if err := s.open(); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(filepath.Join(dir, "subscriptions.json")); err != nil || st.Mode().Perm() != 0600 {
		t.Fatal("secret storage permissions")
	}
	ref.ExecutionID = peerExecution
	s.watch = func(_ context.Context, owner core.AgentSessionRef, cursor string) (core.InboxPage, error) {
		if owner != ref {
			t.Fatal("wrong watch identity")
		}
		if cursor == "end" {
			return core.InboxPage{Cursor: cursor}, nil
		}
		e := core.AgentEvent{EventID: requestEvent, CreatedAt: time.Now(), Kind: "request", Summary: "Voice enrichment", Destination: core.EventDestination{Type: "agent", Name: "agent/" + selfAgent}}
		other := e
		other.Summary = "private note"
		old := e
		old.CreatedAt = time.Now().Add(-time.Hour)
		late := e
		past := time.Now().Add(-time.Second)
		late.AdmissionExpiresAt = &past
		foreign := e
		foreign.Destination.Name = "agent/" + peerAgent
		response := e
		response.Kind = "response"
		return core.InboxPage{Cursor: "end", Deliveries: []core.InboxArrival{{Position: 1, State: "pending", Event: other}, {Position: 2, State: "handled", Event: e}, {Position: 3, State: "pending", Event: old}, {Position: 4, State: "pending", Event: foreign}, {Position: 5, State: "pending", Event: late}, {Position: 6, State: "pending", Event: response}, {Position: 10, State: "pending", Event: e}}}, nil
	}
	for range 2 {
		if err := s.step(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	if offers != 1 {
		t.Fatalf("delivery count %d", offers)
	}
	if _, err = change("events/unsubscribe"); err != nil {
		t.Fatal(err)
	}
	if _, err = change("events/unsubscribe"); err != nil {
		t.Fatal(err)
	}
	if err = s.step(ctx, id); err != nil || offers != 1 || len(s.subs) != 0 {
		t.Fatal("unsubscribe failed")
	}
	p.TTL = json.RawMessage("1")
	id, err = change("events/subscribe")
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(3 * time.Millisecond)
	if err = s.step(ctx, id); err != nil || offers != 1 || len(s.subs) != 0 {
		t.Fatal("expired subscription delivered")
	}
}

func TestEventCallbackDestinations(t *testing.T) {
	for _, u := range []string{"http://api.openai.com/x", "https://openai.com.invalid/x", "https://openai.com@other.test", "https://openai.com:8080/x", "https://localhost/x", "https://chatgpt.com/#fragment"} {
		if validCallback(u) {
			t.Errorf("accepted %s", u)
		}
	}
	for _, ip := range []string{"127.0.0.1", "::1", "::ffff:127.0.0.1", "fe80::1", "10.1.2.3", "100.64.0.1", "224.1.1.1", "2001:db8::1", "64:ff9b::7f00:1"} {
		if publicAddress(netip.MustParseAddr(ip)) {
			t.Errorf("accepted %s", ip)
		}
	}
	if !validCallback("https://chatgpt.com/events/cb") || !publicAddress(netip.MustParseAddr("8.8.8.8")) {
		t.Fatal("public callback refused")
	}
}

func TestMCPInboxEventsWireOptIn(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		for _, modernProtocol := range []bool{false, true} {
			t.Run(fmt.Sprintf("enabled=%t/modern=%t", enabled, modernProtocol), func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				api := &fakeAPI{t: t, handler: func(call fakeCall) (any, *core.Error) {
					if call.Operation == "event-metrics" && call.AgentID == selfAgent && call.Execution == selfExecution {
						return map[string]any{}, nil
					}
					if call.Operation != "agent-directory" {
						t.Errorf("unexpected call %s", call.Operation)
						return nil, &core.Error{Code: "INVALID_REQUEST", Message: "unexpected fixture call"}
					}
					return core.AgentDirectoryPage{Agents: []core.AgentInstance{fixtureAgent(1, selfAgent, selfExecution, "connector", true, false)}}, nil
				}}
				client := serveAPI(t, api)
				cfg := Config{Scope: core.Scope{Repo: "repo", TaskID: "task", RunID: "run"}, AvailableTokens: 16000, Messaging: true, NativeSessionID: "connector"}
				if enabled {
					cfg.EventsDir = filepath.Join(t.TempDir(), "private")
				}
				server, err := NewServer(client, cfg)
				if err != nil {
					t.Fatal(err)
				}
				a, b := mcp.NewInMemoryTransports()
				done := make(chan error, 1)
				go func() {
					if enabled {
						done <- RunMessagingEvents(ctx, server, a, client, cfg)
					} else {
						done <- server.Run(ctx, a)
					}
				}()
				conn, err := b.Connect(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { conn.Close(); cancel(); <-done }()
				rpc := func(id int, method string, params string) *jsonrpc.Response {
					t.Helper()
					wire := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":%q,"params":%s}`, id, method, params)
					msg, err := jsonrpc.DecodeMessage([]byte(wire))
					if err != nil {
						t.Fatal(err)
					}
					if err = conn.Write(ctx, msg); err != nil {
						t.Fatal(err)
					}
					answer, err := conn.Read(ctx)
					if err != nil {
						t.Fatal(err)
					}
					return answer.(*jsonrpc.Response)
				}
				if modernProtocol {
					discovered := rpc(4, "server/discover", `{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientInfo":{"name":"test","version":"1"},"io.modelcontextprotocol/clientCapabilities":{}}}`)
					var modern struct{ Capabilities map[string]any }
					if discovered.Error != nil || json.Unmarshal(discovered.Result, &modern) != nil {
						t.Fatalf("server/discover failed: %v", discovered.Error)
					}
					if _, ok := modern.Capabilities["events"]; ok != enabled {
						t.Fatal("modern discovery mismatch")
					}
				} else {
					init := rpc(1, "initialize", `{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"test","version":"1"}}`)
					var result struct{ Capabilities map[string]any }
					if init.Error != nil || json.Unmarshal(init.Result, &result) != nil {
						t.Fatal("initialize failed")
					}
					if _, ok := result.Capabilities["events"]; ok != enabled {
						t.Fatal("discovery mismatch")
					}
					msg, _ := jsonrpc.DecodeMessage([]byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`))
					if err = conn.Write(ctx, msg); err != nil {
						t.Fatal(err)
					}
				}
				list := rpc(2, "events/list", "{}")
				if enabled && (list.Error != nil || !strings.Contains(string(list.Result), inboxRequestEvent)) {
					t.Fatalf("events/list: %v", list.Error)
				}
				if !enabled && list.Error == nil {
					t.Fatal("disabled method succeeded")
				}
			})
		}
	}
}
