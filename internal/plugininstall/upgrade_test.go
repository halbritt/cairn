//go:build linux

package plugininstall

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/halbritt/cairn/internal/installation"
)

func upgradeOptions(f fixture) UpgradeOptions {
	return UpgradeOptions{CairnBinary: f.Opts.CairnBinary, LifecycleBinary: f.Opts.LifecycleBinary}
}

// recordBytes reads the record file so a no-op can be checked byte for byte.
func recordBytes(t *testing.T, f fixture, id string) string {
	t.Helper()
	return fileText(t, filepath.Join(f.Svc.Store.Dir, id+".json"))
}

func TestPluginUpgradeAllLeavesCurrentAndUnownedInstallations(t *testing.T) {
	f := newFixture(t, installation.HarnessCodex, false)
	f.useClientStub(t)
	r, err := f.Svc.Install(t.Context(), f.Opts)
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(f.Opts.Home, "config.toml")
	settings, record := fileText(t, config), recordBytes(t, f, r.ID)

	// The same program: nothing to do, and nothing is written.
	results, err := f.Svc.UpgradeAll(t.Context(), upgradeOptions(f))
	if err != nil || len(results) != 1 || results[0].Outcome != UpgradeCurrent || results[0].State != r.State {
		t.Fatalf("no-op upgrade = %+v, %v", results, err)
	}
	if recordBytes(t, f, r.ID) != record || fileText(t, config) != settings || UpgradeSummary(results) != "" {
		t.Fatal("no-op upgrade wrote the record or settings, or printed a line")
	}

	// Another installed copy of Cairn owns this installation.
	other := filepath.Join(f.Root, "other", "cairn-lifecycle")
	put(t, other, "#!/bin/sh\n")
	results, err = f.Svc.UpgradeAll(t.Context(), UpgradeOptions{CairnBinary: f.Opts.CairnBinary, LifecycleBinary: other})
	if err != nil || len(results) != 1 || results[0].Outcome != UpgradeSkipped ||
		!strings.Contains(results[0].Notice, "installed from "+f.Opts.LifecycleBinary) {
		t.Fatalf("foreign program upgrade = %+v, %v", results, err)
	}
	if recordBytes(t, f, r.ID) != record {
		t.Fatal("skipped upgrade wrote the record")
	}

	// A bound generation stays pinned.
	if _, err := f.Svc.Store.Update(r.ID, func(rec *installation.Record) error {
		rec.Generation.Bound = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	record = recordBytes(t, f, r.ID)
	put(t, f.Opts.LifecycleBinary, "#!/bin/sh\nprintf 'next image\\n'\n")
	results, err = f.Svc.UpgradeAll(t.Context(), upgradeOptions(f))
	if err != nil || len(results) != 1 || results[0].Outcome != UpgradePinned || !strings.Contains(UpgradeSummary(results), "stays pinned") {
		t.Fatalf("bound upgrade = %+v, %v", results, err)
	}
	if recordBytes(t, f, r.ID) != record || fileText(t, config) != settings {
		t.Fatal("bound upgrade changed the record or settings")
	}
}

func TestPluginUpgradeAllSkipsUndoneInstallation(t *testing.T) {
	f := newFixture(t, installation.HarnessCodex, false)
	f.useClientStub(t)
	r, err := f.Svc.Install(t.Context(), f.Opts)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Svc.Undo(t.Context(), f.Opts.Target); err != nil {
		t.Fatal(err)
	}
	record := recordBytes(t, f, r.ID)
	put(t, f.Opts.LifecycleBinary, "#!/bin/sh\nprintf 'next image\\n'\n")
	results, err := f.Svc.UpgradeAll(t.Context(), upgradeOptions(f))
	if err != nil || len(results) != 1 || results[0].Outcome != UpgradeSkipped || results[0].State != installation.StateOff {
		t.Fatalf("undone upgrade = %+v, %v", results, err)
	}
	if recordBytes(t, f, r.ID) != record {
		t.Fatal("upgrade changed an undone record")
	}
}

func TestPluginUpgradeAllFailureKeepsGenerationAndReportsRetry(t *testing.T) {
	f := newFixture(t, installation.HarnessCodex, false)
	f.useClientStub(t)
	r, err := f.Svc.Install(t.Context(), f.Opts)
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(f.Opts.Home, "config.toml")
	settings, record := fileText(t, config), recordBytes(t, f, r.ID)
	// A new program, but the synthetic generation cannot pass the real
	// verifier: the upgrade must fail without touching anything.
	put(t, f.Opts.LifecycleBinary, "#!/bin/sh\nprintf 'next image\\n'\n")
	results, err := f.Svc.UpgradeAll(t.Context(), upgradeOptions(f))
	if err != nil || len(results) != 1 || results[0].Outcome != UpgradeFailed || UpgradeFailures(results) != 1 {
		t.Fatalf("failing upgrade = %+v, %v", results, err)
	}
	notice := results[0].Notice
	if !strings.Contains(notice, "keeps its current generation") || !strings.Contains(notice, "cairn plugin install codex --home "+f.Opts.Home) {
		t.Fatalf("failure does not say what happened and how to retry: %q", notice)
	}
	if recordBytes(t, f, r.ID) != record || fileText(t, config) != settings {
		t.Fatal("failed upgrade changed the record or settings")
	}
}

func TestPluginUpgradeAllWithoutOrWithMalformedStore(t *testing.T) {
	f := newFixture(t, installation.HarnessCodex, false)
	// No installations yet: a fresh install has nothing to upgrade.
	results, err := f.Svc.UpgradeAll(t.Context(), upgradeOptions(f))
	if err != nil || len(results) != 0 || UpgradeSummary(results) != "" {
		t.Fatalf("empty store = %+v, %v", results, err)
	}
	if err := os.MkdirAll(f.Svc.Store.Dir, 0700); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(f.Svc.Store.Dir, "not-an-installation.json"), "{}\n")
	if _, err := f.Svc.UpgradeAll(t.Context(), upgradeOptions(f)); err == nil || !strings.Contains(err.Error(), "read Cairn plugin installations") {
		t.Fatalf("malformed store did not refuse visibly: %v", err)
	}
}

// An undo interrupted after it saved its journal must not be finished or
// cleared by upgrade: the installer reports it and changes nothing.
func TestPluginUpgradeAllRefusesAnInterruptedUndo(t *testing.T) {
	f := newFixture(t, installation.HarnessCodex, false)
	f.useClientStub(t)
	r, err := f.Svc.Install(t.Context(), f.Opts)
	if err != nil {
		t.Fatal(err)
	}
	target, _ := f.Opts.Target.canonical()
	if err := f.Svc.withAccount(target, func(_ harness, _ installation.Record, j journal, save func(journal) error) error {
		j.Operation, j.Step = "undo", "restore legacy entries and remove packages"
		return save(j)
	}); err != nil {
		t.Fatal(err)
	}
	journalPath := f.Svc.accountFile(target).Path
	config := filepath.Join(f.Opts.Home, "config.toml")
	before := []string{fileText(t, journalPath), fileText(t, config), recordBytes(t, f, r.ID)}
	newer := filepath.Join(filepath.Dir(f.Opts.LifecycleBinary), "cairn-lifecycle-next")
	put(t, newer, "#!/bin/sh\n")
	for _, opts := range []UpgradeOptions{upgradeOptions(f), {CairnBinary: f.Opts.CairnBinary, LifecycleBinary: newer}} {
		results, err := f.Svc.UpgradeAll(t.Context(), opts)
		if err != nil || len(results) != 1 || results[0].Outcome != UpgradeFailed ||
			!strings.Contains(results[0].Notice, "interrupted plugin transaction has not finished") ||
			!strings.Contains(results[0].Notice, "Interrupted undo (restore legacy entries and remove packages). Rerun cairn plugin undo codex --home") {
			t.Fatalf("upgrade over an interrupted undo = %+v, %v", results, err)
		}
	}
	after := []string{fileText(t, journalPath), fileText(t, config), recordBytes(t, f, r.ID)}
	for i := range before {
		if before[i] != after[i] {
			t.Fatalf("upgrade changed file %d:\n%s\n---\n%s", i, before[i], after[i])
		}
	}
}

// An interrupted skill refresh is finished by install, not by a "refresh"
// command, and upgrade says so.
func TestPluginUpgradeAllNamesInstallForAnInterruptedRefresh(t *testing.T) {
	f := newFixture(t, installation.HarnessCodex, false)
	f.useClientStub(t)
	if _, err := f.Svc.Install(t.Context(), f.Opts); err != nil {
		t.Fatal(err)
	}
	target, _ := f.Opts.Target.canonical()
	if err := f.Svc.withAccount(target, func(_ harness, _ installation.Record, j journal, save func(journal) error) error {
		j.Operation, j.Step = "refresh", "swap skill"
		return save(j)
	}); err != nil {
		t.Fatal(err)
	}
	journalPath := f.Svc.accountFile(target).Path
	before := fileText(t, journalPath)
	results, err := f.Svc.UpgradeAll(t.Context(), upgradeOptions(f))
	if err != nil || len(results) != 1 || results[0].Outcome != UpgradeFailed ||
		!strings.Contains(results[0].Notice, "Interrupted refresh (swap skill). Rerun cairn plugin install codex --home") ||
		strings.Contains(results[0].Notice, "plugin refresh") {
		t.Fatalf("upgrade over an interrupted refresh = %+v, %v", results, err)
	}
	if fileText(t, journalPath) != before {
		t.Fatal("upgrade changed the interrupted journal")
	}
}
