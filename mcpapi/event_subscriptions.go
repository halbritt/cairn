package mcpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/halbritt/cairn/core"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"golang.org/x/sys/unix"
)

const inboxRequestEvent = "cairn.inbox.requested"
const maxEventSubscriptions = 16

type eventSubscription struct {
	ID, Owner, Repo, Summary, URL, Secret, Previous, Cursor string
	Started, Expires, Verified, RotateUntil                 time.Time
	DeliveredThrough                                        int64
}

type eventSubscriptions struct {
	mu        sync.Mutex
	subs      map[string]eventSubscription
	dir       string
	lock      *os.File
	http      *http.Client
	self      func(context.Context) (core.AgentSessionRef, error)
	authorize func(context.Context, core.AgentSessionRef) error
	watch     func(context.Context, core.AgentSessionRef, string) (core.InboxPage, error)
	repo      string
}

func (s *eventSubscriptions) open() error {
	if err := os.MkdirAll(s.dir, 0700); err != nil {
		return err
	}
	st, err := os.Lstat(s.dir)
	if err != nil || !st.IsDir() || st.Mode().Perm()&0077 != 0 {
		return errors.New("MCP Events requires an owner-only state directory")
	}
	// Lock the directory itself; atomic replacement of the state file must not release ownership.
	f, err := os.Open(s.dir)
	if err != nil {
		return err
	}
	if err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		f.Close()
		return errors.New("MCP Events state directory already in use")
	}
	s.lock = f
	raw, err := os.ReadFile(filepath.Join(s.dir, "subscriptions.json"))
	s.subs = map[string]eventSubscription{}
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || json.Unmarshal(raw, &s.subs) != nil || s.subs == nil {
		f.Close()
		return errors.New("cannot read MCP Events subscriptions")
	}
	return nil
}

func (s *eventSubscriptions) save(next map[string]eventSubscription) error {
	raw, err := json.Marshal(next)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(s.dir, ".pending-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(raw)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(f.Name(), filepath.Join(s.dir, "subscriptions.json"))
	}
	if err != nil {
		return err
	}
	s.subs = next
	return s.lock.Sync()
}

func (s *eventSubscriptions) current(now time.Time) map[string]eventSubscription {
	next := map[string]eventSubscription{}
	for k, v := range s.subs {
		if now.Before(v.Expires) {
			if !now.Before(v.RotateUntil) {
				v.Previous = ""
			}
			next[k] = v
		}
	}
	return next
}

// Directory lookup identifies the configured connector. A scoped API call proves
// that the configured profile is allowed to access the current execution.
func (s *eventSubscriptions) authorized(ctx context.Context) (core.AgentSessionRef, error) {
	ref, err := s.self(ctx)
	if err == nil {
		err = s.authorize(ctx, ref)
	}
	return ref, err
}

type eventParams struct {
	Name      string                             `json:"name"`
	Arguments map[string]string                  `json:"arguments"`
	Delivery  struct{ Mode, URL, Secret string } `json:"delivery"`
	TTL       json.RawMessage                    `json:"ttlMs"`
	Cursor    *string                            `json:"cursor"`
}

func wireError(code int64, reason string) error { return &jsonrpc.Error{Code: code, Message: reason} }
func (s *eventSubscriptions) change(ctx context.Context, method string, params json.RawMessage) (any, error) {
	var p eventParams
	if json.Unmarshal(params, &p) != nil || p.Name != inboxRequestEvent || len(p.Arguments) != 1 || p.Delivery.Mode != "webhook" || !validCallback(p.Delivery.URL) || p.Cursor != nil {
		return nil, wireError(-32602, "invalid event subscription")
	}
	summary := p.Arguments["summary"]
	if summary == "" || len(summary) > 120 || strings.ContainsFunc(summary, unicode.IsControl) {
		return nil, wireError(-32602, "a single-line summary filter is required")
	}
	owner, err := s.authorized(ctx)
	if err != nil {
		return nil, wireError(-32603, "connector identity unavailable")
	}
	identity, _ := json.Marshal([]string{s.repo, owner.AgentID, p.Name, summary, p.Delivery.URL})
	digest := sha256.Sum256(identity)
	id := "sub_" + hex.EncodeToString(digest[:])
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC()
	next := s.current(now)
	if method == "events/unsubscribe" {
		delete(next, id)
		if err := s.save(next); err != nil {
			return nil, wireError(-32603, "subscription storage unavailable")
		}
		return map[string]any{}, nil
	}
	if _, err := signingKey(p.Delivery.Secret); err != nil {
		return nil, wireError(-32602, "invalid signing secret")
	}
	ttl := 24 * time.Hour
	if len(p.TTL) > 0 && string(p.TTL) != "null" {
		var ms int64
		if json.Unmarshal(p.TTL, &ms) != nil || ms <= 0 {
			return nil, wireError(-32602, "invalid ttlMs")
		}
		if ms < ttl.Milliseconds() {
			ttl = time.Duration(ms) * time.Millisecond
		}
	}
	sub, ok := next[id]
	if !ok && len(next) >= maxEventSubscriptions {
		return nil, wireError(-32602, "subscription capacity reached")
	}
	if !ok {
		sub = eventSubscription{ID: id, Owner: owner.AgentID, Repo: s.repo, Started: now, Summary: summary, URL: p.Delivery.URL}
	}
	if sub.Secret != p.Delivery.Secret {
		sub.Previous = sub.Secret
		sub.RotateUntil = now.Add(5 * time.Minute)
		sub.Secret = p.Delivery.Secret
	}
	if !ok || now.Sub(sub.Verified) >= 5*time.Minute {
		if err := s.verify(ctx, sub); err != nil {
			return nil, &jsonrpc.Error{Code: -32015, Message: "callback verification failed", Data: json.RawMessage(`{"reason":"challenge_failed"}`)}
		}
		sub.Verified = time.Now().UTC()
	}
	sub.Expires = now.Add(ttl)
	next[id] = sub
	if err := s.save(next); err != nil {
		return nil, wireError(-32603, "subscription storage unavailable")
	}
	return map[string]any{"id": id, "refreshBefore": sub.Expires, "cursor": nil, "truncated": false}, nil
}

func (s *eventSubscriptions) step(ctx context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC()
	sub, ok := s.subs[id]
	if !ok {
		return nil
	}
	next := s.current(now)
	if !now.Before(sub.Expires) {
		return s.save(next)
	}
	ref, err := s.self(ctx)
	if err != nil {
		return err
	}
	if sub.Owner != ref.AgentID || sub.Repo != s.repo {
		return errors.New("subscription owner unavailable")
	}
	page, err := s.watch(ctx, ref, sub.Cursor)
	if err != nil {
		return err
	}
	for _, d := range page.Deliveries {
		e := d.Event
		if d.Position <= sub.DeliveredThrough || d.State != "pending" || e.Kind != "request" || e.Destination.Type != "agent" || e.Destination.Name != "agent/"+ref.AgentID || e.CreatedAt.Before(sub.Started) || e.Summary != sub.Summary {
			continue
		}
		if !time.Now().Before(sub.Expires) {
			return s.save(s.current(time.Now().UTC()))
		}
		if e.AdmissionExpiresAt != nil && !time.Now().Before(*e.AdmissionExpiresAt) {
			continue
		}
		body, err := json.Marshal(map[string]any{"eventId": e.EventID, "name": inboxRequestEvent, "timestamp": e.CreatedAt, "data": map[string]string{"event_id": e.EventID, "kind": "request"}, "cursor": nil})
		if err != nil {
			return err
		}
		if err = s.post(ctx, sub, e.EventID, body, ""); err != nil {
			return err
		}
		// Keep acknowledged rows behind us if a later delivery in this page fails.
		// A crash between POST and persistence retries the same signed event ID.
		fmt.Fprintf(os.Stderr, "MCP Events callback accepted event %s\n", e.EventID)
		sub.DeliveredThrough = d.Position
		next[id] = sub
		if err = s.save(next); err != nil {
			return err
		}
		next = s.current(time.Now().UTC())
		if _, ok := next[id]; !ok {
			return s.save(next)
		}
	}
	if sub.Cursor == page.Cursor && len(next) == len(s.subs) && sub.Previous == next[id].Previous {
		return nil
	}
	sub = next[id]
	sub.Cursor = page.Cursor
	next[id] = sub
	return s.save(next)
}

func (s *eventSubscriptions) run(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	// Back off transient refusals per subscription while keeping other subscriptions live.
	retry := map[string]time.Time{}
	var lastReport time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		s.mu.Lock()
		ids := make([]string, 0, len(s.subs))
		for id := range s.subs {
			ids = append(ids, id)
		}
		s.mu.Unlock()
		for id := range retry {
			if time.Now().After(retry[id]) {
				delete(retry, id)
			}
		}
		for _, id := range ids {
			if _, skip := retry[id]; skip {
				continue
			}
			call, cancel := context.WithTimeout(ctx, 8*time.Second)
			err := s.step(call, id)
			cancel()
			if err != nil && ctx.Err() == nil {
				retry[id] = time.Now().Add(4 * time.Second)
				if time.Since(lastReport) > time.Minute {
					fmt.Fprintln(os.Stderr, "MCP Events: delivery deferred; inbox or callback unavailable")
					lastReport = time.Now()
				}
			}
		}
	}
}
