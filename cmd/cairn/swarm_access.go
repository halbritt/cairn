package main

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// swarmPublic is the optional public door (docs/swarm-view.md, "Public
// address"). cloudflared proxies a public host name to a Unix socket that
// only this user and root can reach. A browser signs in there with a token
// of its own, never with the loopback token, and never without a token. When
// Cloudflare Access guards the host name too, every request must also carry
// an Access token that verifies (swarmAccess).
type swarmPublic struct {
	origin    string // https://host, lower case
	authority string // host as a browser writes it in Host
	access    *swarmAccess
}

// parseSwarmPublic checks the public address.
func parseSwarmPublic(origin string) (*swarmPublic, error) {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Port() != "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return nil, invalid("--public-origin must be an https address with no port and no path, such as https://swarm.example.org")
	}
	if net.ParseIP(u.Hostname()) != nil || !strings.Contains(u.Hostname(), ".") {
		return nil, invalid("--public-origin must name the host by its DNS name")
	}
	return &swarmPublic{origin: "https://" + strings.ToLower(u.Host), authority: strings.ToLower(u.Host)}, nil
}

// checkPublicRequest admits a request at the public door only when it was
// addressed to the public host name, comes from that page (a GET or HEAD may
// state no origin), and, with Cloudflare Access configured, carries exactly
// one Access token that verifies. The page token is checked at sign-in.
func (s *swarmServer) checkPublicRequest(r *http.Request) bool {
	door := s.public
	if door == nil {
		return false
	}
	if !strings.EqualFold(r.Host, door.authority) {
		return false
	}
	if origin := r.Header.Get("Origin"); origin == "" {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			return false
		}
	} else if u, err := url.Parse(origin); err != nil || u.Scheme != "https" || u.Opaque != "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || !strings.EqualFold(u.Host, door.authority) {
		return false
	}
	if door.access == nil {
		return true
	}
	tokens := r.Header.Values(swarmAccessTokenHeader)
	if len(tokens) != 1 {
		return false
	}
	return door.access.verify(tokens[0], s.now()) == nil
}

// swarmAccess is the optional Cloudflare Access check of the public door.
// Cloudflare Access signs in the owner before a request leaves Cloudflare
// and states the result in a signed token on every request. The door checks
// that token on every request: its signature against the team's published
// keys, the application audience, the issuer, the time and the one email
// address that may use the page. The header alone is never trusted; any
// client of the tunnel could write it.
type swarmAccess struct {
	team     string // https://TEAM.cloudflareaccess.com, the token issuer
	audience string // the Access application's audience tag
	email    string // the one email address that may use the page, lower case ASCII
	keys     *swarmAccessKeys
}

const (
	swarmAccessTokenHeader = "Cf-Access-Jwt-Assertion"
	// Clock skew allowed between Cloudflare and this host.
	swarmAccessSkew = time.Minute
	// After a successful read the published keys are read again at most this
	// often for a token that names an unknown key; after a failed read, sooner.
	swarmAccessRefetchFloor = time.Minute
	swarmAccessRetryFloor   = 5 * time.Second
	// Keys are refreshed after this long, and no longer used after the limit
	// when every refresh fails.
	swarmAccessKeyLifetime = time.Hour
	swarmAccessKeyLimit    = 24 * time.Hour
	swarmAccessKeysLimit   = 256 << 10
	swarmAccessTokenLimit  = 16 << 10
)

// parseSwarmAccess checks the Cloudflare Access flags.
func parseSwarmAccess(team, audience, email string) (*swarmAccess, error) {
	t, err := url.Parse(team)
	if err != nil || t.Scheme != "https" || t.Port() != "" || t.User != nil || (t.Path != "" && t.Path != "/") || t.RawQuery != "" || t.Fragment != "" || !strings.HasSuffix(strings.ToLower(t.Hostname()), ".cloudflareaccess.com") || strings.Count(t.Hostname(), ".") != 2 {
		return nil, invalid("--access-team must be the team address, such as https://TEAM.cloudflareaccess.com")
	}
	audience = strings.TrimSpace(audience)
	if len(audience) < 16 || len(audience) > 128 || strings.ContainsAny(audience, " \t\r\n") {
		return nil, invalid("--access-aud must be the Application Audience (AUD) tag of the Access application")
	}
	email = strings.TrimSpace(email)
	if !swarmASCII(email) || !swarmTailnetLoginPattern.MatchString(strings.ToLower(email)) || !strings.Contains(email, "@") {
		return nil, invalid("--access-email must be the one email address that may open the page")
	}
	teamOrigin := "https://" + strings.ToLower(t.Host)
	return &swarmAccess{
		team:     teamOrigin,
		audience: audience,
		email:    swarmASCIILower(email),
		keys:     newSwarmAccessKeys(teamOrigin+"/cdn-cgi/access/certs", http.DefaultClient),
	}, nil
}

var errSwarmAccessToken = errors.New("access token not accepted")

type swarmAccessClaims struct {
	Audience  json.RawMessage `json:"aud"`
	Issuer    string          `json:"iss"`
	Email     string          `json:"email"`
	Type      string          `json:"type"`
	ExpiresAt *json.Number    `json:"exp"`
	NotBefore *json.Number    `json:"nbf"`
	IssuedAt  *json.Number    `json:"iat"`
}

// verify checks one Access token. Only RS256 is accepted: the algorithm is
// fixed here, never taken from the token.
func (a *swarmAccess) verify(token string, now time.Time) error {
	if len(token) > swarmAccessTokenLimit {
		return errSwarmAccessToken
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return errSwarmAccessToken
	}
	var header struct {
		Algorithm string `json:"alg"`
		KeyID     string `json:"kid"`
	}
	if err := swarmAccessSegment(parts[0], &header); err != nil || header.Algorithm != "RS256" || header.KeyID == "" {
		return errSwarmAccessToken
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return errSwarmAccessToken
	}
	key, err := a.keys.key(header.KeyID, now)
	if err != nil {
		return errSwarmAccessToken
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if rsa.VerifyPKCS1v15(key, crypto.SHA256, digest[:], signature) != nil {
		return errSwarmAccessToken
	}
	var claims swarmAccessClaims
	if err := swarmAccessSegment(parts[1], &claims); err != nil {
		return errSwarmAccessToken
	}
	if claims.Issuer != a.team || claims.Type != "app" || !swarmAccessAudience(claims.Audience, a.audience) {
		return errSwarmAccessToken
	}
	expires, ok := swarmAccessTime(claims.ExpiresAt)
	if !ok || !now.Before(expires.Add(swarmAccessSkew)) {
		return errSwarmAccessToken
	}
	for _, earliest := range []*json.Number{claims.NotBefore, claims.IssuedAt} {
		if earliest == nil {
			continue
		}
		at, ok := swarmAccessTime(earliest)
		if !ok || now.Add(swarmAccessSkew).Before(at) {
			return errSwarmAccessToken
		}
	}
	// ASCII only: Unicode case folding maps look-alike letters onto ASCII.
	if !swarmASCII(claims.Email) || subtle.ConstantTimeCompare([]byte(swarmASCIILower(claims.Email)), []byte(a.email)) != 1 {
		return errSwarmAccessToken
	}
	return nil
}

func swarmASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func swarmASCIILower(s string) string {
	out := []byte(s)
	for i, c := range out {
		if 'A' <= c && c <= 'Z' {
			out[i] = c + ('a' - 'A')
		}
	}
	return string(out)
}

func swarmAccessSegment(segment string, out any) error {
	raw, err := base64.RawURLEncoding.DecodeString(segment)
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.UseNumber()
	return decoder.Decode(out)
}

// swarmAccessAudience accepts the audience as one string or a list.
func swarmAccessAudience(raw json.RawMessage, want string) bool {
	var one string
	if json.Unmarshal(raw, &one) == nil {
		return one == want
	}
	var many []string
	if json.Unmarshal(raw, &many) != nil {
		return false
	}
	for _, each := range many {
		if each == want {
			return true
		}
	}
	return false
}

func swarmAccessTime(value *json.Number) (time.Time, bool) {
	if value == nil {
		return time.Time{}, false
	}
	seconds, err := value.Int64()
	if err != nil || seconds <= 0 {
		return time.Time{}, false
	}
	return time.Unix(seconds, 0), true
}

// swarmAccessKeys caches the team's published signing keys. One read runs
// at a time, outside the lock and detached from any request, so a cancelled
// request cannot spoil it and other requests check against the cache
// meanwhile.
type swarmAccessKeys struct {
	url      string
	client   *http.Client
	mu       sync.Mutex
	keys     map[string]*rsa.PublicKey
	read     time.Time     // when the keys were last read successfully
	next     time.Time     // the earliest time of the next read for an unknown key
	fetching chan struct{} // closed when the read under way ends
}

func newSwarmAccessKeys(address string, client *http.Client) *swarmAccessKeys {
	return &swarmAccessKeys{url: address, client: client}
}

// key returns the key with this ID. The published keys are read when none
// are known, when they are older than their lifetime, or when the token
// names an unknown key and the floor has passed, so a stream of forged key
// IDs cannot make this host call Cloudflare in a loop.
func (k *swarmAccessKeys) key(id string, now time.Time) (*rsa.PublicKey, error) {
	k.mu.Lock()
	key, known := k.keys[id]
	stale := k.keys == nil || now.Sub(k.read) > swarmAccessKeyLifetime
	if (stale || !known) && !now.Before(k.next) {
		if k.fetching == nil {
			done := make(chan struct{})
			k.fetching = done
			k.mu.Unlock()
			keys, err := k.fetch()
			k.mu.Lock()
			if err == nil {
				k.keys, k.read, k.next = keys, now, now.Add(swarmAccessRefetchFloor)
			} else {
				k.next = now.Add(swarmAccessRetryFloor)
			}
			k.fetching = nil
			close(done)
		} else {
			done := k.fetching
			k.mu.Unlock()
			<-done
			k.mu.Lock()
		}
		key, known = k.keys[id]
	}
	expired := k.keys == nil || now.Sub(k.read) > swarmAccessKeyLimit
	k.mu.Unlock()
	if !known || expired {
		return nil, errSwarmAccessToken
	}
	return key, nil
}

func (k *swarmAccessKeys) fetch() (map[string]*rsa.PublicKey, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, k.url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := k.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New("access keys: " + resp.Status)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, swarmAccessKeysLimit+1))
	if err != nil || len(raw) > swarmAccessKeysLimit {
		return nil, errors.New("access keys: unreadable")
	}
	var set struct {
		Keys []struct {
			KeyType string `json:"kty"`
			KeyID   string `json:"kid"`
			Use     string `json:"use"`
			N       string `json:"n"`
			E       string `json:"e"`
		} `json:"keys"`
	}
	if err := json.Unmarshal(raw, &set); err != nil {
		return nil, err
	}
	keys := map[string]*rsa.PublicKey{}
	for _, each := range set.Keys {
		if each.KeyType != "RSA" || each.KeyID == "" || (each.Use != "" && each.Use != "sig") {
			continue
		}
		n, nErr := base64.RawURLEncoding.DecodeString(each.N)
		e, eErr := base64.RawURLEncoding.DecodeString(each.E)
		if nErr != nil || eErr != nil || len(n) < 256 || len(e) == 0 || len(e) > 4 {
			continue
		}
		exponent := int(new(big.Int).SetBytes(e).Int64())
		if exponent < 3 {
			continue
		}
		keys[each.KeyID] = &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: exponent}
	}
	if len(keys) == 0 {
		return nil, errors.New("access keys: none usable")
	}
	return keys, nil
}
