// The MCP Events callback receives one signed challenge before it receives data.
package mcpapi

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

func signingKey(secret string) ([]byte, error) {
	key, err := base64.StdEncoding.Strict().DecodeString(strings.TrimPrefix(secret, "whsec_"))
	if !strings.HasPrefix(secret, "whsec_") || err != nil || len(key) < 24 || len(key) > 64 {
		return nil, errors.New("invalid webhook secret")
	}
	return key, nil
}

// This integration sends to ChatGPT. Limit destinations independently of the
// supplied secret and challenge, both of which a caller could generate itself.
func validCallback(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || len(raw) > 4096 || u.Scheme != "https" || u.User != nil || u.Fragment != "" || (u.Port() != "" && u.Port() != "443") {
		return false
	}
	host := strings.ToLower(u.Hostname())
	for _, domain := range []string{"openai.com", "chatgpt.com"} {
		if host == domain || strings.HasSuffix(host, "."+domain) {
			return true
		}
	}
	return false
}

var nonPublicPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("192.88.99.0/24"), netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("2001::/23"), netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("2002::/16"), netip.MustParsePrefix("3fff::/20"),
}

func publicAddress(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Is6() && !netip.MustParsePrefix("2000::/3").Contains(ip) {
		return false
	}
	for _, prefix := range nonPublicPrefixes {
		if prefix.Contains(ip) {
			return false
		}
	}
	return true
}

func eventHTTPClient() *http.Client {
	dial := func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if err != nil || len(ips) == 0 {
			return nil, errors.New("callback DNS unavailable")
		}
		for _, ip := range ips {
			if !publicAddress(ip) {
				return nil, errors.New("callback resolved to a non-public address")
			}
		}
		var d net.Dialer
		for _, ip := range ips {
			c, err := d.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			if err == nil {
				return c, nil
			}
		}
		return nil, errors.New("callback connection failed")
	}
	return &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }, Transport: &http.Transport{DialContext: dial, DisableKeepAlives: true, MaxResponseHeaderBytes: 16384}}
}

func (s *eventSubscriptions) post(ctx context.Context, sub eventSubscription, id string, body []byte, challenge string) error {
	if !validCallback(sub.URL) {
		return errors.New("invalid callback")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, sub.URL, bytes.NewReader(body))
	if err != nil {
		return errors.New("invalid callback")
	}
	stamp := strconv.FormatInt(time.Now().Unix(), 10)
	secrets := []string{sub.Secret}
	if sub.Previous != "" && time.Now().Before(sub.RotateUntil) {
		secrets = append(secrets, sub.Previous)
	}
	var signatures []string
	for _, secret := range secrets {
		key, err := signingKey(secret)
		if err != nil {
			return err
		}
		mac := hmac.New(sha256.New, key)
		fmt.Fprintf(mac, "%s.%s.", id, stamp)
		mac.Write(body)
		signatures = append(signatures, "v1,"+base64.StdEncoding.EncodeToString(mac.Sum(nil)))
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("webhook-id", id)
	req.Header.Set("webhook-timestamp", stamp)
	req.Header.Set("webhook-signature", strings.Join(signatures, " "))
	req.Header.Set("X-MCP-Subscription-Id", sub.ID)
	res, err := s.http.Do(req)
	if err != nil {
		return errors.New("callback unavailable")
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return fmt.Errorf("callback HTTP %d", res.StatusCode)
	}
	if challenge != "" {
		raw, err := io.ReadAll(io.LimitReader(res.Body, 4097))
		var answer struct {
			Challenge string `json:"challenge"`
		}
		if err != nil || len(raw) > 4096 || json.Unmarshal(raw, &answer) != nil || !hmac.Equal([]byte(answer.Challenge), []byte(challenge)) {
			return errors.New("callback challenge failed")
		}
	}
	return nil
}

func (s *eventSubscriptions) verify(ctx context.Context, sub eventSubscription) error {
	challenge := uuid.NewString()
	body, _ := json.Marshal(map[string]string{"type": "verification", "challenge": challenge})
	return s.post(ctx, sub, "verify_"+uuid.NewString(), body, challenge)
}
