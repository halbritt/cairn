package main

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/halbritt/cairn/core"
)

const (
	swarmTestAccessOrigin = "https://swarm.example.org"
	swarmTestAccessHost   = "swarm.example.org"
	swarmTestAccessTeam   = "https://team.cloudflareaccess.com"
	swarmTestAccessAUD    = "0123456789abcdef0123456789abcdef"
	swarmTestAccessEmail  = "owner@example.com"
)

type swarmAccessFixture struct {
	key     *rsa.PrivateKey
	kid     string
	fetches atomic.Int32
	server  *httptest.Server
}

func newSwarmAccessFixture(t *testing.T) *swarmAccessFixture {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f := &swarmAccessFixture{key: key, kid: "key-1"}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		f.fetches.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kty": "RSA", "kid": f.kid, "use": "sig", "alg": "RS256",
			"n": base64.RawURLEncoding.EncodeToString(f.key.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(f.key.E)).Bytes()),
		}}})
	}))
	t.Cleanup(f.server.Close)
	return f
}

func (f *swarmAccessFixture) door(t *testing.T) *swarmAccess {
	t.Helper()
	door, err := parseSwarmAccess(swarmTestAccessTeam, swarmTestAccessAUD, swarmTestAccessEmail)
	if err != nil {
		t.Fatal(err)
	}
	door.keys = newSwarmAccessKeys(f.server.URL, f.server.Client())
	return door
}

// token signs a token with the fixture key; edit changes the claims first.
func (f *swarmAccessFixture) token(t *testing.T, header map[string]any, edit func(map[string]any)) string {
	t.Helper()
	now := time.Now()
	claims := map[string]any{
		"aud": []string{swarmTestAccessAUD}, "iss": swarmTestAccessTeam, "email": "Owner@Example.com",
		"type": "app", "exp": now.Add(time.Hour).Unix(), "iat": now.Unix(), "nbf": now.Unix(),
	}
	if edit != nil {
		edit(claims)
	}
	if header == nil {
		header = map[string]any{"alg": "RS256", "kid": f.kid}
	}
	encode := func(v any) string {
		raw, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	signed := encode(header) + "." + encode(claims)
	digest := sha256.Sum256([]byte(signed))
	signature, err := rsa.SignPKCS1v15(rand.Reader, f.key, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	return signed + "." + base64.RawURLEncoding.EncodeToString(signature)
}

func TestSwarmAccessTokenIsVerified(t *testing.T) {
	f := newSwarmAccessFixture(t)
	door := f.door(t)
	now := time.Now()
	if err := door.verify(f.token(t, nil, nil), now); err != nil {
		t.Fatalf("a valid token was refused: %v", err)
	}
	good := f.token(t, nil, nil)
	parts := strings.Split(good, ".")
	other, _ := rsa.GenerateKey(rand.Reader, 2048)
	forged := func() string {
		digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
		sig, _ := rsa.SignPKCS1v15(rand.Reader, other, crypto.SHA256, digest[:])
		return parts[0] + "." + parts[1] + "." + base64.RawURLEncoding.EncodeToString(sig)
	}()
	refused := map[string]string{
		"other email":      f.token(t, nil, func(c map[string]any) { c["email"] = "someone@example.com" }),
		"look-alike email": f.token(t, nil, func(c map[string]any) { c["email"] = "owner@exampl\u0435.com" }),
		"other audience":   f.token(t, nil, func(c map[string]any) { c["aud"] = "another-application-audience" }),
		"other issuer":     f.token(t, nil, func(c map[string]any) { c["iss"] = "https://other.cloudflareaccess.com" }),
		"not an app":       f.token(t, nil, func(c map[string]any) { c["type"] = "org" }),
		"expired":          f.token(t, nil, func(c map[string]any) { c["exp"] = now.Add(-2 * time.Minute).Unix() }),
		"no expiry":        f.token(t, nil, func(c map[string]any) { delete(c, "exp") }),
		"not yet valid":    f.token(t, nil, func(c map[string]any) { c["nbf"] = now.Add(5 * time.Minute).Unix() }),
		"algorithm none":   f.token(t, map[string]any{"alg": "none", "kid": f.kid}, nil),
		"algorithm HS256":  f.token(t, map[string]any{"alg": "HS256", "kid": f.kid}, nil),
		"unknown key":      f.token(t, map[string]any{"alg": "RS256", "kid": "key-2"}, nil),
		"other signer":     forged,
		"changed claims":   parts[0] + "." + base64.RawURLEncoding.EncodeToString([]byte(`{"email":"owner@example.com"}`)) + "." + parts[2],
		"not a token":      "abc",
	}
	for name, token := range refused {
		if door.verify(token, now) == nil {
			t.Errorf("%s: token accepted", name)
		}
	}
}

func TestSwarmAccessUnknownKeysDoNotRefetchInALoop(t *testing.T) {
	f := newSwarmAccessFixture(t)
	door := f.door(t)
	now := time.Now()
	for i := 0; i < 20; i++ {
		_ = door.verify(f.token(t, map[string]any{"alg": "RS256", "kid": "forged"}, nil), now)
	}
	if got := f.fetches.Load(); got != 1 {
		t.Fatalf("published keys read %d times for forged key IDs within a minute, want 1", got)
	}
	// A rotated key is picked up once the floor has passed.
	f.kid = "key-rotated"
	if err := door.verify(f.token(t, nil, nil), now.Add(2*time.Minute)); err != nil {
		t.Fatalf("a token of the rotated key was refused: %v", err)
	}
}

func TestSwarmPublicFlagsAreChecked(t *testing.T) {
	for _, origin := range []string{"http://swarm.example.org", "https://swarm.example.org:8443", "https://swarm.example.org/x", "https://127.0.0.1", "https://localhost"} {
		if _, err := parseSwarmPublic(origin); err == nil {
			t.Errorf("accepted public origin %s", origin)
		}
	}
	bad := [][3]string{
		{"https://team.example.com", swarmTestAccessAUD, swarmTestAccessEmail},
		{"https://a.b.cloudflareaccess.com", swarmTestAccessAUD, swarmTestAccessEmail},
		{swarmTestAccessTeam, "short", swarmTestAccessEmail},
		{swarmTestAccessTeam, swarmTestAccessAUD, "not-an-email"},
		{swarmTestAccessTeam, swarmTestAccessAUD, "own\u212Ar@example.com"},
	}
	for _, each := range bad {
		if _, err := parseSwarmAccess(each[0], each[1], each[2]); err == nil {
			t.Errorf("accepted %v", each)
		}
	}
}

func TestSwarmAccessKeyReadIsRetriedSoonAfterAFailure(t *testing.T) {
	f := newSwarmAccessFixture(t)
	door := f.door(t)
	now := time.Now()
	f.server.Close() // the first read fails
	if door.verify(f.token(t, nil, nil), now) == nil {
		t.Fatal("accepted a token with no keys")
	}
	f2 := newSwarmAccessFixture(t)
	f2.key, f2.kid = f.key, f.kid
	door.keys.url, door.keys.client = f2.server.URL, f2.server.Client()
	if err := door.verify(f.token(t, nil, nil), now.Add(10*time.Second)); err != nil {
		t.Fatalf("not retried 10 s after a failed read: %v", err)
	}
}

// publicRequest is one request at the public door.
func publicRequest(server *swarmServer, method, path, host, origin, accessToken string, header http.Header, body string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Host = host
	for k, v := range header {
		req.Header[k] = v
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	if accessToken != "" {
		req.Header.Set(swarmAccessTokenHeader, accessToken)
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	req = req.WithContext(swarmPublicConn(req.Context(), nil))
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	return rec
}

const swarmTestPublicToken = "public-token-0123456789abcdefghijklmnopqrstuv"

func newSwarmPublicTestServer(t *testing.T) *swarmServer {
	t.Helper()
	server := newSwarmServer(nil, "fixture", 8087, swarmTestToken, swarmNoPanes)
	server.plant.read = func(context.Context, string) (core.PlantFacts, error) {
		return core.PlantFacts{ObservedAt: time.Now()}, nil
	}
	door, err := parseSwarmPublic(swarmTestAccessOrigin)
	if err != nil {
		t.Fatal(err)
	}
	server.public = door
	server.publicTokenHash = sha256.Sum256([]byte(swarmTestPublicToken))
	return server
}

func publicSessionCookie(rec *httptest.ResponseRecorder) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == "__Host-cairn_swarm_8087_public" {
			return c
		}
	}
	return nil
}

func TestSwarmPublicDoorSignsInOnlyWithItsOwnToken(t *testing.T) {
	server := newSwarmPublicTestServer(t)
	same := http.Header{"Sec-Fetch-Site": {"same-origin"}}

	if rec := publicRequest(server, http.MethodGet, "/", swarmTestAccessHost, "", "", nil, ""); rec.Code != http.StatusOK {
		t.Fatalf("page: %d", rec.Code)
	}
	for name, rec := range map[string]*httptest.ResponseRecorder{
		"other host":    publicRequest(server, http.MethodGet, "/", "evil.example.org", "", "", nil, ""),
		"loopback host": publicRequest(server, http.MethodGet, "/", swarmTestLoopbackHost, "", "", nil, ""),
		"other origin":  publicRequest(server, http.MethodPost, "/api/auth/login", swarmTestAccessHost, "https://evil.example.org", "", nil, `{"token":"`+swarmTestPublicToken+`"}`),
		"no origin":     publicRequest(server, http.MethodPost, "/api/auth/login", swarmTestAccessHost, "", "", nil, `{"token":"`+swarmTestPublicToken+`"}`),
	} {
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s: %d, want 403", name, rec.Code)
		}
	}
	bare := newSwarmServer(nil, "fixture", 8087, swarmTestToken, swarmNoPanes)
	if rec := publicRequest(bare, http.MethodGet, "/", swarmTestAccessHost, "", "", nil, ""); rec.Code != http.StatusForbidden {
		t.Errorf("unconfigured door: %d, want 403", rec.Code)
	}
	// No sign-in without a token, unlike the tailnet door.
	rec := publicRequest(server, http.MethodGet, "/api/auth/session", swarmTestAccessHost, "", "", same, "")
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), `"authenticated":true`) || publicSessionCookie(rec) != nil {
		t.Fatalf("session without a token: %d %s", rec.Code, rec.Body.String())
	}
	// The loopback token is not accepted at the public door.
	if rec := publicRequest(server, http.MethodPost, "/api/auth/login", swarmTestAccessHost, swarmTestAccessOrigin, "", same, `{"token":"`+swarmTestToken+`"}`); rec.Code != http.StatusUnauthorized {
		t.Errorf("loopback token at the public door: %d, want 401", rec.Code)
	}
	rec = publicRequest(server, http.MethodPost, "/api/auth/login", swarmTestAccessHost, swarmTestAccessOrigin, "", same, `{"token":"`+swarmTestPublicToken+`"}`)
	cookie := publicSessionCookie(rec)
	if rec.Code != http.StatusOK || cookie == nil || !cookie.Secure || !cookie.HttpOnly {
		t.Fatalf("sign-in with the public token: %d %+v", rec.Code, rec.Result().Cookies())
	}
	if rec := publicRequest(server, http.MethodGet, "/api/swarm/plant", swarmTestAccessHost, "", "", same, "", cookie); rec.Code != http.StatusOK {
		t.Fatalf("read with the public session: %d %s", rec.Code, rec.Body.String())
	}
	// The public token is not accepted at the loopback door.
	req := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`{"token":"`+swarmTestPublicToken+`"}`))
	req.Host, req.Header["Origin"], req.Header["Content-Type"] = swarmTestLoopbackHost, []string{"http://" + swarmTestLoopbackHost}, []string{"application/json"}
	loop := httptest.NewRecorder()
	server.ServeHTTP(loop, req)
	if loop.Code != http.StatusUnauthorized {
		t.Errorf("public token at the loopback door: %d, want 401", loop.Code)
	}
	// A loopback session is not accepted at the public door.
	id, _, err := server.issueSession()
	if err != nil {
		t.Fatal(err)
	}
	foreign := &http.Cookie{Name: "__Host-cairn_swarm_8087_public", Value: id}
	if rec := publicRequest(server, http.MethodGet, "/api/swarm/plant", swarmTestAccessHost, "", "", same, "", foreign); rec.Code != http.StatusUnauthorized {
		t.Errorf("loopback session at the public door: %d, want 401", rec.Code)
	}
}

func TestSwarmPublicDoorWithAccessNeedsAVerifiedTokenOnEveryRequest(t *testing.T) {
	f := newSwarmAccessFixture(t)
	server := newSwarmPublicTestServer(t)
	server.public.access = f.door(t)
	same := http.Header{"Sec-Fetch-Site": {"same-origin"}}
	token := f.token(t, nil, nil)
	if rec := publicRequest(server, http.MethodGet, "/", swarmTestAccessHost, "", "", nil, ""); rec.Code != http.StatusForbidden {
		t.Errorf("page without an Access token: %d, want 403", rec.Code)
	}
	if rec := publicRequest(server, http.MethodGet, "/", swarmTestAccessHost, "", token+"x", nil, ""); rec.Code != http.StatusForbidden {
		t.Errorf("page with a bad Access token: %d, want 403", rec.Code)
	}
	// A valid Access token alone does not sign in.
	rec := publicRequest(server, http.MethodGet, "/api/auth/session", swarmTestAccessHost, "", token, same, "")
	if strings.Contains(rec.Body.String(), `"authenticated":true`) {
		t.Fatalf("signed in by the Access token alone: %s", rec.Body.String())
	}
	rec = publicRequest(server, http.MethodPost, "/api/auth/login", swarmTestAccessHost, swarmTestAccessOrigin, token, same, `{"token":"`+swarmTestPublicToken+`"}`)
	cookie := publicSessionCookie(rec)
	if rec.Code != http.StatusOK || cookie == nil {
		t.Fatalf("sign-in with both tokens: %d", rec.Code)
	}
	if rec := publicRequest(server, http.MethodGet, "/api/swarm/plant", swarmTestAccessHost, "", token, same, "", cookie); rec.Code != http.StatusOK {
		t.Fatalf("read with both: %d", rec.Code)
	}
	if rec := publicRequest(server, http.MethodGet, "/api/swarm/plant", swarmTestAccessHost, "", "", same, "", cookie); rec.Code != http.StatusForbidden {
		t.Errorf("session without the Access token: %d, want 403", rec.Code)
	}
}
