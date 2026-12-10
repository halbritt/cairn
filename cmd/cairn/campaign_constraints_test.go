package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/localapi"
)

func TestParseCampaignConstraintsSwitch(t *testing.T) {
	for value, wantOff := range map[string]bool{"": false, "on": false, "off": true} {
		off, err := localapi.ParseCampaignConstraints(value)
		if err != nil || off != wantOff {
			t.Fatalf("ParseCampaignConstraints(%q) = %v, %v", value, off, err)
		}
	}
	if _, err := localapi.ParseCampaignConstraints("disabled"); err == nil {
		t.Fatal("invalid switch value accepted")
	}
}

func TestLedgerConstraintCLIAndConflictRoundTrip(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "api.sock")
	tok := filepath.Join(dir, "agent.token")
	if err := os.WriteFile(tok, []byte("test-token"), 0600); err != nil {
		t.Fatal(err)
	}
	var lastPath string
	var lastBody map[string]any
	conflict := false
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		lastPath = r.URL.Path
		lastBody = nil
		_ = json.Unmarshal(raw, &lastBody)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/ledger-item-set":
			if conflict {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"schema": "cairn.response/1", "ok": false, "status": "VERSION_CONFLICT",
					"message":  "VERSION_CONFLICT: campaign ledger item revision changed",
					"protocol": localapi.Protocol,
					"conflict": core.VersionConflictDetail{LedgerItem: &core.CampaignLedgerItem{
						Repo: "repo", Campaign: "alpha", Kind: "constraint", ItemKey: "rule-1",
						Owner: "agent/root", Status: "active", Summary: "Current rule", Revision: 3, ResultRole: "evidence",
					}},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"schema": "cairn.response/1", "ok": true, "status": "OK", "protocol": localapi.Protocol, "data": core.CampaignLedgerItem{Repo: "repo", Campaign: "alpha", Kind: "constraint", ItemKey: "rule-1", Status: "active", Revision: 1}})
		case "/v1/ledger-item-history":
			_ = json.NewEncoder(w).Encode(map[string]any{"schema": "cairn.response/1", "ok": true, "status": "OK", "protocol": localapi.Protocol, "data": core.CampaignConstraintHistory{Schema: "cairn.campaign-constraint-history/1", Repo: "repo", Campaign: "alpha", ItemKey: "rule-1", Revisions: []core.CampaignConstraintRevision{}}})
		default:
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"schema": "cairn.response/1", "ok": false, "status": "INVALID_REQUEST", "message": "unexpected " + r.URL.Path, "protocol": localapi.Protocol})
		}
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	if _, err := run(ctx, []string{"ledger", "set", "--socket", sock, "--token-file", tok, "--repo", "repo", "--campaign", "alpha",
		"--kind", "constraint", "--key", "rule-1", "--summary", "No ORM", "--expires", "2030-01-01T00:00:00Z",
		"--replaces", "ad hoc SQL", "--supersedes-key", "rule-0", "--supersedes-revision", "2"}, strings.NewReader("")); err != nil {
		t.Fatalf("ledger set constraint: %v", err)
	}
	if lastPath != "/v1/ledger-item-set" || lastBody["kind"] != "constraint" || lastBody["replaces"] != "ad hoc SQL" || lastBody["expires_at"] == nil {
		t.Fatalf("constraint set body: %s %+v", lastPath, lastBody)
	}
	if sup, ok := lastBody["supersedes"].(map[string]any); !ok || sup["item_key"] != "rule-0" {
		t.Fatalf("supersedes body: %+v", lastBody["supersedes"])
	}

	if _, err := run(ctx, []string{"ledger", "history", "--socket", sock, "--token-file", tok, "--repo", "repo", "--campaign", "alpha", "--kind", "constraint", "--key", "rule-1", "--limit", "5"}, strings.NewReader("")); err != nil {
		t.Fatalf("ledger history: %v", err)
	}
	if lastPath != "/v1/ledger-item-history" || lastBody["item_key"] != "rule-1" {
		t.Fatalf("history body: %s %+v", lastPath, lastBody)
	}
	if _, err := run(ctx, []string{"ledger", "history", "--socket", sock, "--token-file", tok, "--campaign", "alpha", "--kind", "hold", "--key", "rule-1"}, strings.NewReader("")); err == nil {
		t.Fatal("expected non-constraint history kind to fail")
	}
	if _, err := run(ctx, []string{"ledger", "get", "--socket", sock, "--token-file", tok, "--campaign", "alpha", "--expires", "2030-01-01T00:00:00Z"}, strings.NewReader("")); err == nil {
		t.Fatal("expected disallowed flag --expires on ledger get to fail")
	}

	conflict = true
	_, err = run(ctx, []string{"ledger", "set", "--socket", sock, "--token-file", tok, "--repo", "repo", "--campaign", "alpha",
		"--kind", "constraint", "--key", "rule-1", "--summary", "Changed", "--expected-revision", "1"}, strings.NewReader(""))
	var cerr *core.Error
	if !errors.As(err, &cerr) || cerr.Code != "VERSION_CONFLICT" || cerr.Conflict == nil || cerr.Conflict.LedgerItem == nil || cerr.Conflict.LedgerItem.Revision != 3 {
		t.Fatalf("conflict round trip: %v (%+v)", err, cerr)
	}
	envelope, _ := commandEnvelope(nil, err)
	if envelope.Conflict == nil || envelope.Conflict.LedgerItem == nil || envelope.Conflict.LedgerItem.Summary != "Current rule" {
		t.Fatalf("CLI envelope lost conflict payload: %+v", envelope.Conflict)
	}
}
