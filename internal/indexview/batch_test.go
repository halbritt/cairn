package indexview

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
)

func batchItem(body string) (BatchItem, core.Expansion) {
	recordID := uuid.NewString()
	item := BatchItem{
		PullArguments: core.ExpandRequest{RequestID: uuid.NewString(), ReceiptID: uuid.NewString(), Handle: uuid.NewString()},
		RecordID:      recordID, Version: 1,
	}
	expansion := core.Expansion{
		Selection:        core.Selection{Record: core.Record{RecordID: recordID, Version: 1, Class: "A", Draft: core.Draft{Kind: "note", Body: body, Scope: core.Scope{Repo: "r", TaskID: "t", RunID: "u"}, ClaimType: "self"}}},
		CreditsRemaining: 3, BytesRemaining: 1000,
	}
	return item, expansion
}

func TestRunBatchDeliversWithinBudgetAndNamesEveryItem(t *testing.T) {
	one, oneExp := batchItem("first body")
	two, _ := batchItem("second body")
	byHandle := map[string]core.Expansion{one.PullArguments.Handle: oneExp}
	pull := func(_ context.Context, args core.ExpandRequest) (core.Expansion, error) {
		if exp, ok := byHandle[args.Handle]; ok {
			return exp, nil
		}
		return core.Expansion{}, &core.Error{Code: "STALE_HANDLE", Message: "gone"}
	}
	result, err := RunBatch(context.Background(), BatchRequest{BudgetBytes: 100000, Items: []BatchItem{one, two}}, BatchOptions{}, pull)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Items) != 2 || result.Items[0].Status != "delivered" || result.Items[1].Status != "refused" || result.Items[1].Code != "STALE_HANDLE" {
		t.Fatalf("items: %+v", result.Items)
	}
}

func TestRunBatchFetchedNotEmittedReportsSpentCredit(t *testing.T) {
	small, smallExp := batchItem("small")
	big, bigExp := batchItem(strings.Repeat("big body text ", 400))
	expansions := map[string]core.Expansion{small.PullArguments.Handle: smallExp, big.PullArguments.Handle: bigExp}
	pull := func(_ context.Context, args core.ExpandRequest) (core.Expansion, error) {
		return expansions[args.Handle], nil
	}
	// Size the budget so the skeleton plus the small item fits but the big one cannot.
	full, err := RunBatch(context.Background(), BatchRequest{BudgetBytes: 1000000, Items: []BatchItem{small}}, BatchOptions{}, pull)
	if err != nil {
		t.Fatal(err)
	}
	budget := full.UsedBytes + 2000
	result, err := RunBatch(context.Background(), BatchRequest{BudgetBytes: budget, Items: []BatchItem{small, big}}, BatchOptions{}, pull)
	if err != nil {
		t.Fatal(err)
	}
	if result.Items[0].Status != "delivered" {
		t.Fatalf("small item: %+v", result.Items[0])
	}
	got := result.Items[1]
	if got.Status != "fetched_not_emitted" || got.Expansion != nil || got.FetchedBytes == 0 || got.CreditsRemaining == nil || *got.CreditsRemaining != 3 {
		t.Fatalf("fetched_not_emitted must name spent credit without a body: %+v", got)
	}
	if result.UsedBytes > budget {
		t.Fatalf("used %d exceeds budget %d", result.UsedBytes, budget)
	}
}

func TestRunBatchRefusesSkeletonBeforeAnyPull(t *testing.T) {
	items := []BatchItem{}
	for i := 0; i < 32; i++ {
		item, _ := batchItem("x")
		item.Purpose = strings.Repeat("p", 512)
		items = append(items, item)
	}
	calls := 0
	_, err := RunBatch(context.Background(), BatchRequest{BudgetBytes: 256, Items: items}, BatchOptions{}, func(_ context.Context, _ core.ExpandRequest) (core.Expansion, error) {
		calls++
		return core.Expansion{}, nil
	})
	if err == nil || core.Code(err) != "BUDGET_REFUSED" || calls != 0 {
		t.Fatalf("skeleton refusal: err=%v calls=%d", err, calls)
	}
}

func TestRunBatchVersionMismatchAndValidation(t *testing.T) {
	item, exp := batchItem("body")
	exp.Selection.Record.Version = 2
	result, err := RunBatch(context.Background(), BatchRequest{BudgetBytes: 100000, Items: []BatchItem{item}}, BatchOptions{}, func(_ context.Context, _ core.ExpandRequest) (core.Expansion, error) {
		return exp, nil
	})
	if err != nil || result.Items[0].Status != "fetched_version_mismatch" || result.Items[0].Expansion != nil || result.Items[0].FetchedVersion != 2 {
		t.Fatalf("mismatch: %+v %v", result.Items, err)
	}
	if _, err := RunBatch(context.Background(), BatchRequest{BudgetBytes: 10, Items: []BatchItem{item}}, BatchOptions{}, nil); core.Code(err) != "INVALID_REQUEST" {
		t.Fatalf("validation: %v", err)
	}
	encoded, _ := json.Marshal(item)
	if !strings.Contains(string(encoded), "pull_arguments") {
		t.Fatalf("batch item wire form: %s", encoded)
	}
}
