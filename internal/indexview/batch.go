package indexview

import (
	"context"
	"encoding/json"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
)

const (
	MaxBatchItems   = 32
	BatchResultType = "cairn.pull-batch/1"
)

type BatchItem struct {
	PullArguments core.ExpandRequest `json:"pull_arguments"`
	RecordID      string             `json:"record_id"`
	Version       int                `json:"version"`
	Purpose       string             `json:"purpose,omitempty"`
}

type BatchRequest struct {
	BudgetBytes int         `json:"budget_bytes"`
	Items       []BatchItem `json:"items"`
}

type BatchEntry struct {
	Index            int             `json:"index"`
	RecordID         string          `json:"record_id"`
	Version          int             `json:"version"`
	Purpose          string          `json:"purpose,omitempty"`
	Status           string          `json:"status"`
	Code             string          `json:"code,omitempty"`
	FetchedVersion   int             `json:"fetched_version,omitempty"`
	FetchedBytes     int             `json:"fetched_bytes,omitempty"`
	CreditsRemaining *int            `json:"credits_remaining,omitempty"`
	BytesRemaining   *int            `json:"bytes_remaining,omitempty"`
	Expansion        *core.Expansion `json:"expansion,omitempty"`
}

type BatchResult struct {
	Schema      string       `json:"schema"`
	BudgetBytes int          `json:"budget_bytes"`
	UsedBytes   int          `json:"used_bytes"`
	Items       []BatchEntry `json:"items"`
}

type BatchOptions struct {
	// MaxBudgetBytes caps the caller-stated aggregate budget (reader ceiling).
	MaxBudgetBytes int
	// Measure returns the complete serialized size of a candidate result,
	// including any outer envelope and trailing newline. Nil measures the
	// BatchResult JSON plus one newline.
	Measure func(BatchResult) (int, error)
}

type BatchPull func(context.Context, core.ExpandRequest) (core.Expansion, error)

func canonicalUUID(value string) bool {
	parsed, err := uuid.Parse(value)
	return err == nil && parsed != uuid.Nil && parsed.String() == value
}

func ValidateBatch(req BatchRequest, maxBudget int) error {
	if maxBudget <= 0 {
		maxBudget = 1000000
	}
	if req.BudgetBytes < 256 || req.BudgetBytes > maxBudget {
		return invalid("budget_bytes requires 256 through the configured reader ceiling")
	}
	if len(req.Items) == 0 || len(req.Items) > MaxBatchItems {
		return invalid("pull batch requires 1 to 32 items")
	}
	requests := map[string]bool{}
	for _, item := range req.Items {
		args := item.PullArguments
		if !canonicalUUID(item.RecordID) || !canonicalUUID(args.RequestID) || !canonicalUUID(args.ReceiptID) || !canonicalUUID(args.Handle) || item.Version < 1 || len(item.Purpose) > 512 {
			return invalid("each batch item requires a canonical record, request, receipt and handle UUID, a positive expected version and a purpose of at most 512 bytes")
		}
		if requests[args.RequestID] {
			return invalid("batch pull_arguments request IDs must be distinct")
		}
		requests[args.RequestID] = true
	}
	return nil
}

// RunBatch executes ordinary authenticated expansions sequentially under one
// stated aggregate output budget. Every requested item is named in the
// result. A complete expansion unit (including competing positions, spans
// and source openings) is emitted only whole; a fetched unit that cannot
// fit reports fetched_not_emitted with the receipt credit it spent, never
// as delivered. No bodies are cached between items.
func RunBatch(ctx context.Context, req BatchRequest, opts BatchOptions, pull BatchPull) (BatchResult, error) {
	if pull == nil {
		return BatchResult{}, invalid("pull batch requires an expansion transport")
	}
	if err := ValidateBatch(req, opts.MaxBudgetBytes); err != nil {
		return BatchResult{}, err
	}
	measure := opts.Measure
	if measure == nil {
		measure = func(result BatchResult) (int, error) {
			encoded, err := json.Marshal(result)
			return len(encoded) + 1, err
		}
	}
	result := BatchResult{Schema: BatchResultType, BudgetBytes: req.BudgetBytes, Items: make([]BatchEntry, len(req.Items))}
	for i, item := range req.Items {
		result.Items[i] = BatchEntry{Index: i, RecordID: item.RecordID, Version: item.Version, Purpose: item.Purpose, Status: "not_attempted"}
	}
	syncUsed := func() (int, error) {
		result.UsedBytes = 0
		size, err := measure(result)
		if err != nil {
			return 0, err
		}
		for {
			result.UsedBytes = size
			next, err := measure(result)
			if err != nil {
				return 0, err
			}
			if next == size {
				return next, nil
			}
			size = next
		}
	}
	skeletonSize, err := syncUsed()
	if err != nil {
		return BatchResult{}, err
	}
	if skeletonSize > req.BudgetBytes {
		return BatchResult{}, &core.Error{Code: "BUDGET_REFUSED", Message: "batch status skeleton exceeds the stated aggregate budget; no pull was attempted"}
	}
	// Reserve room for any non-delivered status fields before spending a pull so
	// refused, mismatch, or fetched_not_emitted entries never overshoot BudgetBytes.
	fitsNonDelivered := func(i int) (bool, error) {
		saved := result.Items[i]
		savedUsed := result.UsedBytes
		defer func() {
			result.Items[i] = saved
			result.UsedBytes = savedUsed
		}()
		maxInt, code, fetchedVer, fetchedBytes := 10000000, "EXPANSION_BUDGET_EXCEEDED", max(saved.Version+1000, 1000), 10000000
		result.Items[i].Status = "fetched_version_mismatch"
		result.Items[i].Code = code
		result.Items[i].CreditsRemaining = &maxInt
		result.Items[i].BytesRemaining = &maxInt
		result.Items[i].FetchedVersion = fetchedVer
		result.Items[i].FetchedBytes = fetchedBytes
		size, err := syncUsed()
		if err != nil {
			return false, err
		}
		return size <= req.BudgetBytes, nil
	}
	for i, item := range req.Items {
		canTry, err := fitsNonDelivered(i)
		if err != nil {
			return BatchResult{}, err
		}
		if !canTry {
			break
		}
		entry := &result.Items[i]
		expansion, pullErr := pull(ctx, item.PullArguments)
		if pullErr != nil {
			entry.Status = "refused"
			entry.Code = core.Code(pullErr)
			if _, err := syncUsed(); err != nil {
				return BatchResult{}, err
			}
			if ctx.Err() != nil {
				break
			}
			continue
		}
		credits, bytesLeft := expansion.CreditsRemaining, expansion.BytesRemaining
		entry.CreditsRemaining, entry.BytesRemaining = &credits, &bytesLeft
		fetched := expansion.Selection.Record
		if fetched.RecordID != item.RecordID || fetched.Version != item.Version {
			entry.Status = "fetched_version_mismatch"
			entry.FetchedVersion = fetched.Version
			if _, err := syncUsed(); err != nil {
				return BatchResult{}, err
			}
			continue
		}
		encoded, err := json.Marshal(expansion)
		if err != nil {
			return BatchResult{}, err
		}
		entry.Status, entry.Expansion = "delivered", &expansion
		size, err := syncUsed()
		if err != nil {
			return BatchResult{}, err
		}
		if size > req.BudgetBytes {
			entry.Status, entry.Expansion, entry.FetchedBytes = "fetched_not_emitted", nil, len(encoded)
			if _, err := syncUsed(); err != nil {
				return BatchResult{}, err
			}
			continue
		}
	}
	if _, err := syncUsed(); err != nil {
		return BatchResult{}, err
	}
	return result, nil
}
