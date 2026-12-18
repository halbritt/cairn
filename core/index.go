package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type IndexEntry struct {
	// EntitiesOmitted counts associations retained on the source but omitted from this preview.
	EntitiesOmitted int                `json:"entities_omitted,omitempty" cbor:"entities_omitted,omitempty"`
	Conflicts       []AdvisoryConflict `json:"conflicts,omitempty" cbor:"conflicts,omitempty"`
	Entities        []EntityRef        `json:"entities,omitempty" cbor:"entities,omitempty"`
	Category        string             `json:"category,omitempty" cbor:"category,omitempty"`
	RecordID        string             `json:"record_id"`
	Version         int                `json:"version"`
	Class           string             `json:"class"`
	Kind            string             `json:"kind"`
	Summary         string             `json:"summary"`
	BodySHA256      string             `json:"body_sha256"`
	// SummarySpan excludes the summary's synthetic omission markers.
	SummarySpan *ByteSpanRequest `json:"summary_span,omitempty" cbor:"summary_span,omitempty"`
	// MatchSpan addresses the complete passage scored by the local model.
	// It is a discovery hint, not evidence that this source answers the query.
	MatchSpan *ByteSpanRequest `json:"match_span,omitempty" cbor:"match_span,omitempty"`
}

// BrowsePage addresses eligible optional candidates in this call's ordering.
// Each call reads current state; offsets do not identify a retained snapshot.
type BrowsePage struct {
	Offset     int  `json:"offset" cbor:"offset"`
	NextOffset *int `json:"next_offset,omitempty" cbor:"next_offset,omitempty"`
}

type IndexHandle struct {
	RecordID string `json:"record_id"`
	Version  int    `json:"version"`
	Handle   string `json:"handle"`
}
type IndexResult struct {
	ExpansionReader  string        `json:"expansion_reader,omitempty"`
	Package          Package       `json:"package"`
	Handles          []IndexHandle `json:"handles"`
	ExpiresAt        time.Time     `json:"expires_at"`
	CreditsRemaining int           `json:"credits_remaining"`
	BytesRemaining   int           `json:"bytes_remaining"`
	Window           *RecallWindow `json:"window,omitempty"`
}

func indexEntry(r Record) IndexEntry {
	summary := r.Body
	if len(summary) > 160 {
		summary = summary[:160]
		for !utf8.ValidString(summary) {
			summary = summary[:len(summary)-1]
		}
	}
	sum := sha256.Sum256([]byte(r.Body))
	return IndexEntry{Entities: r.Entities, RecordID: r.RecordID, Version: r.Version, Class: r.Class, Kind: r.Kind, Summary: summary, BodySHA256: hex.EncodeToString(sum[:])}
}
func packIndex(p SemanticPackage, candidates []candidate, evaluations map[string]*CandidateEvaluation, query string) (SemanticPackage, error) {
	return packIndexWithPositions(p, candidates, evaluations, query, nil)
}

func packIndexWithPositions(p SemanticPackage, candidates []candidate, evaluations map[string]*CandidateEvaluation, query string, positions map[string]int) (SemanticPackage, error) {
	if p.MemoryBudget != nil && p.MemoryBudget.InspectionPolicy != "" {
		return packInspectionIndexWithPositions(p, candidates, evaluations, query, positions)
	}
	return packIndexPassWithPositions(p, candidates, evaluations, query, nil, nil, positions)
}

func packIndexPass(p SemanticPackage, candidates []candidate, evaluations map[string]*CandidateEvaluation, query string, excluded map[string]bool, wholeCosts map[string]int) (SemanticPackage, error) {
	return packIndexPassWithPositions(p, candidates, evaluations, query, excluded, wholeCosts, nil)
}

func packIndexPassWithPositions(p SemanticPackage, candidates []candidate, evaluations map[string]*CandidateEvaluation, query string, excluded map[string]bool, wholeCosts map[string]int, positions map[string]int) (SemanticPackage, error) {
	inspection := p.MemoryBudget != nil && p.MemoryBudget.InspectionPolicy != ""
	protected := 0
	if inspection {
		budget := *p.MemoryBudget
		budget.MinPullBytes, budget.SkippedUnits = 0, 0
		budget.InspectionStatus = "no_candidates"
		p.MemoryBudget = &budget
		p.Omitted["WHOLE_PULL_BUDGET"] = 0
	}
	if p.AdvisoryConflicts {
		candidates = allocationUnits(candidates)
	} else {
		sortCandidates(candidates)
	}
	instructions := newInstructionBudget(&p)
	p.Index = []IndexEntry{}
	p.Selected = []Selection{}
	optionalCost := 0
	seen := map[string]bool{}
	if positions == nil {
		positions = map[string]int{}
	} else {
		clear(positions)
	}
	optionalPosition, pageStopped := 0, false
	page, offsetReason := p.Browse, "BROWSE_OFFSET"
	if p.Page != nil {
		page, offsetReason = p.Page, "PAGE_OFFSET"
	}
	if page != nil {
		page = &BrowsePage{Offset: page.Offset}
		if p.Page != nil {
			p.Page = page
		} else {
			p.Browse = page
		}
		p.Omitted[offsetReason] = 0
	}
	previews := newPreviewer(query, p.Ranking)
	var gaps []rankGap
	if p.IDF != nil && p.IDF.Ranked != nil {
		gaps = p.IDF.Ranked.Gaps
	}
	for rank, next := 0, 0; next <= len(candidates); rank++ {
		if len(gaps) > 0 && gaps[0].At == rank+1 {
			g := gaps[0]
			if err := g.apply(&p, optionalPosition); err != nil {
				return p, err
			}
			if inspection && protected == 0 && g.count() > g.Offset {
				p.MemoryBudget.InspectionStatus = "no_whole_fits"
			}
			optionalPosition += g.count()
			rank += g.count()
			gaps = gaps[1:]
		}
		if next == len(candidates) {
			if len(gaps) > 0 {
				return p, failure("INTEGRITY_FAILURE", "historical ranking gap outside candidate order")
			}
			break
		}
		c := candidates[next]
		next++
		e := evaluations[c.selection.Record.RecordID]
		e.Rank = rank + 1
		if c.selection.Mandatory {
			if _, err := instructions.admit(c.selection, e, p.Omitted); err != nil {
				return p, err
			}
			encoded, err := json.Marshal(c.selection)
			if err != nil {
				return p, err
			}
			e.Cost = len(encoded) + 1
			seen[indexEntry(c.selection.Record).BodySHA256] = true
			p.Selected = append(p.Selected, c.selection)
			e.Reason = "SELECTED"
			continue
		}
		members := unitMembers(c)
		omit := func(reason string) {
			for _, member := range members {
				evaluations[member.selection.Record.RecordID].Reason = reason
				p.Omitted[reason]++
			}
		}
		if page != nil {
			for _, member := range members {
				positions[member.selection.Record.RecordID] = optionalPosition
			}
			optionalPosition++
			if optionalPosition <= page.Offset {
				omit(offsetReason)
				continue
			}
			if pageStopped {
				omit("OPTIONAL_BUDGET")
				continue
			}
		}
		if inspection && protected == 0 {
			p.MemoryBudget.InspectionStatus = "no_whole_fits"
		}
		// Only singleton units can defer their bodies. Equal text must
		// never erase an independently recorded conflict position.
		if c.bodies != nil && len(c.group) == 0 {
			// No single preview can fit the remaining handle charge. Once
			// outside the retained head, identical-body and budget decisions
			// need only the already computed digest.
			if page == nil && e.Rank > rankedHead && (len(p.Index) >= 100 || optionalCost+160 >= p.OptionalLimit) {
				if seen[e.Facts.BodySHA256] {
					omit("REDUNDANT")
				} else {
					omit("OPTIONAL_BUDGET")
				}
				continue
			}
			body, err := c.bodies.body(candidates[next-1:])
			if err != nil {
				return p, err
			}
			members[0].selection.Record.Body = body
		}
		entries := make([]IndexEntry, 0, len(members))
		cost := 0
		for _, member := range members {
			entry := indexEntry(member.selection.Record)
			entry.Conflicts = member.selection.Conflicts
			switch schemaIndexSummaryMode(p.Schema) {
			case IndexSummaryPreviewSpan:
				var span ByteSpanRequest
				entry.Summary, span = previews.preview(member.selection.Record.Body)
				if hit := evaluations[entry.RecordID].PassageHit; hit != nil && !member.literal {
					entry.Summary, span = passagePreview(member.selection.Record.Body, hit.Span)
					if member.selection.Record.Class != "C" && len(entry.Conflicts) == 0 {
						matched := hit.Span
						entry.MatchSpan = &matched
					}
				}
				if member.selection.Record.Class != "C" && span.Length > 0 && len(entry.Conflicts) == 0 {
					entry.SummarySpan = &span
				}
			case IndexSummaryExcerpt:
				entry.Summary, _ = previews.preview(member.selection.Record.Body)
			}
			entry.Category = member.selection.Category
			encoded, err := json.Marshal(entry)
			if err != nil {
				return p, err
			}
			// Each position gets its own opaque handle outside the semantic seal.
			e := evaluations[entry.RecordID]
			e.Rank, e.Cost = rank+1, len(encoded)+160
			cost += e.Cost
			entries = append(entries, entry)
		}
		// Equal text does not erase the independently recorded dissent.
		if len(c.group) == 0 && seen[entries[0].BodySHA256] {
			omit("REDUNDANT")
			continue
		}
		// Keep the ranked source visible before spending its optional allowance
		// on fallible association metadata. Whole instructions and groups are unchanged.
		if p.Presentation == previewCompactV1 && optionalCost+cost > p.OptionalLimit && len(c.group) == 0 && len(entries) == 1 {
			entry := entries[0]
			if (entry.Class == "A" || entry.Class == "B") && len(entry.Conflicts) == 0 && len(entry.Entities) > 0 {
				entry.EntitiesOmitted, entry.Entities = len(entry.Entities), nil
				encoded, err := json.Marshal(entry)
				if err != nil {
					return p, err
				}
				compactCost := len(encoded) + 160
				// Use empty-page fit here so the normal pager can defer an
				// entry that cannot fit the remaining room on this page.
				if compactCost < cost && compactCost <= p.OptionalLimit {
					entries[0], cost = entry, compactCost
					evaluations[entry.RecordID].Cost = compactCost
				}
			}
		}
		if len(p.Index)+len(entries) > 100 || optionalCost+cost > p.OptionalLimit {
			omit("OPTIONAL_BUDGET")
			if page != nil && cost <= p.OptionalLimit && len(entries) <= 100 {
				position := positions[entries[0].RecordID]
				page.NextOffset = &position
				pageStopped = true
			}
			continue
		}
		// Conflict groups contain only A/B positions; instruction policy still
		// applies to standalone optional C records.
		var priorUsage instructionUsage
		if instructions != nil {
			priorUsage = instructions.used[c.selection.Category]
		}
		if admitted, err := instructions.admit(c.selection, e, p.Omitted); err != nil {
			return p, err
		} else if !admitted {
			continue
		}
		if inspection && protected == 0 {
			id := entries[0].RecordID
			wholeCost, ok := wholeCosts[id]
			if !ok {
				positions := make([]Selection, 0, len(members)-1)
				for _, member := range members[1:] {
					positions = append(positions, member.selection)
				}
				_, _, payload := wholeExpansionPayload(members[0].selection, positions)
				encoded, err := json.Marshal(payload)
				if err != nil {
					return p, err
				}
				wholeCost, err = expansionMemoryCost(encoded, p.MemoryBudget)
				if err != nil {
					return p, err
				}
				wholeCosts[id] = wholeCost
			}
			p.MemoryBudget.MinPullBytes = wholeCost
			p.MemoryBudget.InspectionStatus = "ready"
			trial := p
			trial.Index = entries
			trial = discoveryStatus(withEntitySchema(trial))
			indexCost, err := indexMemoryCost(trial)
			if err != nil {
				return p, err
			}
			if excluded[id] || wholeCost > expansionLimit(trial) || indexCost > indexMemoryRoom(trial) {
				p.MemoryBudget.MinPullBytes = 0
				p.MemoryBudget.InspectionStatus = "no_whole_fits"
				p.MemoryBudget.SkippedUnits++
				omit("WHOLE_PULL_BUDGET")
				if instructions != nil {
					instructions.used[c.selection.Category] = priorUsage
				}
				continue
			}
			protected = len(entries)
		}
		if c.bodies != nil && len(c.group) == 0 {
			// Boundary expansion consults only selected bodies.
			candidates[next-1].selection.Record.Body = members[0].selection.Record.Body
		}
		p.Index = append(p.Index, entries...)
		optionalCost += cost
		for _, entry := range entries {
			seen[entry.BodySHA256] = true
			evaluations[entry.RecordID].Reason = "INDEXED"
		}
	}
	p = withEntitySchema(p)
	for {
		if len(p.Index) == 0 && len(p.Selected) == 0 && (!inspection || p.MemoryBudget.InspectionStatus != "no_whole_fits") {
			p.Status = "SCOPE_EMPTY"
		}
		p = discoveryStatus(p)
		cost, err := indexMemoryCost(p)
		if err != nil {
			return p, err
		}
		if cost <= indexMemoryRoom(p) {
			break
		}
		if len(p.Index) == 0 {
			return p, failure("BUDGET_REFUSED", "mandatory bootstrap and index envelope exceed input room")
		}
		if inspection && len(p.Index) == protected {
			return p, errInspectionTargetDoesNotFit
		}
		e := p.Index[len(p.Index)-1]
		if page != nil {
			position := positions[e.RecordID]
			page.NextOffset = &position
		}
		key := conflictKey(e.Conflicts)
		for {
			last := p.Index[len(p.Index)-1]
			evaluations[last.RecordID].Reason = "TOTAL_BUDGET"
			p.Index = p.Index[:len(p.Index)-1]
			p.Omitted["TOTAL_BUDGET"]++
			if key == "" || len(p.Index) == 0 || conflictKey(p.Index[len(p.Index)-1].Conflicts) != key {
				break
			}
		}
	}
	if page != nil && page.NextOffset != nil && len(p.Index) == 0 && !inspection {
		return p, failure("BUDGET_REFUSED", "index page cannot fit a preview; increase available input room")
	}
	return expandPreviewBoundaries(p, candidates, evaluations)
}
func createIndexSession(ctx context.Context, tx pgx.Tx, id string, p SemanticPackage, reader string, window *recallWindowState) error {
	cost, err := indexMemoryCost(p)
	if err != nil {
		return err
	}
	budget := min(expansionLimit(p), max(0, memoryRoom(p)-cost))
	if budget < minPullBytes(p) {
		return failure("BUDGET_REFUSED", "index cannot preserve the requested pull allowance")
	}
	windowID := ""
	if window != nil {
		windowID = window.id
	}
	if _, err = tx.Exec(ctx, `INSERT INTO cairn.index_session(receipt_id,remaining_bytes,expansion_reader,window_id) VALUES($1,$2,NULLIF($3,''),NULLIF($4,'')::uuid)`, id, budget, reader, windowID); err != nil {
		return err
	}
	if window != nil {
		if err := debitRecallWindow(ctx, tx, window, id, "index", cost); err != nil {
			return err
		}
	}
	// Match the compiler's stable lifecycle lock order, independent of rank.
	entries := append([]IndexEntry{}, p.Index...)
	sortIndexEntries(entries)
	for _, entry := range entries {

		if _, err = tx.Exec(ctx, `INSERT INTO cairn.index_handle(handle,receipt_id,record_id,version) VALUES($1,$2,$3,$4)`, uuid.NewString(), id, entry.RecordID, entry.Version); err != nil {
			return err
		}
	}
	return nil
}
func (s *Store) Index(ctx context.Context, req CompileRequest, dest Destination) (IndexResult, error) {
	req.Mode = "index"
	p, err := s.Compile(ctx, req, dest)
	if err != nil {
		return IndexResult{}, err
	}
	result := IndexResult{}
	tx, err := s.begin(ctx)
	if err != nil {
		return result, err
	}
	defer tx.Rollback(ctx)
	if err = s.receiptAccess(ctx, tx, p.ReceiptID); err != nil {
		return result, err
	}
	if err = receiptDeliveryCurrent(ctx, tx, p.ReceiptID); err != nil {
		return result, err
	}
	result, err = readIndex(ctx, tx, p)
	if err != nil {
		return result, err
	}
	return result, tx.Commit(ctx)
}

func readIndex(ctx context.Context, tx pgx.Tx, p Package) (IndexResult, error) {
	result := IndexResult{Package: p, Handles: []IndexHandle{}}
	if err := tx.QueryRow(ctx, `SELECT expires_at,credits,remaining_bytes,COALESCE(expansion_reader,'') FROM cairn.index_session WHERE receipt_id=$1`, p.ReceiptID).Scan(&result.ExpiresAt, &result.CreditsRemaining, &result.BytesRemaining, &result.ExpansionReader); err != nil {
		return result, err
	}
	rows, err := tx.Query(ctx, `SELECT record_id::text,version,handle::text FROM cairn.index_handle WHERE receipt_id=$1 ORDER BY record_id`, p.ReceiptID)
	if err != nil {
		return result, err
	}
	result.Handles, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (IndexHandle, error) {
		var h IndexHandle
		err := row.Scan(&h.RecordID, &h.Version, &h.Handle)
		return h, err
	})
	if err != nil {
		return result, err
	}
	result.Window, err = recallWindowForReceipt(ctx, tx, p.ReceiptID)
	if err != nil {
		return result, err
	}
	if result.Window != nil {
		result.Package.Window = result.Window
	}
	return result, nil
}

type ExpandRequest struct {
	RequestID    string           `json:"request_id"`
	ReceiptID    string           `json:"receipt_id"`
	Handle       string           `json:"handle"`
	Span         *ByteSpanRequest `json:"span,omitempty"`
	OpeningBytes int              `json:"opening_bytes,omitempty"`
	Force        bool             `json:"force,omitempty"`
}

// NoteSpan is partial source text; SourceSHA256 identifies the full indexed body.
type NoteSpan struct {
	ByteSpan
	SourceSHA256 string `json:"source_sha256"`
}

type Expansion struct {
	Competing        []Selection   `json:"competing,omitempty"`
	Selection        Selection     `json:"selection"`
	CreditsRemaining int           `json:"credits_remaining"`
	BytesRemaining   int           `json:"bytes_remaining"`
	Span             *NoteSpan     `json:"span,omitempty"`
	SourceOpening    *ByteSpan     `json:"source_opening,omitempty"`
	Window           *RecallWindow `json:"window,omitempty"`
}

type expansionState struct {
	spanContext        string
	memoryBudget       *MemoryBudget
	competing          []Selection
	selection          Selection
	credits, remaining int
	window             *recallWindowState
}

// Both body and evidence pulls recheck this state before idempotency lookup.
func (s *Store) prepareExpansion(ctx context.Context, tx pgx.Tx, req ExpandRequest, dest Destination, state *expansionState) error {
	var selection Selection
	var credits, remaining int
	if err := s.expansionAccess(ctx, tx, req.ReceiptID); err != nil {
		return err
	}
	if err := receiptDeliveryCurrent(ctx, tx, req.ReceiptID); err != nil {
		return err
	}
	var expires, now time.Time
	var windowID *string
	err := tx.QueryRow(ctx, `SELECT expires_at,credits,remaining_bytes,clock_timestamp(),window_id::text FROM cairn.index_session WHERE receipt_id=$1 FOR UPDATE`, req.ReceiptID).Scan(&expires, &credits, &remaining, &now, &windowID)
	if errors.Is(err, pgx.ErrNoRows) {
		return failure("STALE_HANDLE", "no expansion session for receipt")
	}
	if err != nil {
		return err
	}
	if !expires.After(now) {
		return failure("STALE_HANDLE", "index expired; retrieve a fresh index")
	}
	if err = receiptPayloadAvailable(ctx, tx, req.ReceiptID); err != nil {
		return err
	}
	var body []byte
	var original SemanticPackage
	var storedSeal string
	if err = tx.QueryRow(ctx, `SELECT semantic_body,seal FROM cairn.retrieval_receipt WHERE receipt_id=$1`, req.ReceiptID).Scan(&body, &storedSeal); err != nil {
		return err
	}
	if err = decodeSemanticPackage(body, &original); err != nil {
		return err
	}
	_, seal, err := sealPackage(original)
	if err != nil {
		return err
	}
	if seal != storedSeal {
		return failure("INTEGRITY_FAILURE", "indexed semantic bytes do not reproduce their seal")
	}
	if original.Mode != "index" || original.Destination != dest {
		return failure("AUTHORITY_DENIED", "expansion destination differs from indexed destination")
	}
	if err = validateMemoryBudget(original); err != nil {
		return err
	}
	if err = validatePresentation(original); err != nil {
		return err
	}
	var id string
	var version int
	if err = tx.QueryRow(ctx, `SELECT record_id::text,version FROM cairn.index_handle WHERE receipt_id=$1 AND handle=$2`, req.ReceiptID, req.Handle).Scan(&id, &version); errors.Is(err, pgx.ErrNoRows) {
		return failure("STALE_HANDLE", "handle is not part of this index")
	}
	if err != nil {
		return err
	}
	evaluations := map[string]*CandidateEvaluation{}
	// Keep the pulled record in a degraded scan window, so a newer unrelated
	// note cannot make it stale; the window adds its competing positions.
	_, candidates, err := s.collectCandidates(ctx, tx, CompileRequest{AdvisoryConflicts: original.AdvisoryConflicts, ExactRefs: original.ExactRefs, Context: original.Context, Scope: original.Scope, Purpose: original.Purpose, AvailableTokens: original.AvailableTokens, retain: []string{id}}, dest, evaluations)
	if err != nil {
		return err
	}
	currentMandatory := []Selection{}
	current := map[string]Selection{}
	found := false
	for _, c := range candidates {
		current[c.selection.Record.RecordID] = c.selection
		if c.selection.Mandatory {
			currentMandatory = append(currentMandatory, c.selection)
		}
		if c.selection.Record.RecordID == id && c.selection.Record.Version == version {
			selection = c.selection
			found = true
		}
	}
	if !found {
		return failure("STALE_HANDLE", "record version or eligibility changed; retrieve a fresh index")
	}
	// Reasons include query ranking, so compare only the semantic authority and
	// record facts when checking whether the mandatory bootstrap changed.
	if !sameSelectionFacts(original.Selected, currentMandatory) {
		return failure("STALE_HANDLE", "mandatory bootstrap changed; retrieve a fresh index")
	}
	indexed := map[string]IndexEntry{}
	for _, entry := range original.Index {
		indexed[entry.RecordID] = entry
	}
	check := func(position Selection) error {
		entry, ok := indexed[position.Record.RecordID]
		if !ok || position.Record.Version != entry.Version || indexEntry(position.Record).BodySHA256 != entry.BodySHA256 {
			return failure("INTEGRITY_FAILURE", "expanded body differs from indexed version")
		}
		if !sameAdvisoryConflicts(position.Conflicts, entry.Conflicts) {
			return failure("STALE_HANDLE", "competing positions changed; retrieve a fresh index")
		}
		return nil
	}
	if err = check(selection); err != nil {
		return err
	}
	companions := []Selection{}
	seen := map[string]bool{id: true}
	for _, group := range selection.Conflicts {
		for _, ref := range group.Members {
			if seen[ref.RecordID] {
				continue
			}
			seen[ref.RecordID] = true
			other, ok := current[ref.RecordID]
			if !ok || other.Record.Version != ref.Version || !sameAdvisoryConflicts(selection.Conflicts, other.Conflicts) {
				return failure("STALE_HANDLE", "competing positions changed; retrieve a fresh index")
			}
			if err = check(other); err != nil {
				return err
			}
			companions = append(companions, other)
		}
	}
	*state = expansionState{spanContext: original.SpanContext, memoryBudget: original.MemoryBudget, selection: selection, competing: companions, credits: credits, remaining: remaining}
	if windowID != nil {
		// Lock order is index_session then its window, everywhere.
		state.window, err = lockRecallWindow(ctx, tx, *windowID)
		if err != nil {
			return err
		}
	}
	return nil
}

// A designated ordinary reader can expand this index, but receipt ownership
// and all observation, inspection and execution operations remain unchanged.
func (s *Store) expansionAccess(ctx context.Context, tx pgx.Tx, id string) error {
	if err := validID(id); err != nil {
		return err
	}
	var owner, repo, reader string
	err := tx.QueryRow(ctx, `SELECT r.caller,r.scope->>'repo',COALESCE(i.expansion_reader,'')
		FROM cairn.retrieval_receipt r LEFT JOIN cairn.index_session i USING(receipt_id)
		WHERE r.receipt_id=$1`, id).Scan(&owner, &repo, &reader)
	if errors.Is(err, pgx.ErrNoRows) {
		return failure("NOT_FOUND", "receipt not found")
	}
	if err != nil {
		return err
	}
	if owner != s.channel.Principal && (reader != s.channel.Principal || s.channel.Instrumented || s.channel.Operator) {
		return failure("AUTHORITY_DENIED", "receipt does not authorize this expansion reader")
	}
	return s.checkRepo(repo)
}

func (s *Store) Expand(ctx context.Context, req ExpandRequest, dest Destination) (Expansion, error) {
	return s.ExpandForReader(ctx, req, dest, true)
}

// ExpandForReader enforces the transport reader's ability to retain a paired
// source opening. This declaration grants no authority and is not request intent:
// an unsupported read can be retried with the same UUID after upgrading its reader.
func (s *Store) ExpandForReader(ctx context.Context, req ExpandRequest, dest Destination, acceptsSourceOpening bool) (Expansion, error) {
	if req.OpeningBytes < 0 || req.OpeningBytes > 768 || (req.OpeningBytes != 0 && req.Span == nil) {
		return Expansion{}, failure("INVALID_REQUEST", "opening_bytes requires span and must be 0-768; zero uses receipt policy")
	}
	if req.Span != nil && (req.Span.Offset < 0 || req.Span.Offset >= 65536 || req.Span.Length <= 0 || req.Span.Length > 65536) {
		return Expansion{}, failure("INVALID_REQUEST", "note span requires byte offset 0-65535 and length 1-65536")
	}
	if err := validID(req.Handle); err != nil {
		return Expansion{}, err
	}
	var state expansionState
	guard := func(tx pgx.Tx) error {
		if err := s.prepareExpansion(ctx, tx, req, dest, &state); err != nil {
			return err
		}
		if !acceptsSourceOpening && req.Span != nil && req.Span.Offset > 0 && noteOpeningBytes(req, state.spanContext) > 0 {
			return failure("PROTOCOL_UNSUPPORTED", "this partial read requires a reader and relay that preserve source_opening; upgrade them or request the whole note")
		}
		return nil
	}
	return privileged(ctx, s, "expand", req.RequestID, struct {
		Request     ExpandRequest
		Destination Destination
	}{req, dest}, func(tx pgx.Tx) (Expansion, error) {
		selection, companions, payload := wholeExpansionPayload(state.selection, state.competing)
		credits, remaining := state.credits, state.remaining
		method := "authorized-body-pull/1"
		var span *NoteSpan
		var opening *ByteSpan
		if len(companions) > 0 {
			method = "authorized-advisory-group-pull/1"
		}
		if req.Span != nil {
			if selection.Record.Class == "C" || len(selection.Conflicts) > 0 {
				return Expansion{}, failure("INVALID_REQUEST", "instructions and competing positions require whole-body delivery; omit span")
			}
			body := []byte(selection.Record.Body)
			if req.Span.Offset >= len(body) {
				return Expansion{}, failure("INVALID_REQUEST", "span offset is outside the indexed note")
			}
			digest := sha256.Sum256(body)
			span = &NoteSpan{ByteSpan: selectByteSpan(body, *req.Span), SourceSHA256: hex.EncodeToString(digest[:])}
			openingBytes := noteOpeningBytes(req, state.spanContext)
			if openingBytes > 0 && req.Span.Offset > 0 {
				prefix := selectByteSpan(body, ByteSpanRequest{Offset: 0, Length: min(openingBytes, req.Span.Offset)})
				opening = &prefix
			}
			selection.Record.Body = ""
			payload = struct {
				Selection     Selection `json:"selection"`
				Span          *NoteSpan `json:"span"`
				SourceOpening *ByteSpan `json:"source_opening,omitempty"`
			}{selection, span, opening}
			method = "authorized-body-span-pull/1"
			if opening != nil {
				method = "authorized-body-span-opening-pull/1"
			}
		}
		encoded, err := json.Marshal(payload)
		if err != nil {
			return Expansion{}, err
		}
		cost, err := expansionMemoryCost(encoded, state.memoryBudget)
		if err != nil {
			return Expansion{}, err
		}
		if credits <= 0 || cost > remaining {
			return Expansion{}, failure("BUDGET_REFUSED", "expansion credits or remaining context bytes exhausted")
		}
		if state.window != nil && int64(cost) > state.window.remaining() {
			return Expansion{}, failure("BUDGET_REFUSED", "shared recall window allowance exhausted for this context window")
		}
		if _, err = tx.Exec(ctx, `UPDATE cairn.index_session SET credits=credits-1,remaining_bytes=remaining_bytes-$2 WHERE receipt_id=$1`, req.ReceiptID, cost); err != nil {
			return Expansion{}, err
		}
		var windowReport *RecallWindow
		if state.window != nil {
			if err := debitRecallWindow(ctx, tx, state.window, req.ReceiptID, "expand", cost); err != nil {
				return Expansion{}, err
			}
			windowReport = state.window.report()
		}

		positions := append([]Selection{selection}, companions...)
		slices.SortFunc(positions, func(a, b Selection) int { return strings.Compare(a.Record.RecordID, b.Record.RecordID) })
		for _, position := range positions {
			if _, err = tx.Exec(ctx, `INSERT INTO cairn.usage_observation(observation_id,receipt_id,record_id,version,signal,witness,method) VALUES($1,$2,$3,$4,'expanded','instrumented',$5)`, uuid.NewString(), req.ReceiptID, position.Record.RecordID, position.Record.Version, method); err != nil {
				return Expansion{}, err
			}
		}
		if err := s.captureEmittedSource(ctx, tx, state.selection, req.Span, dest); err != nil {
			return Expansion{}, err
		}
		for _, companion := range state.competing {
			if err := s.captureEmittedSource(ctx, tx, companion, nil, dest); err != nil {
				return Expansion{}, err
			}
		}
		return Expansion{Selection: selection, Competing: companions, CreditsRemaining: credits - 1, BytesRemaining: remaining - cost, Span: span, SourceOpening: opening, Window: windowReport}, nil
	}, guard)
}
func sameSelectionFacts(a, b []Selection) bool {
	normalize := func(input []Selection) []Selection {
		out := append([]Selection{}, input...)
		for i := range out {
			out[i].Reason = ""
		}
		sortSelections(out)
		return out
	}
	aa, err := json.Marshal(normalize(a))
	if err != nil {
		return false
	}
	bb, err := json.Marshal(normalize(b))
	return err == nil && bytes.Equal(aa, bb)
}

func sortIndexEntries(entries []IndexEntry) {
	slices.SortFunc(entries, func(a, b IndexEntry) int { return strings.Compare(a.RecordID, b.RecordID) })
}
func sortSelections(entries []Selection) {
	slices.SortFunc(entries, func(a, b Selection) int { return strings.Compare(a.Record.RecordID, b.Record.RecordID) })
}

// InvalidateHandles is a restore-time fence. It must run before admitting agent
// traffic to a restored store; refreshing a retrieval creates a new session.
type InvalidateHandlesRequest struct {
	RequestID string `json:"request_id"`
	Reason    string `json:"reason"`
}
type InvalidatedHandles struct {
	Sessions int64 `json:"sessions"`
}

func (s *Store) InvalidateHandles(ctx context.Context, req InvalidateHandlesRequest) (InvalidatedHandles, error) {
	if !s.channel.Operator || s.channel.Repo != "" {
		return InvalidatedHandles{}, failure("AUTHORITY_DENIED", "restore fencing requires an unscoped operator channel")
	}
	if err := reasonValid(req.Reason); err != nil {
		return InvalidatedHandles{}, err
	}
	return mutate(ctx, s, "invalidate-handles", req.RequestID, req, func(tx pgx.Tx) (InvalidatedHandles, error) {
		tag, err := tx.Exec(ctx, `UPDATE cairn.index_session SET expires_at=clock_timestamp() WHERE expires_at>clock_timestamp()`)
		return InvalidatedHandles{tag.RowsAffected()}, err
	})
}

// Missing sessions are body packages. Every index receipt has a session created
// in its compilation transaction; expiry also prevents a new launch claim.
func indexSessionCurrent(ctx context.Context, tx pgx.Tx, id string) error {
	var expired bool
	err := tx.QueryRow(ctx, `SELECT expires_at<=clock_timestamp() FROM cairn.index_session WHERE receipt_id=$1`, id).Scan(&expired)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if expired {
		return failure("STALE_HANDLE", "index expired; retrieve a fresh index")
	}
	return nil
}
