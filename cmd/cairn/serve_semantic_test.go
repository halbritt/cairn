package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/semantic"
)

func writeServeRustFixture(t *testing.T, root string) semantic.RustWorkerConfig {
	t.Helper()
	bin := filepath.Join(root, "cairn-semantic-embed")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 0\n"), 0o500); err != nil {
		t.Fatal(err)
	}
	modelDir := filepath.Join(root, "model")
	srcDir := filepath.Join(root, "source")
	for _, d := range []string{modelDir, srcDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	libs := map[string]string{}
	for _, role := range []string{"ort", "openblas", "gfortran", "quadmath"} {
		p := filepath.Join(root, role+".so")
		if err := os.WriteFile(p, []byte("elf"), 0o400); err != nil {
			t.Fatal(err)
		}
		libs[role] = p
	}
	return semantic.RustWorkerConfig{
		Mode:       semantic.RustEmbed,
		Executable: bin,
		ModelDir:   modelDir,
		ORTRuntime: libs["ort"],
		OpenBLAS:   libs["openblas"],
		GFortran:   libs["gfortran"],
		Quadmath:   libs["quadmath"],
		SourceRoot: srcDir,
	}
}

func TestServeDefaultRustSemanticConfigAndOptOut(t *testing.T) {
	dir := t.TempDir()
	cfg, err := resolveServeRustConfig(dir, "", true)
	if err != nil || cfg != nil {
		t.Fatalf("absent active-embed.json must leave rustConfig nil, got cfg=%+v err=%v", cfg, err)
	}

	rustDir := filepath.Join(dir, "semantic-rust")
	if err := os.MkdirAll(rustDir, 0o700); err != nil {
		t.Fatal(err)
	}
	want := writeServeRustFixture(t, dir)
	raw, _ := json.Marshal(want)
	activePath := filepath.Join(rustDir, "active-embed.json")
	if err := os.WriteFile(activePath, raw, 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveServeRustConfig(dir, "", true); core.Code(err) != "INVALID_REQUEST" {
		t.Fatalf("group-readable active-embed.json must be refused, got %v", err)
	}
	if err := os.Chmod(activePath, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := resolveServeRustConfig(dir, "", true)
	if err != nil || got == nil || *got != want {
		t.Fatalf("expected active-embed.json to load automatically, got=%+v err=%v", got, err)
	}
	optedOut, err := resolveServeRustConfig(dir, "", false)
	if err != nil || optedOut != nil {
		t.Fatalf("--no-semantic-rust must skip active-embed.json, got=%+v err=%v", optedOut, err)
	}

	t.Setenv("CAIRN_HOME", dir)
	err = serveLocal(context.Background(), "postgresql://forbidden.invalid/never", []string{"--no-semantic-rust", "--semantic-rust-config", activePath})
	if core.Code(err) != "INVALID_REQUEST" || !strings.Contains(err.Error(), "cannot combine --no-semantic-rust") {
		t.Fatalf("expected mutual exclusion error, got %v", err)
	}
}
