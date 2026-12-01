package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/halbritt/cairn/core"
)

const swarmTestToken = "0123456789abcdef0123456789abcdef0123456789abcdef"

type swarmTestServer struct {
	t      *testing.T
	server *swarmServer
	http   *httptest.Server
	client *http.Client
	csrf   string
}

func swarmNoPanes(ctx context.Context) swarmPaneObservation {
	return swarmPaneObservation{ObservedAt: time.Now(), Status: "ok", Panes: map[string]swarmPane{}}
}

func newSwarmTestServer(t *testing.T, store *core.Store, collection string, panes swarmPaneReader) *swarmTestServer {
	t.Helper()
	listener := httptest.NewUnstartedServer(nil)
	port := listener.Listener.Addr().(*net.TCPAddr).Port
	server := newSwarmServer(store, collection, port, swarmTestToken, panes)
	listener.Config.Handler = server
	listener.Start()
	t.Cleanup(listener.Close)
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &swarmTestServer{t: t, server: server, http: listener, client: &http.Client{Jar: jar}}
}

func (s *swarmTestServer) do(method, path string, body any, header map[string]string) (*http.Response, []byte) {
	s.t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			s.t.Fatal(err)
		}
		reader = strings.NewReader(string(raw))
	}
	req, err := http.NewRequest(method, s.http.URL+path, reader)
	if err != nil {
		s.t.Fatal(err)
	}
	for key, value := range header {
		if key == "Host" {
			req.Host = value
		} else if value != "" {
			req.Header.Set(key, value)
		}
	}
	if _, set := header["Origin"]; !set && method != http.MethodGet && method != http.MethodHead {
		// A browser states its origin on every request that can change
		// state. A test leaves it out with an empty "Origin" entry.
		host := req.URL.Host
		if req.Host != "" {
			host = req.Host
		}
		req.Header.Set("Origin", "http://"+host)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		s.t.Fatal(err)
	}
	return resp, raw
}

func (s *swarmTestServer) login() {
	s.t.Helper()
	resp, raw := s.do(http.MethodPost, "/api/auth/login", map[string]string{"token": swarmTestToken}, nil)
	var body struct {
		OK   bool   `json:"ok"`
		CSRF string `json:"csrf_token"`
	}
	if resp.StatusCode != http.StatusOK || json.Unmarshal(raw, &body) != nil || !body.OK || body.CSRF == "" {
		s.t.Fatalf("login: %d %s", resp.StatusCode, raw)
	}
	s.csrf = body.CSRF
}

func swarmErrorCode(raw []byte) string {
	var body struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(raw, &body)
	return body.Code
}

type swarmStreamEvent struct {
	Event string
	ID    string
	Data  string
}

type swarmStreamConn struct {
	Status int
	Body   []byte // of a refused connection
	Events chan swarmStreamEvent
	cancel context.CancelFunc
}

func (c *swarmStreamConn) close() { c.cancel() }

// next returns the next event, or fails the test when none arrives.
func (c *swarmStreamConn) next(t *testing.T) swarmStreamEvent {
	t.Helper()
	select {
	case event, ok := <-c.Events:
		if !ok {
			t.Fatal("the stream ended")
		}
		return event
	case <-time.After(10 * time.Second):
		t.Fatal("no stream event within 10 s")
	}
	return swarmStreamEvent{}
}

// until reads events until one has the wanted name, and returns it with
// everything read before it.
func (c *swarmStreamConn) until(t *testing.T, name string) (swarmStreamEvent, []swarmStreamEvent) {
	t.Helper()
	var before []swarmStreamEvent
	for {
		event := c.next(t)
		if event.Event == name {
			return event, before
		}
		before = append(before, event)
	}
}

func (s *swarmTestServer) testStreamPath(path, lastEventID string, header map[string]string) *swarmStreamConn {
	s.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.http.URL+path, nil)
	if err != nil {
		s.t.Fatal(err)
	}
	if lastEventID != "" {
		req.Header.Set("Last-Event-ID", lastEventID)
	}
	for key, value := range header {
		req.Header.Set(key, value)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		cancel()
		s.t.Fatal(err)
	}
	conn := &swarmStreamConn{Status: resp.StatusCode, Events: make(chan swarmStreamEvent, 4096), cancel: cancel}
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		conn.Body, _ = io.ReadAll(resp.Body)
		resp.Body.Close()
		close(conn.Events)
		return conn
	}
	go func() {
		defer resp.Body.Close()
		defer close(conn.Events)
		scanner := bufio.NewScanner(resp.Body)
		scanner.Buffer(make([]byte, 0, 1<<20), 16<<20)
		var event swarmStreamEvent
		for scanner.Scan() {
			line := scanner.Text()
			switch {
			case line == "":
				if event.Event != "" || event.Data != "" {
					conn.Events <- event
				}
				event = swarmStreamEvent{}
			case strings.HasPrefix(line, "event: "):
				event.Event = line[len("event: "):]
			case strings.HasPrefix(line, "id: "):
				event.ID = line[len("id: "):]
			case strings.HasPrefix(line, "data: "):
				event.Data = line[len("data: "):]
			}
		}
	}()
	s.t.Cleanup(cancel)
	return conn
}

func TestSwarmServerAccessChecks(t *testing.T) {
	s := newSwarmTestServer(t, nil, "fixture", swarmNoPanes)
	s.server.plant.read = func(context.Context, string) (core.PlantFacts, error) {
		return core.PlantFacts{ObservedAt: time.Now()}, nil
	}
	port := strconv.Itoa(s.server.port)
	own := "http://127.0.0.1:" + port

	// Host and Origin: only this loopback listener and this page's origin.
	for name, header := range map[string]map[string]string{
		"foreign host":                       {"Host": "example.com:" + port},
		"other port":                         {"Host": "127.0.0.1:1"},
		"no port":                            {"Host": "127.0.0.1"},
		"rebinding host":                     {"Host": "127.0.0.1." + port + ".example.com:" + port},
		"foreign origin":                     {"Origin": "http://example.com:" + port},
		"https origin":                       {"Origin": "https://127.0.0.1:" + port},
		"other loopback port":                {"Origin": "http://127.0.0.1:1"},
		"origin without port":                {"Origin": "http://127.0.0.1"},
		"null origin":                        {"Origin": "null"},
		"localhost other port":               {"Origin": "http://localhost:1"},
		"origin under another loopback name": {"Origin": "http://localhost:" + port},
	} {
		if resp, raw := s.do(http.MethodGet, "/api/auth/session", nil, header); resp.StatusCode != http.StatusForbidden {
			t.Fatalf("%s: %d %s", name, resp.StatusCode, raw)
		}
		if resp, _ := s.do(http.MethodGet, "/", nil, header); resp.StatusCode != http.StatusForbidden {
			t.Fatalf("%s reached the page: %d", name, resp.StatusCode)
		}
	}
	for name, header := range map[string]map[string]string{
		"plain":          nil,
		"localhost host": {"Host": "localhost:" + port},
		"own origin":     {"Origin": own},
		"localhost pair": {"Host": "localhost:" + port, "Origin": "http://localhost:" + port},
		"same-origin":    {"Sec-Fetch-Site": "same-origin"},
	} {
		if resp, raw := s.do(http.MethodGet, "/api/auth/session", nil, header); resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"authenticated":false`) {
			t.Fatalf("%s: %d %s", name, resp.StatusCode, raw)
		}
	}
	// Another page of this machine is same-site, not same-origin.
	for _, site := range []string{"same-site", "cross-site", "none"} {
		if resp, raw := s.do(http.MethodGet, "/api/auth/session", nil, map[string]string{"Sec-Fetch-Site": site}); resp.StatusCode != http.StatusForbidden || swarmErrorCode(raw) != "AUTHORITY_DENIED" {
			t.Fatalf("Sec-Fetch-Site %s: %d %s", site, resp.StatusCode, raw)
		}
	}

	// The page itself, with headers that keep it out of a frame.
	resp, raw := s.do(http.MethodGet, "/", nil, map[string]string{"Sec-Fetch-Site": "none"})
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), "<title>") || resp.Header.Get("X-Frame-Options") != "DENY" || !strings.Contains(resp.Header.Get("Content-Security-Policy"), "default-src 'self'") || resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("page: %d %v", resp.StatusCode, resp.Header)
	}
	for _, asset := range []string{"/plant.js", "/plant.css"} {
		if resp, raw := s.do(http.MethodGet, asset, nil, nil); resp.StatusCode != http.StatusOK || len(raw) == 0 {
			t.Fatalf("%s: %d", asset, resp.StatusCode)
		}
	}
	if resp, _ := s.do(http.MethodGet, "/nothing", nil, nil); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown path: %d", resp.StatusCode)
	}

	// Nothing but sign-in answers without a session.
	for _, path := range []string{"/api/swarm/plant", "/api/swarm/line?id=campaign:alpha", "/api/swarm/stream", "/api/swarm/capacity", "/api/swarm/needs/detail", "/api/swarm/station/action/send?id=agent-1", "/api/auth/logout"} {
		if resp, raw := s.do(http.MethodGet, path, nil, nil); resp.StatusCode != http.StatusUnauthorized || swarmErrorCode(raw) != "UNAUTHENTICATED" {
			t.Fatalf("%s without a session: %d %s", path, resp.StatusCode, raw)
		}
	}

	// Sign-in: the token, exactly.
	for name, body := range map[string]any{
		"wrong token":    map[string]string{"token": swarmTestToken[:len(swarmTestToken)-1] + "0"},
		"prefix":         map[string]string{"token": swarmTestToken[:10]},
		"empty":          map[string]string{"token": ""},
		"token as array": map[string]any{"token": []string{swarmTestToken}},
	} {
		resp, raw := s.do(http.MethodPost, "/api/auth/login", body, nil)
		if resp.StatusCode != http.StatusUnauthorized && resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s: %d %s", name, resp.StatusCode, raw)
		}
		if len(resp.Cookies()) != 0 {
			t.Fatalf("%s set a cookie", name)
		}
	}
	if resp, raw := s.do(http.MethodPost, "/api/auth/login", map[string]string{"token": swarmTestToken, "extra": "x"}, nil); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("unknown login field: %d %s", resp.StatusCode, raw)
	}
	if resp, _ := s.do(http.MethodGet, "/api/auth/login", nil, nil); resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET login: %d", resp.StatusCode)
	}
	resp, raw = s.do(http.MethodPost, "/api/auth/login", map[string]string{"token": swarmTestToken}, nil)
	if resp.StatusCode != http.StatusOK || len(resp.Cookies()) != 1 {
		t.Fatalf("login: %d %s", resp.StatusCode, raw)
	}
	cookie := resp.Cookies()[0]
	if cookie.Name != "cairn_swarm_"+port || !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.Path != "/" || len(cookie.Value) != 48 {
		t.Fatalf("session cookie: %+v", cookie)
	}
	var login struct {
		CSRF string `json:"csrf_token"`
	}
	if err := json.Unmarshal(raw, &login); err != nil || len(login.CSRF) != 32 {
		t.Fatalf("csrf token: %s", raw)
	}
	if resp, raw := s.do(http.MethodGet, "/api/auth/session", nil, nil); !strings.Contains(string(raw), `"authenticated":true`) || !strings.Contains(string(raw), login.CSRF) || !strings.Contains(string(raw), `"collection":"fixture"`) {
		t.Fatalf("session: %d %s", resp.StatusCode, raw)
	}
	if resp, raw := s.do(http.MethodGet, "/api/swarm/plant", nil, nil); resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), "census") {
		t.Fatalf("landing with a session: %d %s", resp.StatusCode, raw)
	}

	// A cookie of the view on another port is not this view's session.
	bare := &http.Client{}
	request, _ := http.NewRequest(http.MethodGet, s.http.URL+"/api/swarm/plant", nil)
	request.AddCookie(&http.Cookie{Name: "cairn_swarm_" + strconv.Itoa(s.server.port+1), Value: cookie.Value})
	if other, err := bare.Do(request); err != nil || other.StatusCode != http.StatusUnauthorized {
		t.Fatalf("cookie named for another port: %v %v", other, err)
	}

	// The same token can sign in more than one browser.
	second := newSwarmTestServer(t, nil, "fixture", swarmNoPanes)
	second.login()
	second.login()

	// A request that changes state needs the session's CSRF token.
	for name, header := range map[string]map[string]string{
		"no token":    nil,
		"wrong token": {"X-CSRF-Token": strings.Repeat("0", 32)},
		"other form":  {"X-CSRF-Token": strings.ToUpper(login.CSRF)},
	} {
		if resp, raw := s.do(http.MethodPost, "/api/auth/logout", nil, header); resp.StatusCode != http.StatusForbidden || swarmErrorCode(raw) != "AUTHORITY_DENIED" {
			t.Fatalf("%s: %d %s", name, resp.StatusCode, raw)
		}
		if resp, raw := s.do(http.MethodPost, "/api/swarm/station/action/send?id=agent-1", map[string]string{}, header); resp.StatusCode != http.StatusForbidden {
			t.Fatalf("action with %s: %d %s", name, resp.StatusCode, raw)
		}
	}
	// A request that changes state states the page's origin. Without one it
	// is refused whatever else it carries.
	for _, path := range []string{"/api/auth/logout", "/api/swarm/station/action/send?id=agent-1", "/api/swarm/needs/acknowledge", "/api/swarm/station/action/cancel-delivery?id=agent-1", "/api/swarm/station/action/cancel-wait?id=agent-1"} {
		if resp, raw := s.do(http.MethodPost, path, map[string]string{}, map[string]string{"X-CSRF-Token": login.CSRF, "Origin": ""}); resp.StatusCode != http.StatusForbidden {
			t.Fatalf("POST %s without an Origin: %d %s", path, resp.StatusCode, raw)
		}
	}
	if resp, raw := s.do(http.MethodPost, "/api/auth/login", map[string]string{"token": swarmTestToken}, map[string]string{"Origin": ""}); resp.StatusCode != http.StatusForbidden || len(resp.Cookies()) != 0 {
		t.Fatalf("sign-in without an Origin: %d %s", resp.StatusCode, raw)
	}
	if resp, raw := s.do(http.MethodPost, "/api/auth/logout", nil, map[string]string{"X-CSRF-Token": login.CSRF, "Origin": "http://localhost:" + port}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("POST from another spelling of this listener: %d %s", resp.StatusCode, raw)
	}
	if resp, raw := s.do(http.MethodGet, "/api/swarm/plant", nil, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("a refused request ended the session: %d %s", resp.StatusCode, raw)
	}

	// A session ends at logout and at its lifetime.
	if resp, raw := s.do(http.MethodPost, "/api/auth/logout", nil, map[string]string{"X-CSRF-Token": login.CSRF}); resp.StatusCode != http.StatusOK {
		t.Fatalf("logout: %d %s", resp.StatusCode, raw)
	}
	if resp, _ := s.do(http.MethodGet, "/api/swarm/plant", nil, nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("after logout: %d", resp.StatusCode)
	}
	s.login()
	later := time.Now().Add(swarmSessionLifetime + time.Minute)
	s.server.now = func() time.Time { return later }
	if resp, _ := s.do(http.MethodGet, "/api/swarm/plant", nil, nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("after the session lifetime: %d", resp.StatusCode)
	}
	s.server.now = time.Now

	// The number of sessions is bounded; the oldest goes first.
	for i := 0; i < swarmSessionLimit+5; i++ {
		s.login()
	}
	s.server.mu.Lock()
	sessions := len(s.server.sessions)
	s.server.mu.Unlock()
	if sessions > swarmSessionLimit {
		t.Fatalf("%d sessions kept; the limit is %d", sessions, swarmSessionLimit)
	}
}

// swarmEndingBody is a request body that ends the session as it arrives.
type swarmEndingBody struct {
	end  func()
	data *strings.Reader
}

func (b *swarmEndingBody) Read(p []byte) (int, error) {
	if b.end != nil {
		b.end()
		b.end = nil
	}
	return b.data.Read(p)
}

func (b *swarmEndingBody) Close() error { return nil }

// A request that changes state is acted on only for a session that still
// stands once the whole request has arrived. The router admits the request,
// the session ends while the body is on its way, and nothing is done: the
// test server has no store, so reaching an action would fail the test.
func TestSwarmRequestIsRefusedWhenItsSessionEndsWhileTheBodyArrives(t *testing.T) {
	s := newSwarmTestServer(t, nil, "fixture", swarmNoPanes)
	port := strconv.Itoa(s.server.port)
	body := `{"campaign":"alpha","request_id":"7b1c1e0e-5a53-4b53-9d0e-3c2f1a6f0a11","to":"agent/x","kind":"request","summary":"s","body":"b","delivery_id":"d","wait_id":"w","reason":"long enough"}`
	for _, path := range []string{"/api/swarm/station/action/send?id=agent-1", "/api/swarm/needs/acknowledge", "/api/swarm/station/action/cancel-delivery?id=agent-1", "/api/swarm/station/action/cancel-wait?id=agent-1"} {
		for name, end := range map[string]func(id string){
			"logout": func(id string) {
				s.server.mu.Lock()
				s.server.endSessionLocked(id)
				s.server.mu.Unlock()
			},
			"lifetime": func(id string) {
				s.server.mu.Lock()
				session := s.server.sessions[id]
				session.expires = time.Now().Add(-time.Second)
				s.server.sessions[id] = session
				s.server.mu.Unlock()
			},
		} {
			id, csrf, err := s.server.issueSession()
			if err != nil {
				t.Fatal(err)
			}
			request := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:"+port+path, nil)
			request.Body = &swarmEndingBody{end: func() { end(id) }, data: strings.NewReader(body)}
			request.Header.Set("Origin", "http://127.0.0.1:"+port)
			request.Header.Set("X-CSRF-Token", csrf)
			request.AddCookie(&http.Cookie{Name: "cairn_swarm_" + port, Value: id})
			recorder := httptest.NewRecorder()
			s.server.ServeHTTP(recorder, request)
			if recorder.Code != http.StatusUnauthorized || swarmErrorCode(recorder.Body.Bytes()) != "UNAUTHENTICATED" {
				t.Fatalf("%s, session ended by %s while the body arrived: %d %s", path, name, recorder.Code, recorder.Body)
			}
		}
	}
	// The same request with a session that stands reaches its route (and is
	// refused there, since this request is not a valid action).
	id, csrf, err := s.server.issueSession()
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:"+port+"/api/swarm/unknown", strings.NewReader(body))
	request.Header.Set("Origin", "http://127.0.0.1:"+port)
	request.Header.Set("X-CSRF-Token", csrf)
	request.AddCookie(&http.Cookie{Name: "cairn_swarm_" + port, Value: id})
	recorder := httptest.NewRecorder()
	s.server.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("a standing session did not reach the router: %d %s", recorder.Code, recorder.Body)
	}
	// A body over the limit is refused before it is acted on.
	request = httptest.NewRequest(http.MethodPost, "http://127.0.0.1:"+port+"/api/swarm/station/action/send?id=agent-1", strings.NewReader(`{"body":"`+strings.Repeat("x", swarmBodyLimit)+`"}`))
	request.Header.Set("Origin", "http://127.0.0.1:"+port)
	request.Header.Set("X-CSRF-Token", csrf)
	request.AddCookie(&http.Cookie{Name: "cairn_swarm_" + port, Value: id})
	recorder = httptest.NewRecorder()
	s.server.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusBadRequest || swarmErrorCode(recorder.Body.Bytes()) != "INVALID_REQUEST" {
		t.Fatalf("oversized body: %d %s", recorder.Code, recorder.Body)
	}
}

// A commit and the end of its session exclude each other: a commit that was
// admitted finishes before the end is reported, and none is admitted after.
func TestSwarmCommitAdmissionExcludesTheEndOfTheSession(t *testing.T) {
	s := newSwarmTestServer(t, nil, "fixture", swarmNoPanes)
	open := func(t *testing.T) (string, *swarmSessionCommits) {
		t.Helper()
		id, _, err := s.server.issueSession()
		if err != nil {
			t.Fatal(err)
		}
		s.server.mu.Lock()
		commits := s.server.sessions[id].commits
		s.server.mu.Unlock()
		return id, commits
	}
	signOut := func(id string) {
		s.server.mu.Lock()
		session := s.server.sessions[id]
		s.server.mu.Unlock()
		s.server.signOut(id, session)
	}
	t.Run("an admitted commit holds the sign-out until it is released", func(t *testing.T) {
		// Through the real sign-out route: its answer is the report.
		browser := newSwarmTestServer(t, nil, "fixture", swarmNoPanes)
		browser.login()
		s := browser
		var id string
		var commits *swarmSessionCommits
		s.server.mu.Lock()
		for key, session := range s.server.sessions {
			id, commits = key, session.commits
		}
		s.server.mu.Unlock()
		release, err := s.server.admitCommit(id, commits)
		if err != nil {
			t.Fatal(err)
		}
		second, err := s.server.admitCommit(id, commits)
		if err != nil {
			t.Fatal(err)
		}
		signedOut := make(chan struct{})
		go func() {
			defer close(signedOut)
			if resp, raw := s.do(http.MethodPost, "/api/auth/logout", nil, map[string]string{"X-CSRF-Token": s.csrf}); resp.StatusCode != http.StatusOK {
				t.Errorf("logout: %d %s", resp.StatusCode, raw)
			}
		}()
		// The end is marked at once, so nothing new is admitted, but it is
		// not reported while a commit is in flight.
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
			early, err := s.server.admitCommit(id, commits)
			if errors.Is(err, errSwarmSessionEnded) {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			// Admitted before the sign-out began; it ends at once.
			early()
			if time.Now().After(deadline) {
				t.Fatal("a commit was still admitted after the sign-out began")
			}
		}
		release()
		select {
		case <-signedOut:
			t.Fatal("the sign-out was reported while a commit was in flight")
		case <-time.After(100 * time.Millisecond):
		}
		second()
		select {
		case <-signedOut:
		case <-time.After(5 * time.Second):
			t.Fatal("the sign-out never returned after the commits were released")
		}
		if _, err := s.server.admitCommit(id, commits); !errors.Is(err, errSwarmSessionEnded) {
			t.Fatalf("a commit was admitted after the sign-out: %v", err)
		}
	})
	t.Run("a second sign-out waits as well, although the first already removed the session", func(t *testing.T) {
		id, commits := open(t)
		s.server.mu.Lock()
		session := s.server.sessions[id]
		s.server.mu.Unlock()
		release, err := s.server.admitCommit(id, commits)
		if err != nil {
			t.Fatal(err)
		}
		// Another request, a sign-out or an eviction, has removed the entry
		// and is still waiting for the commit. This request was admitted
		// with the same session before that.
		s.server.mu.Lock()
		s.server.endSessionLocked(id)
		s.server.mu.Unlock()
		signedOut := make(chan struct{})
		go func() {
			s.server.signOut(id, session)
			close(signedOut)
		}()
		select {
		case <-signedOut:
			t.Fatal("the second sign-out was reported while a commit of the session was in flight")
		case <-time.After(100 * time.Millisecond):
		}
		release()
		select {
		case <-signedOut:
		case <-time.After(5 * time.Second):
			t.Fatal("the second sign-out never returned")
		}
	})
	t.Run("no commit is admitted after the sign-out", func(t *testing.T) {
		id, commits := open(t)
		signOut(id)
		if _, err := s.server.admitCommit(id, commits); !errors.Is(err, errSwarmSessionEnded) {
			t.Fatalf("admitted after the sign-out: %v", err)
		}
	})
	t.Run("no commit is admitted past the lifetime", func(t *testing.T) {
		id, commits := open(t)
		s.server.mu.Lock()
		session := s.server.sessions[id]
		session.expires = time.Now().Add(-time.Second)
		s.server.sessions[id] = session
		s.server.mu.Unlock()
		if _, err := s.server.admitCommit(id, commits); !errors.Is(err, errSwarmSessionEnded) {
			t.Fatalf("admitted past the lifetime: %v", err)
		}
	})
	t.Run("a session pushed out by the session limit has ended when the sign-in returns", func(t *testing.T) {
		fresh := newSwarmTestServer(t, nil, "fixture", swarmNoPanes)
		id, _, err := fresh.server.issueSession()
		if err != nil {
			t.Fatal(err)
		}
		fresh.server.mu.Lock()
		commits := fresh.server.sessions[id].commits
		fresh.server.mu.Unlock()
		release, err := fresh.server.admitCommit(id, commits)
		if err != nil {
			t.Fatal(err)
		}
		filled := make(chan struct{})
		go func() {
			for i := 0; i < swarmSessionLimit; i++ {
				if _, _, err := fresh.server.issueSession(); err != nil {
					t.Error(err)
				}
			}
			close(filled)
		}()
		select {
		case <-filled:
			t.Fatal("the sign-in that pushed the session out returned while its commit was in flight")
		case <-time.After(100 * time.Millisecond):
		}
		release()
		select {
		case <-filled:
		case <-time.After(5 * time.Second):
			t.Fatal("the sign-ins never returned")
		}
		if _, err := fresh.server.admitCommit(id, commits); !errors.Is(err, errSwarmSessionEnded) {
			t.Fatalf("admitted after eviction: %v", err)
		}
	})
}

// swarmHeldReads answers the landing read only when the test lets it, and
// ignores cancellation, as a read that has already left for the store does.
func TestSwarmAnswerAfterSignOut(t *testing.T) {
	s := newSwarmServer(nil, "fixture", 8087, swarmTestToken, swarmNoPanes)
	id, _, err := s.issueSession()
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	w := &swarmSessionWriter{ResponseWriter: rec, alive: func() bool { return s.sessionAlive(id) }}
	s.signOut(id, s.sessions[id])
	writeSwarmJSON(w, http.StatusOK, map[string]string{"body": "held-read-marker"})
	if rec.Code != http.StatusUnauthorized || swarmErrorCode(rec.Body.Bytes()) != "UNAUTHENTICATED" || strings.Contains(rec.Body.String(), "held-read-marker") {
		t.Fatalf("late read: %d %s", rec.Code, rec.Body)
	}
}

func TestSwarmTokenFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "swarm-view.token")
	token, err := readOrCreateSwarmToken(path)
	if err != nil || !swarmTokenPattern.MatchString(token) || len(token) != 64 {
		t.Fatalf("create: %q %v", token, err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("token file mode: %v %v", info, err)
	}
	again, err := readOrCreateSwarmToken(path)
	if err != nil || again != token {
		t.Fatalf("second read: %q %v", again, err)
	}
	refuse := func(name, path string) {
		t.Helper()
		if _, err := readOrCreateSwarmToken(path); err == nil || core.Code(err) != "INVALID_REQUEST" {
			t.Fatalf("%s was accepted: %v", name, err)
		}
	}
	for _, mode := range []os.FileMode{0o640, 0o604, 0o660, 0o644} {
		if err = os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		refuse(fmt.Sprintf("mode %o", mode), path)
	}
	if err = os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.token")
	if err = os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	refuse("a symbolic link", link)
	refuse("a directory", dir)
	refuse("a relative path", "swarm-view.token")
	for name, content := range map[string]string{"short": "abc\n", "empty": "", "two lines": token + "\n" + token + "\n", "space inside": token[:20] + " " + token[20:]} {
		other := filepath.Join(dir, strings.ReplaceAll(name, " ", "-"))
		if err = os.WriteFile(other, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		refuse(name+" content", other)
	}
	// The default location is the Cairn state directory.
	t.Setenv("CAIRN_HOME", dir)
	if got, err := swarmTokenPath(""); err != nil || got != path {
		t.Fatalf("default token path: %q %v", got, err)
	}
	if out, err := runSwarmURL([]string{"--port", "8123"}); err != nil || out.(map[string]any)["url"] != "http://127.0.0.1:8123/#token="+token {
		t.Fatalf("swarm url: %v %v", out, err)
	}
}
