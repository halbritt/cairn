package core

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/google/uuid"
)

func legacyWorkTestPolicy() CompatibilityPolicy {
	policy := DefaultCompatibilityPolicy()
	policy.SupportedWorkFeatures["work-advice/1"] = true
	policy.SupportedWorkFeatures["next-turn-notices/1"] = true
	policy.SupportedWorkFeatures["work-artifacts/1"] = true
	return policy
}

var legacyWorkFixtures sync.Map

// Give legacy writer tests their own database so active features or unsettled
// rows cannot affect tests that open the current compatibility policy.
func legacyWorkTestStore(t *testing.T, channel Channel) *Store {
	t.Helper()
	open, ok := legacyWorkFixtures.Load(t)
	if !ok {
		_, open = reviewDatabase(t)
		legacyWorkFixtures.Store(t, open)
		t.Cleanup(func() { legacyWorkFixtures.Delete(t) })
	}
	return open.(func(Channel) *Store)(channel).WithCompatibilityPolicy(legacyWorkTestPolicy())
}

func legacyWorkRestoreTestStore(t *testing.T) *Store {
	t.Helper()
	return restoreTestStore(t).WithCompatibilityPolicy(legacyWorkTestPolicy())
}

func legacyWorkTestOperator(t *testing.T) (*Store, Grant) {
	t.Helper()
	store := legacyWorkTestStore(t, Channel{Principal: "operator:tests", Operator: true})
	root, err := store.Bootstrap(context.Background(), BootstrapRequest{uuid.NewString(), "Install synthetic test operator root"})
	if err != nil {
		t.Fatal(err)
	}
	return store, root
}

func TestRetiredWorkWriterPreservesHistoryAndRefusesNewIntent(t *testing.T) {
	ctx := context.Background()
	legacy := legacyWorkTestStore(t, Channel{Principal: "operator:legacy", Operator: true, Repo: "fixture:work-retirement"})
	conn := legacy.pool.Config().ConnConfig
	dsn := fmt.Sprintf("host=%s port=%d dbname=%s user=%s sslmode=disable", conn.Host, conn.Port, conn.Database, conn.User)
	open := func() (*Store, error) { return Open(ctx, dsn, legacy.Channel()) }
	set := func(store *Store, feature, status string) error {
		return store.SetWorkFeatureStatus(ctx, SetWorkFeatureStatusRequest{
			RequestID: uuid.NewString(), FeatureName: feature, Status: status,
		})
	}

	fresh, err := open()
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()
	for _, feature := range []string{"work-advice/1", "work-artifacts/1", "next-turn-notices/1"} {
		requireCode(t, set(fresh, feature, "active"), "FEATURE_RETIRED")
	}
	request := RegisterWorkArtifactRequest{
		RequestID: uuid.NewString(), Kind: "report", ReportLocator: "https://reports.invalid/historical", RevisionLabel: "v1",
	}
	if _, err := fresh.RegisterWorkArtifact(ctx, request); Code(err) != "FEATURE_RETIRED" {
		t.Fatalf("new artifact registration: %v", err)
	}

	legacyEnable := SetWorkFeatureStatusRequest{
		RequestID: uuid.NewString(), FeatureName: "work-artifacts/1", Status: "active",
	}
	if err := legacy.SetWorkFeatureStatus(ctx, legacyEnable); err != nil {
		t.Fatal(err)
	}
	historical, err := legacy.RegisterWorkArtifact(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	// While a historical writer is still active, a new runtime cannot open.
	_, err = open()
	requireCode(t, err, "SCHEMA_MISMATCH")
	binding, items := setupTestWorkProjectAndItems(t, legacy, ctx, "retirement", 1)
	linked, err := legacy.LinkWorkArtifact(ctx, LinkWorkArtifactRequest{
		ProjectSlug: "retirement", ItemUUID: items[0], RevisionID: historical.RevisionID, Role: "evidence",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := set(legacy, "work-artifacts/1", "disabled"); err != nil {
		t.Fatal(err)
	}
	_, err = open()
	requireCode(t, err, "SCHEMA_MISMATCH")
	requireCode(t, set(legacy, "work-artifacts/1", "retired"), "INVALID_REQUEST")
	_, err = legacy.UnlinkWorkArtifact(ctx, UnlinkWorkArtifactRequest{
		ProjectSlug: "retirement", ItemUUID: items[0], LinkID: linked.LinkID, ExpectedRevision: linked.Revision,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := set(legacy, "work-advice/1", "active"); err != nil {
		t.Fatal(err)
	}
	job := &WorkAdviceJob{
		BindingID: binding, PlaneItemUUID: items[0], RequestUUID: uuid.New(), TemplateVersion: 1,
	}
	if err := legacy.CreateAdviceJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	if err := set(legacy, "work-advice/1", "disabled"); err != nil {
		t.Fatal(err)
	}
	_, err = open()
	requireCode(t, err, "SCHEMA_MISMATCH")
	requireCode(t, set(legacy, "work-advice/1", "retired"), "INVALID_REQUEST")
	if err := legacy.FinishAdviceJob(ctx, job.JobUUID, "failed", "fixture_settlement"); err != nil {
		t.Fatal(err)
	}

	current, err := open()
	if err != nil {
		t.Fatal(err)
	}
	defer current.Close()
	for _, feature := range []string{"work-advice/1", "work-artifacts/1", "next-turn-notices/1"} {
		if err := set(current, feature, "retired"); err != nil {
			t.Fatal(err)
		}
		requireCode(t, set(legacy, feature, "active"), "FEATURE_RETIRED")
	}
	if err := current.SetWorkFeatureStatus(ctx, legacyEnable); err != nil {
		t.Fatalf("replay of historical enable request: %v", err)
	}
	if status, err := current.GetWorkFeatureStatus(ctx, legacyEnable.FeatureName); err != nil || status != "retired" {
		t.Fatalf("replay changed artifact feature state: %q %v", status, err)
	}
	legacyEnable.Status = "disabled"
	requireCode(t, current.SetWorkFeatureStatus(ctx, legacyEnable), "IDEMPOTENCY_CONFLICT")
	read, err := current.GetWorkArtifactRevision(ctx, legacy.Channel().Repo, historical.RevisionID)
	if err != nil || read.RevisionID != historical.RevisionID {
		t.Fatalf("retained revision: %+v %v", read, err)
	}
	history, err := current.ListWorkArtifactLinks(ctx, ListWorkArtifactLinksRequest{
		Collection: legacy.Channel().Repo, ProjectSlug: "retirement", ItemUUID: items[0], IncludeRemoved: true,
	})
	if err != nil || len(history) != 1 || history[0].LinkID != linked.LinkID || history[0].State != "removed" {
		t.Fatalf("retained artifact link: %+v %v", history, err)
	}
	replay, err := current.RegisterWorkArtifact(ctx, request)
	if err != nil || replay.RevisionID != historical.RevisionID {
		t.Fatalf("historical receipt replay: %+v %v", replay, err)
	}
	request.ReportLocator = "https://reports.invalid/changed"
	_, err = current.RegisterWorkArtifact(ctx, request)
	requireCode(t, err, "IDEMPOTENCY_CONFLICT")
	request.RequestID = uuid.NewString()
	_, err = current.RegisterWorkArtifact(ctx, request)
	requireCode(t, err, "FEATURE_RETIRED")
	_, err = current.PatchAdviceControl(ctx, new(bool), nil)
	requireCode(t, err, "FEATURE_RETIRED")
}
