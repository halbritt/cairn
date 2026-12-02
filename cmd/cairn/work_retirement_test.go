package main

import (
	"context"
	"os"
	"testing"

	"github.com/halbritt/cairn/core"
)

const legacyWorkTestDSN = "CAIRN_LEGACY_WORK_FIXTURE_DSN"

func testLegacyWorkStore(t *testing.T, repo string) *core.Store {
	t.Helper()
	dsn := os.Getenv(legacyWorkTestDSN)
	if dsn == "" {
		dsn = disposableDatabase(t)
		t.Setenv(legacyWorkTestDSN, dsn)
	}
	policy := core.DefaultCompatibilityPolicy()
	policy.SupportedWorkFeatures["work-advice/1"] = true
	policy.SupportedWorkFeatures["work-artifacts/1"] = true
	ctx := context.Background()
	store, err := core.OpenWithCompatibility(ctx, dsn, core.Channel{
		Principal: "operator:test", Operator: true, Repo: repo,
	}, policy)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	return store
}
