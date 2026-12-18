package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed schema/*.sql
var schemas embed.FS

type Store struct {
	pool              *pgxpool.Pool
	channel           Channel
	semanticRanker    SemanticRanker
	semanticRetriever SemanticRetriever
	session           *agentSessionChannel
	eventLockRepo     string
	// writer attributes ordinary memory writes of a base profile to one of its
	// registered sessions; see ForWriter.
	writer        *MemoryWriter
	compatibility CompatibilityPolicy
	// scanLimit replaces ScopedScanLimit for fixtures; zero keeps it.
	scanLimit int
}

// migrationVersion reads the numeric prefix of a schema file name, so a
// migration keeps its allocated version even while a sibling-numbered file
// has not landed yet. Unnumbered files keep the historical positional
// version (index+1, passed as fallback).
func migrationVersion(name string, fallback int) int {
	n := 0
	for _, r := range name {
		if r < '0' || r > '9' {
			break
		}
		n = n*10 + int(r-'0')
	}
	if n == 0 {
		return fallback
	}
	return n
}

func defaultMaxMigrationVersion() int {
	files, err := schemas.ReadDir("schema")
	if err != nil {
		return 0
	}
	maximum := 0
	for index, file := range files {
		if v := migrationVersion(file.Name(), index+1); v > maximum {
			maximum = v
		}
	}
	return maximum
}

func DefaultCompatibilityPolicy() CompatibilityPolicy {
	return CompatibilityPolicy{
		MaxMigrationVersion: defaultMaxMigrationVersion(),
		SupportedWorkFeatures: map[string]bool{
			"work-view/1":          true,
			"coordination-waits/1": true,
		},
	}
}

func (s *Store) WithCompatibilityPolicy(policy CompatibilityPolicy) *Store {
	s.compatibility = policy
	return s
}

// OpenWithCompatibility enables trusted host code to specify an explicit compatibility policy.
func OpenWithCompatibility(ctx context.Context, dsn string, channel Channel, policy CompatibilityPolicy) (*Store, error) {
	if strings.TrimSpace(channel.Principal) == "" || len(channel.Principal) > 256 {
		return nil, failure("AUTHORITY_DENIED", "trusted channel identity required")
	}
	if dsn == "" {
		return nil, failure("INVALID_REQUEST", "explicit database DSN required")
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, err
	}
	if err = pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, &Error{Code: "STORE_UNREACHABLE", Message: "cannot connect to the configured Cairn database", Cause: err}
	}
	s := &Store{pool: pool, channel: channel, compatibility: policy}
	if channel.Role != RoleInstaller {
		if err := s.checkCompatibility(ctx); err != nil {
			pool.Close()
			return nil, err
		}
	}
	return s, nil
}

// Open must be called by trusted host code. Agents must never receive the DSN
// or choose the Channel. The local CLI uses OS identity and testimony only.
func Open(ctx context.Context, dsn string, channel Channel) (*Store, error) {
	return OpenWithCompatibility(ctx, dsn, channel, DefaultCompatibilityPolicy())
}

// OpenWithSemanticRanker enables an optional host-owned scorer before the store
// is shared. The ordinary Open path remains independent of an embedding model.
func OpenWithSemanticRanker(ctx context.Context, dsn string, channel Channel, ranker SemanticRanker) (*Store, error) {
	s, err := Open(ctx, dsn, channel)
	if err == nil {
		s.semanticRanker = ranker
	}
	return s, err
}

// OpenWithSemanticRetriever enables a host-owned persistent index. It does not
// change access checks or grant the index authority over source eligibility.
func OpenWithSemanticRetriever(ctx context.Context, dsn string, channel Channel, retrieve SemanticRetriever) (*Store, error) {
	s, err := Open(ctx, dsn, channel)
	if err == nil {
		s.semanticRetriever = retrieve
	}
	return s, err
}
func (s *Store) Close() {
	if s.session == nil {
		s.pool.Close()
	}
}

func (s *Store) Channel() Channel {
	return s.channel
}

// CheckCompatibilityFloor verifies that the database has applied migrations up to minVersion.
func (s *Store) CheckCompatibilityFloor(ctx context.Context, minVersion int) error {
	var maxVersion int
	err := s.pool.QueryRow(ctx, `SELECT COALESCE(max(version), 0) FROM public.cairn_migration`).Scan(&maxVersion)
	if err != nil {
		return err
	}
	if maxVersion < minVersion {
		return failure("SCHEMA_MISMATCH", fmt.Sprintf("database schema version %d is below required floor %d", maxVersion, minVersion))
	}
	return nil
}

// Migrate requires installer credentials and a dedicated experimental database.
// Migrations and their checksums commit together; concurrent installers serialize.
func (s *Store) Migrate(ctx context.Context) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.Background())
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(728190041)`); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS public.cairn_migration (
        version integer PRIMARY KEY, digest bytea NOT NULL, applied_at timestamptz NOT NULL DEFAULT now())`); err != nil {
		return err
	}
	files, err := schemas.ReadDir("schema")
	if err != nil {
		return err
	}
	var newest int
	if err = tx.QueryRow(ctx, `SELECT COALESCE(max(version),0) FROM public.cairn_migration`).Scan(&newest); err != nil {
		return err
	}
	if newest > defaultMaxMigrationVersion() {
		return failure("SCHEMA_MISMATCH", "database is newer than this binary")
	}
	for index, file := range files {
		version := migrationVersion(file.Name(), index+1)
		contents, err := schemas.ReadFile("schema/" + file.Name())
		if err != nil {
			return err
		}
		digest := sha256.Sum256(contents)
		var existing []byte
		err = tx.QueryRow(ctx, `SELECT digest FROM public.cairn_migration WHERE version=$1`, version).Scan(&existing)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			if _, err = tx.Exec(ctx, string(contents)); err != nil {
				var pgErr *pgconn.PgError
				if errors.As(err, &pgErr) && pgErr.Code == "55P03" {
					return failure("TIMEOUT", fmt.Sprintf("migration %d waited too long for a table lock held by running work; nothing was changed. Retry when the store is quieter", version))
				}
				return err
			}
			if _, err = tx.Exec(ctx, `INSERT INTO public.cairn_migration(version,digest) VALUES($1,$2)`, version, digest[:]); err != nil {
				return err
			}
		case err != nil:
			return err
		case !bytes.Equal(existing, digest[:]):
			return failure("SCHEMA_MISMATCH", "migration checksum differs")
		}
	}
	return tx.Commit(ctx)
}

func (s *Store) checkCompatibility(ctx context.Context) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.Background())
	if err := s.checkCompatibilityTx(ctx, tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) effectivePolicy() CompatibilityPolicy {
	pol := s.compatibility
	if pol.MaxMigrationVersion == 0 {
		pol.MaxMigrationVersion = defaultMaxMigrationVersion()
	}
	if pol.SupportedWorkFeatures == nil {
		pol.SupportedWorkFeatures = DefaultCompatibilityPolicy().SupportedWorkFeatures
	}
	return pol
}

func (s *Store) checkCompatibilityTx(ctx context.Context, tx pgx.Tx) error {
	var migTableExists bool
	err := tx.QueryRow(ctx, `SELECT to_regclass('public.cairn_migration') IS NOT NULL`).Scan(&migTableExists)
	if err != nil {
		return err
	}
	if !migTableExists {
		return nil
	}
	policy := s.effectivePolicy()
	var maxVersion int
	err = tx.QueryRow(ctx, `SELECT COALESCE(max(version), 0) FROM public.cairn_migration`).Scan(&maxVersion)
	if err != nil {
		return err
	}
	if policy.MaxMigrationVersion > 0 && maxVersion > policy.MaxMigrationVersion {
		return failure("SCHEMA_MISMATCH", fmt.Sprintf("database schema version %d exceeds supported version %d", maxVersion, policy.MaxMigrationVersion))
	}
	if maxVersion >= 75 {
		var wfExists bool
		err = tx.QueryRow(ctx, `SELECT to_regclass('cairn.work_feature') IS NOT NULL`).Scan(&wfExists)
		if err != nil {
			return err
		}
		// Schema 079 installs the last of the retired writers' tables. Check
		// their obligations with the active-feature query on the transaction path.
		knownRetiredTables := wfExists && maxVersion >= 79
		if wfExists {
			query := `SELECT feature_name, true FROM cairn.work_feature WHERE status = 'active'`
			var args []any
			if knownRetiredTables && (!policy.SupportedWorkFeatures["work-artifacts/1"] || !policy.SupportedWorkFeatures["work-advice/1"] || !policy.SupportedWorkFeatures["next-turn-notices/1"]) {
				query += `
					UNION ALL SELECT 'work-artifacts/1', false
					WHERE $1 AND (EXISTS (` + activeWorkArtifactLinks + `) OR EXISTS (` + pendingAdviceArtifactActions + `))
					UNION ALL SELECT 'work-advice/1', false
					WHERE $2 AND (EXISTS (` + inFlightAdviceJobs + `) OR EXISTS (` + pendingAdviceProposals + `))
					UNION ALL SELECT 'next-turn-notices/1', false
					WHERE $3 AND (EXISTS (` + unsettledOrganicNotices + `) OR EXISTS (` + unfinishedOrganicAttempts + `))`
				args = []any{!policy.SupportedWorkFeatures["work-artifacts/1"], !policy.SupportedWorkFeatures["work-advice/1"], !policy.SupportedWorkFeatures["next-turn-notices/1"]}
			}
			rows, err := tx.Query(ctx, query, args...)
			if err != nil {
				return err
			}
			for rows.Next() {
				var featName string
				var active bool
				if err := rows.Scan(&featName, &active); err != nil {
					rows.Close()
					return err
				}
				if !policy.SupportedWorkFeatures[featName] {
					rows.Close()
					if active {
						return failure("SCHEMA_MISMATCH", fmt.Sprintf("active work feature %q is not supported by policy", featName))
					}
					return failure("SCHEMA_MISMATCH", fmt.Sprintf("required state for work feature %q is not supported by policy", featName))
				}
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return err
			}
			rows.Close()
		}

		for _, feat := range []string{"work-view/1", "work-artifacts/1", "coordination-waits/1", "next-turn-notices/1", "work-advice/1"} {
			if knownRetiredTables && (feat == "work-artifacts/1" || feat == "work-advice/1" || feat == "next-turn-notices/1") {
				continue
			}
			if !policy.SupportedWorkFeatures[feat] {
				count, reason, err := countRequiredWorkFeatureState(ctx, tx, feat)
				if err != nil {
					return err
				}
				if count > 0 {
					return failure("SCHEMA_MISMATCH", fmt.Sprintf("%s; feature %s is not supported by policy", reason, feat))
				}
			}
		}
	}
	return nil
}

func (s *Store) checkWorkSchemaFloorTx(ctx context.Context, tx pgx.Tx) error {
	var tableExists bool
	err := tx.QueryRow(ctx, `SELECT to_regclass('public.cairn_migration') IS NOT NULL`).Scan(&tableExists)
	if err != nil {
		return err
	}
	if !tableExists {
		return failure("SCHEMA_MISMATCH", "database schema version 0 is below required floor 75")
	}
	var maxVersion int
	err = tx.QueryRow(ctx, `SELECT COALESCE(max(version), 0) FROM public.cairn_migration`).Scan(&maxVersion)
	if err != nil {
		return err
	}
	if maxVersion < 75 {
		return failure("SCHEMA_MISMATCH", fmt.Sprintf("database schema version %d is below required floor 75", maxVersion))
	}
	return nil
}

// eventTransaction marks a transaction which will use the repository's event
// lock. Acquire it before verifying the bound session: ledger and handoff
// writers hold the event lock while updating other members' session summaries.
// The returned view borrows the pool and retains the original session fence.
func (s *Store) eventTransaction(repo string) *Store {
	view := *s
	view.eventLockRepo = repo
	return &view
}

func (s *Store) begin(ctx context.Context) (pgx.Tx, error) {
	return s.beginLevel(ctx, pgx.ReadCommitted)
}
func (s *Store) beginLevel(ctx context.Context, level pgx.TxIsoLevel) (pgx.Tx, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: level})
	if err != nil {
		return nil, err
	}
	witness := "testimony"
	if s.channel.Instrumented {
		witness = "instrumented"
	}
	_, err = tx.Exec(ctx, `SELECT set_config('cairn.caller',$1,true), set_config('cairn.witness',$2,true)`, s.channel.Principal, witness)
	if err != nil {
		tx.Rollback(context.Background())
		return nil, err
	}
	if err = restoreAdmission(ctx, tx); err != nil {
		tx.Rollback(context.Background())
		return nil, err
	}
	if s.channel.Role != RoleInstaller {
		if err = s.checkCompatibilityTx(ctx, tx); err != nil {
			tx.Rollback(context.Background())
			return nil, err
		}
	}
	if s.eventLockRepo != "" {
		// Restore fencing precedes the event lock throughout the event store.
		if _, err = retrievalGeneration(ctx, tx); err == nil {
			err = lock(ctx, tx, "agent-events:"+s.eventLockRepo)
		}
		if err != nil {
			tx.Rollback(context.Background())
			return nil, err
		}
	}
	if s.session != nil {
		a, checkErr := currentAgentSession(ctx, tx, s.session.Ref, s.session.Profile, s.channel.Repo, false, s.session.Destination)
		if checkErr == nil {
			checkErr = activeAgent(a)
		}
		if checkErr != nil {
			tx.Rollback(context.Background())
			return nil, checkErr
		}
	}
	if gate := commitGateFrom(ctx); gate != nil {
		return gatedTx{Tx: tx, gate: gate}, nil
	}
	return tx, nil
}

// One request lock covers lookup, effect and stored response. A lost response can
// be retried without repeating the effect; a different intent cannot reuse a key.
func mutate[T any](ctx context.Context, s *Store, operation, requestID string, request any, apply func(pgx.Tx) (T, error), guards ...func(pgx.Tx) error) (T, error) {
	return mutateWithReplayGuard(ctx, s, operation, requestID, request, nil, apply, guards...)
}

// A replay guard applies only to a retained, exact receipt. Fresh operations
// perform their own authorization in apply. Ordinary pre-receipt guards keep
// their existing behavior for operations that authorize both paths alike.
func mutateWithReplayGuard[T any](ctx context.Context, s *Store, operation, requestID string, request any, authorizeReplay func(pgx.Tx) error, apply func(pgx.Tx) (T, error), guards ...func(pgx.Tx) error) (T, error) {
	var zero T
	for attempt := 0; attempt < privilegedAttempts; attempt++ {
		result, err := mutateOnce(ctx, s, operation, requestID, request, pgx.ReadCommitted, authorizeReplay, apply, guards...)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || (pgErr.Code != "40P01" && !(pgErr.Code == "23505" && pgErr.ConstraintName == "mutation_request_pkey")) {
			return result, err
		}
		select {
		case <-ctx.Done():
			return zero, ctx.Err()
		case <-time.After(serializationBackoff(attempt)):
		}
	}
	return zero, failure("VERSION_CONFLICT", "serialization retry limit reached; retry the same request")
}

const privilegedAttempts = 8

func privileged[T any](ctx context.Context, s *Store, operation, requestID string, request any, apply func(pgx.Tx) (T, error), guards ...func(pgx.Tx) error) (T, error) {
	var zero T
	for attempt := 0; attempt < privilegedAttempts; attempt++ {
		result, err := mutateOnce(ctx, s, operation, requestID, request, pgx.Serializable, nil, apply, guards...)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || (pgErr.Code != "40001" && pgErr.Code != "40P01" &&
			!(pgErr.Code == "23505" && pgErr.ConstraintName == "mutation_request_pkey") &&
			!((pgErr.Code == "23001" || pgErr.Code == "23503") && pgErr.ConstraintName == "record_exposure_barrier_fkey")) {
			return result, err
		}
		select {
		case <-ctx.Done():
			return zero, ctx.Err()
		case <-time.After(serializationBackoff(attempt)):
		}
	}
	return zero, failure("VERSION_CONFLICT", "serialization retry limit reached; retry the same request")
}

// serializationBackoff spreads retries of conflicting transactions. Transactions
// that collided at the same moment would collide again on a fixed delay, so each
// waits a random time below a ceiling that doubles per attempt, from 10 to 400 ms.
func serializationBackoff(attempt int) time.Duration {
	ceiling := 400 * time.Millisecond
	if attempt < 6 {
		ceiling = min(ceiling, 10*time.Millisecond<<attempt)
	}
	return time.Millisecond + rand.N(ceiling)
}

func mutationDigest(requestID string, request any) ([sha256.Size]byte, error) {
	if err := validID(requestID); err != nil {
		return [sha256.Size]byte{}, err
	}
	canonical, err := json.Marshal(request)
	if err != nil {
		return [sha256.Size]byte{}, err
	}
	return sha256.Sum256(canonical), nil
}

func mutateOnce[T any](ctx context.Context, s *Store, operation, requestID string, request any, level pgx.TxIsoLevel, authorizeReplay func(pgx.Tx) error, apply func(pgx.Tx) (T, error), guards ...func(pgx.Tx) error) (T, error) {
	var zero T
	digest, err := mutationDigest(requestID, request)
	if err != nil {
		return zero, err
	}
	tx, err := s.beginLevel(ctx, level)
	if err != nil {
		return zero, err
	}
	defer tx.Rollback(context.Background())
	out, err := applyMutationTx(ctx, s, tx, operation, requestID, digest, authorizeReplay, apply, guards...)
	if err != nil {
		return zero, err
	}
	if err = tx.Commit(ctx); err != nil {
		return zero, err
	}
	return out, nil
}

// applyMutationTx binds the mutation receipt to the caller's transaction.
func applyMutationTx[T any](ctx context.Context, s *Store, tx pgx.Tx, operation, requestID string, digest [sha256.Size]byte, authorizeReplay func(pgx.Tx) error, apply func(pgx.Tx) (T, error), guards ...func(pgx.Tx) error) (T, error) {
	var zero T
	if err := lock(ctx, tx, "request:"+s.channel.Principal+":"+operation+":"+requestID); err != nil {
		return zero, err
	}
	// Disclosure mutations must recheck live authorization even when the
	// request has already committed and its original response is cached.
	for _, guard := range guards {
		if err := guard(tx); err != nil {
			return zero, err
		}
	}
	var previousDigest, response []byte
	var responseDeleted bool
	err := tx.QueryRow(ctx, `SELECT request_digest,response,payload_deleted_by IS NOT NULL OR ordinary_deleted FROM cairn.mutation_request WHERE caller=$1 AND operation=$2 AND request_id=$3`, s.channel.Principal, operation, requestID).Scan(&previousDigest, &response, &responseDeleted)
	if err == nil {
		if !bytes.Equal(previousDigest, digest[:]) {
			return zero, failure("IDEMPOTENCY_CONFLICT", "request UUID already used with different content")
		}
		if authorizeReplay != nil {
			if err := authorizeReplay(tx); err != nil {
				return zero, err
			}
		}
		if responseDeleted {
			return zero, failure("PAYLOAD_UNAVAILABLE", "the original response payload was excluded by deletion; the mutation remains committed")
		}
		var original T
		if err = json.Unmarshal(response, &original); err != nil {
			return zero, err
		}
		return original, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return zero, err
	}
	applied, err := apply(tx)
	if err != nil {
		return zero, err
	}
	response, err = json.Marshal(applied)
	if err != nil {
		return zero, err
	}
	_, err = tx.Exec(ctx, `INSERT INTO cairn.mutation_request(caller,operation,request_id,request_digest,response) VALUES($1,$2,$3,$4,$5)`, s.channel.Principal, operation, requestID, digest[:], response)
	if err != nil {
		return zero, err
	}
	return applied, nil
}

func lock(ctx context.Context, tx pgx.Tx, key string) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, key)
	return err
}

func (s *Store) Create(ctx context.Context, req CreateRequest) (Record, error) {
	return s.create(ctx, req, s.writeDestination())
}

// CreateForDestination is the API form of Create. The destination bounds the
// campaign a routed proposal may enter; it does not change an ordinary create.
func (s *Store) CreateForDestination(ctx context.Context, req CreateRequest, dest Destination) (Record, error) {
	if err := validEventDestination(dest); err != nil {
		return Record{}, err
	}
	return s.create(ctx, req, dest)
}

// writeDestination serves in-process callers, which have no API destination.
func (s *Store) writeDestination() Destination {
	// Request validation runs before any store state is used.
	if s != nil && s.session != nil {
		return s.session.Destination
	}
	return Destination{Name: "local", AllowLocal: true}
}

func (s *Store) create(ctx context.Context, req CreateRequest, dest Destination) (Record, error) {
	requested := req.Draft.Sensitivity
	req, err := s.normalizeCreateRequest(req)
	if err != nil {
		return Record{}, err
	}
	record, err := mutate(ctx, s, "create", req.RequestID, req, func(tx pgx.Tx) (Record, error) {
		stored := req
		stored.Draft.Sensitivity = "shareable"
		// A worker's durable guidance in an enrolled campaign becomes a proposal.
		if routed, err := s.routeCreateTx(ctx, tx, stored, dest); err != nil || routed != nil {
			if err != nil {
				return Record{}, err
			}
			return *routed, nil
		}
		return createRecordTx(ctx, tx, stored.Draft)
	})
	record, err = s.confirmRecord(ctx, record, err, dest)
	// An older client compares the returned sensitivity with the one it sent.
	// The note is stored shareable; the reply repeats the value the client named.
	if err == nil && requested != "" {
		record.Sensitivity, record.Draft.Sensitivity = requested, requested
	}
	return record, err
}

// normalizeCreateRequest keeps the historical form of the request, an empty
// sensitivity reading as local, so that a retry keeps its receipt digest. The
// value no longer decides anything: every note is stored shareable.
func (s *Store) normalizeCreateRequest(req CreateRequest) (CreateRequest, error) {
	if req.Draft.Sensitivity == "" {
		req.Draft.Sensitivity = "local"
	}
	if req.Draft.Sensitivity != "local" && req.Draft.Sensitivity != "shareable" {
		return req, failure("INVALID_REQUEST", "unknown sensitivity")
	}
	if err := s.checkRepo(req.Draft.Scope.Repo); err != nil {
		return req, err
	}
	if err := req.Draft.validate(); err != nil {
		return req, err
	}
	return req, nil
}

func createRecordTx(ctx context.Context, tx pgx.Tx, draft Draft) (Record, error) {
	if draft.AttemptID != "" {
		if err := lock(ctx, tx, "attempt:"+draft.AttemptID); err != nil {
			return Record{}, err
		}
	}
	// Every note is readable by every enrolled agent; the draft's sensitivity
	// is ignored (CAIRN-1152).
	id := uuid.NewString()
	if _, err := tx.Exec(ctx, `INSERT INTO cairn.memory_record(record_id,current_version,sensitivity) VALUES($1,1,'shareable')`, id); err != nil {
		return Record{}, err
	}
	return insertVersion(ctx, tx, id, 1, draft)
}

func (s *Store) Edit(ctx context.Context, req EditRequest) (Record, error) {
	return s.edit(ctx, req, s.writeDestination())
}

func (s *Store) EditForDestination(ctx context.Context, req EditRequest, dest Destination) (Record, error) {
	if err := validEventDestination(dest); err != nil {
		return Record{}, err
	}
	return s.edit(ctx, req, dest)
}

func (s *Store) edit(ctx context.Context, req EditRequest, dest Destination) (Record, error) {
	if err := validID(req.RecordID); err != nil {
		return Record{}, err
	}
	if err := req.Draft.validate(); err != nil {
		return Record{}, err
	}
	if req.ExpectedVersion < 1 {
		return Record{}, failure("INVALID_REQUEST", "expected_version must be positive")
	}
	record, err := privileged(ctx, s, "edit", req.RequestID, req, func(tx pgx.Tx) (Record, error) {
		old, err := readRecord(ctx, tx, req.RecordID)
		if err != nil {
			return Record{}, err
		}
		routing, err := s.routeEditTx(ctx, tx, req.RequestID, "edit", old, req.ExpectedVersion, req.Draft.Kind, req.Draft.Body, dest, func() string {
			description := "New body:\n\n" + req.Draft.Body
			if extra := draftMetadata(req.Draft); extra != "" {
				description += "\n\nDraft metadata: " + extra
			}
			return description
		})
		if err != nil {
			return Record{}, err
		}
		if routing != nil {
			// The reply names the unchanged target; it carries no record text.
			old.Body, old.Entities, old.Relations, old.Pins = "", nil, nil, nil
			old.Documentarian = routing
			return old, nil
		}
		return s.editVersion(ctx, tx, req)
	})
	return s.confirmRecord(ctx, record, err, dest)
}

func (s *Store) editVersion(ctx context.Context, tx pgx.Tx, req EditRequest) (Record, error) {
	return s.editVersionWithCitations(ctx, tx, req, nil)
}

// A nil citations argument preserves existing references, including degraded
// sources. An explicit list replaces them with newly checked source identities.
func (s *Store) editVersionWithCitations(ctx context.Context, tx pgx.Tx, req EditRequest, citations *[]EvidenceCitationRequest) (Record, error) {
	if req.Draft.AttemptID != "" {
		if err := lock(ctx, tx, "attempt:"+req.Draft.AttemptID); err != nil {
			return Record{}, err
		}
	}
	var version int
	err := tx.QueryRow(ctx, `SELECT current_version FROM cairn.memory_record WHERE record_id=$1 FOR UPDATE`, req.RecordID).Scan(&version)
	if errors.Is(err, pgx.ErrNoRows) {
		return Record{}, failure("NOT_FOUND", "record not found")
	}
	if err != nil {
		return Record{}, err
	}
	if version != req.ExpectedVersion {
		return Record{}, failure("VERSION_CONFLICT", fmt.Sprintf("current version is %d", version))
	}
	old, err := readRecord(ctx, tx, req.RecordID)
	if err != nil {
		return Record{}, err
	}
	if err = s.checkRepo(old.Scope.Repo); err != nil {
		return Record{}, err
	}
	if old.Class != "A" || old.Lifecycle != "active" {
		return Record{}, failure("AUTHORITY_DENIED", "ordinary edit requires an active A record; use an audited transition")
	}
	if old.Scope != req.Draft.Scope || !sameApplicability(old.Pins, req.Draft.Pins) {
		return Record{}, failure("AUTHORITY_DENIED", "scope changes require an authority path; exact scope is fixed in this slice")
	}
	// A sensitivity in the draft is accepted and ignored: every note is shareable.
	if _, err = tx.Exec(ctx, `UPDATE cairn.memory_record SET current_version=current_version+1 WHERE record_id=$1 AND current_version=$2`, req.RecordID, req.ExpectedVersion); err != nil {
		return Record{}, err
	}
	next, err := insertVersion(ctx, tx, req.RecordID, version+1, req.Draft)
	if err != nil {
		return Record{}, err
	}
	if citations == nil {
		_, err = tx.Exec(ctx, `INSERT INTO cairn.evidence_ref(record_id,version,evidence_id,cited_digest,cited_spans)
 SELECT record_id,$3,evidence_id,cited_digest,cited_spans FROM cairn.evidence_ref WHERE record_id=$1 AND version=$2`, req.RecordID, version, next.Version)
	} else if len(*citations) > 0 {
		err = linkEvidence(ctx, tx, next, nil, *citations)
	}
	return next, err
}

func insertVersion(ctx context.Context, tx pgx.Tx, id string, version int, draft Draft) (Record, error) {
	var err error
	draft.Entities, err = NormalizeEntities(draft.Entities)
	if err != nil {
		return Record{}, err
	}
	_, err = tx.Exec(ctx, `INSERT INTO cairn.record_version(record_id,version,kind,body,repo,task_id,run_id,attributed_producer,attempt_id,result_ref,claim_type,version_class)
        VALUES($1,$2,$3,$4,$5,$6,$7,$8,NULLIF($9,'')::uuid,$10,$11,(SELECT class FROM cairn.memory_record WHERE record_id=$1))`, id, version, draft.Kind, draft.Body, draft.Scope.Repo, draft.Scope.TaskID, draft.Scope.RunID, draft.AttributedProducer, draft.AttemptID, draft.ResultRef, draft.ClaimType)
	if err != nil {
		return Record{}, err
	}
	if draft.Pins != nil {
		if _, err = tx.Exec(ctx, `INSERT INTO cairn.record_applicability(record_id,version,pins) VALUES($1,$2,$3)`, id, version, draft.Pins); err != nil {
			return Record{}, err
		}
	}
	if len(draft.Entities) > 0 {
		if _, err = tx.Exec(ctx, `INSERT INTO cairn.record_entities(record_id,version,entities) VALUES($1,$2,$3)`, id, version, draft.Entities); err != nil {
			return Record{}, err
		}
	}
	if err = linkRelations(ctx, tx, id, version, draft); err != nil {
		return Record{}, err
	}
	if err = queueContradictions(ctx, tx, draft.AttemptID); err != nil {
		return Record{}, err
	}
	return readRecord(ctx, tx, id)
}

func queueContradictions(ctx context.Context, tx pgx.Tx, attemptID string) error {
	if attemptID == "" {
		return nil
	}
	_, err := tx.Exec(ctx, `INSERT INTO cairn.correction_docket(record_id,version,reason)
        SELECT record_id,version,'ATTRIBUTION_CONTRADICTED' FROM cairn.version_attribution
        WHERE attempt_id=$1 AND attribution_state='contradicted' ON CONFLICT DO NOTHING`, attemptID)
	return err
}

func readRecord(ctx context.Context, tx pgx.Tx, id string) (Record, error) {
	var r Record
	err := tx.QueryRow(ctx, `SELECT v.record_id::text,v.version,m.class,m.lifecycle,m.sensitivity,
        v.kind,v.body,v.repo,v.task_id,v.run_id,v.attributed_producer,COALESCE(v.attempt_id::text,''),v.result_ref,v.claim_type,
        v.observed_writer,v.witness,v.written_at,v.attribution_state
        FROM cairn.memory_record m JOIN cairn.version_attribution v ON v.record_id=m.record_id AND v.version=m.current_version
        WHERE m.record_id=$1`, id).Scan(&r.RecordID, &r.Version, &r.Class, &r.Lifecycle, &r.Sensitivity, &r.Kind, &r.Body, &r.Scope.Repo, &r.Scope.TaskID, &r.Scope.RunID, &r.AttributedProducer, &r.AttemptID, &r.ResultRef, &r.ClaimType, &r.ObservedWriter, &r.Witness, &r.WrittenAt, &r.AttributionState)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, failure("NOT_FOUND", "record not found")
	}
	if err == nil {
		pinErr := tx.QueryRow(ctx, `SELECT pins FROM cairn.record_applicability WHERE record_id=$1 AND version=$2`, id, r.Version).Scan(&r.Pins)
		if pinErr != nil && !errors.Is(pinErr, pgx.ErrNoRows) {
			return r, pinErr
		}
	}
	if err == nil {
		r.Relations, err = readRelations(ctx, tx, id, r.Version)
	}
	if err == nil {
		r.Entities, err = readEntities(ctx, tx, id, r.Version)
	}
	r.Draft.Sensitivity = r.Sensitivity
	return r, err
}

// Get is a local advisory inspection only. It does not grant destination access
// or provide inputs for planning, placement, capability or security decisions.
func (s *Store) Get(ctx context.Context, id string) (Record, error) {
	if err := validID(id); err != nil {
		return Record{}, err
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return Record{}, err
	}
	defer tx.Rollback(context.Background())
	record, err := readRecord(ctx, tx, id)
	if err != nil {
		return Record{}, err
	}
	if err = s.checkRepo(record.Scope.Repo); err != nil {
		return Record{}, err
	}
	if record.Lifecycle == "tombstoned" {
		return Record{}, failure("PAYLOAD_UNAVAILABLE", "record was forgotten; operator deletion-status retains its effects")
	}
	if err = validateEditorialSupport(ctx, tx, record); err != nil {
		return Record{}, err
	}
	return record, tx.Commit(ctx)
}
