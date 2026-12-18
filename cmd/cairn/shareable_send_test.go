package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/localapi"
)

// A send without --shareable asks for a local source and refuses the result
// when create returns another sensitivity (agent_send.go). Clients of this
// form keep working although every note is now stored shareable (CAIRN-1152).
func TestSendWithoutShareableStillMatchesItsSource(t *testing.T) {
	dsn := os.Getenv("CAIRN_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("run make test-integration")
	}
	ctx := context.Background()
	admin, err := core.Open(ctx, dsn, core.Channel{Principal: "shareable-send-admin", Operator: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	if err = admin.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	for _, destination := range []string{"local", "hosted"} {
		t.Run(destination, func(t *testing.T) {
			repo := "fixture:shareable-send-" + uuid.NewString()
			api, err := localapi.New(ctx, dsn, []localapi.Identity{{TokenSHA256: tokenDigest("capture-test-token"), Principal: "agent:send-" + destination, Repo: repo, Role: "agent", Destination: destination}})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(api.Close)
			connection := agentCaptureAPI(t, api.ServeHTTP)
			journal := filepath.Join(t.TempDir(), "send.json")
			if err := os.Chmod(filepath.Dir(journal), 0700); err != nil {
				t.Fatal(err)
			}
			args := append(connection, "send", "--journal", journal, "--repo", repo, "--stdin", "--kind", "notice", "--action", "none", "--topic", "shareable-fixture")
			result, err := run(ctx, args, strings.NewReader("Sent without the shareable flag."))
			if err != nil {
				t.Fatalf("send without --shareable: %v", err)
			}
			sent := result.(sendResult)
			if sent.PublicationPending || sent.EventID == "" || sent.Source == nil {
				t.Fatalf("send did not complete: %+v", sent)
			}
			source, err := admin.Get(ctx, sent.Source.RecordID)
			if err != nil || source.Sensitivity != "shareable" {
				t.Fatalf("source stored as %q: %v", source.Sensitivity, err)
			}
		})
	}
}
