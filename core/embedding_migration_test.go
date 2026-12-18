package core

import (
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Migration 118 adds foreign keys and triggers to busy tables. It waits at
// most five seconds for running writers and then fails cleanly, changing
// nothing, with advice to retry.
func TestMigration118WaitsBrieflyForBusyTables(t *testing.T) {
	ctx := context.Background()
	host := testStore(t, Channel{Principal: "migration:test"})
	database := "cairn_m118_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := host.pool.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{database}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := host.pool.Exec(ctx, "DROP DATABASE "+pgx.Identifier{database}.Sanitize()+" WITH (FORCE)"); err != nil {
			t.Error(err)
		}
	})
	config, err := pgx.ParseConfig(os.Getenv("CAIRN_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	config.Database = database
	old, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close(ctx)
	// The store as the previous release left it.
	tx, err := old.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, `CREATE TABLE public.cairn_migration(version integer PRIMARY KEY,digest bytea NOT NULL,applied_at timestamptz NOT NULL DEFAULT now())`); err != nil {
		t.Fatal(err)
	}
	files, err := schemas.ReadDir("schema")
	if err != nil {
		t.Fatal(err)
	}
	for index, file := range files {
		version := migrationVersion(file.Name(), index+1)
		if version >= 118 {
			break
		}
		contents, err := schemas.ReadFile("schema/" + file.Name())
		if err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(ctx, string(contents)); err != nil {
			t.Fatalf("migration %d: %v", version, err)
		}
		digest := sha256.Sum256(contents)
		if _, err = tx.Exec(ctx, `INSERT INTO public.cairn_migration(version,digest) VALUES($1,$2)`, version, digest[:]); err != nil {
			t.Fatal(err)
		}
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	// A writer holds its usual lock on memory_record.
	writer, err := old.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = writer.Exec(ctx, `LOCK TABLE cairn.memory_record IN ROW EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	poolConfig, err := pgxpool.ParseConfig(os.Getenv("CAIRN_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	poolConfig.ConnConfig.Database = database
	pool, err := pgxpool.NewWithConfig(ctx, poolConfig)
	if err != nil {
		t.Fatal(err)
	}
	s := &Store{pool: pool}
	defer pool.Close()
	started := time.Now()
	err = s.Migrate(ctx)
	elapsed := time.Since(started)
	var coded *Error
	if !errors.As(err, &coded) || coded.Code != "TIMEOUT" || !strings.Contains(coded.Message, "Retry") || elapsed < 4*time.Second || elapsed > 30*time.Second {
		t.Fatalf("busy migration: %v after %s", err, elapsed)
	}
	var applied int
	if err = pool.QueryRow(ctx, `SELECT max(version) FROM public.cairn_migration`).Scan(&applied); err != nil || applied != 117 {
		t.Fatalf("schema after refusal: %d %v", applied, err)
	}
	if err = writer.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err = s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var setting string
	if err = pool.QueryRow(ctx, `SELECT current_setting('lock_timeout')`).Scan(&setting); err != nil || setting != "0" {
		t.Fatalf("lock_timeout leaked: %q %v", setting, err)
	}
}
