package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/halbritt/cairn/core"
	"github.com/jackc/pgx/v5"
)

func TestStoreCommandTimeout(t *testing.T) {
	if storeCommandTimeout("migrate") != 20*time.Minute || selfBoundedCommands["migrate"] {
		t.Fatal("migrate needs the bounded schema upgrade deadline")
	}
	if storeCommandTimeout("index") != 30*time.Second {
		t.Fatal("ordinary operator requests must retain the interactive deadline")
	}
}

func TestManagedStoreRefusesUnrecognizedData(t *testing.T) {
	home := filepath.Join(t.TempDir(), "store")
	t.Setenv("CAIRN_HOME", home)
	result, err := run(context.Background(), []string{"store", "status"}, unreadHelpInput{})
	if err != nil || result.(managedStoreStatus).State != "uninitialized" {
		t.Fatalf("status: %v, %v", result, err)
	}
	if _, err := os.Stat(home); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("status wrote to the selected directory: %v", err)
	}
	data := filepath.Join(home, "data")
	if err := os.MkdirAll(data, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(data, "existing-file")
	if err := os.WriteFile(file, []byte("keep\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := run(context.Background(), []string{"store", "init"}, unreadHelpInput{}); core.Code(err) != "INVALID_REQUEST" {
		t.Fatalf("init accepted an unrecognized data directory: %v", err)
	}
	if contents, err := os.ReadFile(file); err != nil || string(contents) != "keep\n" {
		t.Fatalf("init touched existing data: %v", err)
	}
}

func TestManagedStoreInitStopAndRestart(t *testing.T) {
	if os.Getenv("CAIRN_TEST_DATABASE_URL") == "" {
		t.Skip("run make test-integration for PostgreSQL tools and disposable state")
	}
	home := filepath.Join(t.TempDir(), "store with 'space'")
	t.Setenv("CAIRN_HOME", home)
	t.Setenv("CAIRN_DATABASE_URL", "host=/absent-managed-store dbname=forbidden")
	t.Setenv("PGHOST", "/absent-managed-store")
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		if _, err := run(cleanup, []string{"store", "stop"}, unreadHelpInput{}); err != nil {
			t.Error(err)
		}
	})
	step := func(action, state string) {
		t.Helper()
		result, err := run(ctx, []string{"store", action}, unreadHelpInput{})
		if err != nil || result.(managedStoreStatus).State != state {
			t.Fatalf("store %s: %v, %v", action, result, err)
		}
	}
	step("init", "running")
	step("init", "running")
	step("status", "running")
	step("stop", "stopped")
	step("status", "stopped")
	config := filepath.Join(home, "data", "postgresql.conf")
	stock, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	redirected := filepath.Join(home, "redirected")
	if err := makePrivateDirectory(redirected); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, append(append([]byte(nil), stock...), "\ndata_directory = 'redirected'\n"...), 0600); err != nil {
		t.Fatal(err)
	}
	_, initErr := run(ctx, []string{"store", "init"}, unreadHelpInput{})
	if err := os.WriteFile(config, stock, 0600); err != nil {
		t.Fatal(err)
	}
	if core.Code(initErr) != "INVALID_REQUEST" {
		t.Fatalf("init accepted redirected data_directory: %v", initErr)
	}
	step("init", "running")
	dsn, err := (managedStore{home: home}).databaseURL("cairn")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var migrationCount int
	if err := conn.QueryRow(ctx, "SELECT count(*) FROM public.cairn_migration").Scan(&migrationCount); err != nil || migrationCount == 0 {
		t.Fatalf("managed database schema did not survive restart: %d, %v", migrationCount, err)
	}
}
