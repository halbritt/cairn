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

func TestRunBatchStrictAggregateBudgetIncludesStatusAndUsedBytesDigits(t *testing.T) {
	first, firstExp := batchItem(strings.Repeat("a", 80))
	second, secondExp := batchItem(strings.Repeat("b", 400))
	items := []BatchItem{first, second}
	// Baseline permissive run gives delivered sizes; sweep budgets around the
	// skeleton, status metadata, and UsedBytes digit boundaries.
	full, err := RunBatch(context.Background(), BatchRequest{BudgetBytes: 100000, Items: items}, BatchOptions{}, func(_ context.Context, req core.ExpandRequest) (core.Expansion, error) {
		if req.Handle == first.PullArguments.Handle {
			return firstExp, nil
		}
		return secondExp, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	skeletonProbe, err := RunBatch(context.Background(), BatchRequest{BudgetBytes: 256, Items: []BatchItem{{RecordID: first.RecordID, Version: 1, PullArguments: first.PullArguments}}}, BatchOptions{}, func(_ context.Context, _ core.ExpandRequest) (core.Expansion, error) {
		return firstExp, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = skeletonProbe
	for _, outcome := range []string{"ok", "refused", "mismatch"} {
		seenStatus := false
		for budget := 256; budget <= full.UsedBytes+16; budget += 3 {
			res, err := RunBatch(context.Background(), BatchRequest{BudgetBytes: budget, Items: items}, BatchOptions{}, func(_ context.Context, req core.ExpandRequest) (core.Expansion, error) {
				switch outcome {
				case "refused":
					return core.Expansion{}, &core.Error{Code: "EXPANSION_BUDGET_EXCEEDED", Message: "refused"}
				case "mismatch":
					mismatch := firstExp
					mismatch.Selection.Record.RecordID = req.Handle
					mismatch.Selection.Record.Version = 99
					return mismatch, nil
				default:
					if req.Handle == first.PullArguments.Handle {
						return firstExp, nil
					}
					return secondExp, nil
				}
			})
			if err != nil {
				if core.Code(err) == "BUDGET_REFUSED" {
					continue
				}
				t.Fatalf("budget=%d outcome=%s err=%v", budget, outcome, err)
			}
			encoded, err := json.Marshal(res)
			if err != nil {
				t.Fatal(err)
			}
			if len(encoded)+1 > budget || res.UsedBytes != len(encoded)+1 {
				t.Fatalf("budget=%d outcome=%s overshot or mismeasured: wire=%d used=%d json=%s", budget, outcome, len(encoded)+1, res.UsedBytes, encoded)
			}
			for _, it := range res.Items {
				if (outcome == "ok" && it.Status == "fetched_not_emitted") ||
					(outcome == "refused" && it.Status == "refused") ||
					(outcome == "mismatch" && it.Status == "fetched_version_mismatch") {
					seenStatus = true
				}
			}
		}
		if !seenStatus {
			t.Fatalf("did not exercise outcome=%s under tight budgets", outcome)
		}
	}
}
