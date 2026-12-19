//go:build linux

package plugininstall

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/halbritt/cairn/internal/installation"
	"github.com/halbritt/cairn/internal/pluginpkg"
)

func refreshFixture(t *testing.T, harness installation.Harness) (fixture, installation.Record) {
	t.Helper()
	f := newFixture(t, harness, false)
	f.useClientStub(t)
	t.Setenv("PLUGIN_FIXTURE_APPROVAL", "trusted")
	r, err := f.Svc.Install(t.Context(), f.Opts)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := f.Svc.Store.Load(r.ID)
	if err != nil || !rec.IsActive() {
		t.Fatalf("active fixture: %v, state %s", err, rec.State)
	}
	return f, rec
}

func TestRefreshSkillUpdatesAndReversesWithoutRuntimeChanges(t *testing.T) {
	for _, harness := range []installation.Harness{installation.HarnessCodex, installation.HarnessClaude} {
		t.Run(string(harness), func(t *testing.T) {
			f, rec := refreshFixture(t, harness)
			target := f.Opts.Target
			h, err := f.Svc.selectHarness(harness, target.Home)
			if err != nil {
				t.Fatal(err)
			}
			pub := f.Svc.publication(rec)
			roots := h.skillRoots(pub)
			journal := f.Svc.accountFile(target).Path
			originalJournal := fileText(t, journal)
			settings := filepath.Join(target.Home, "settings.json")
			if harness == installation.HarnessCodex {
				t.Setenv("PLUGIN_FIXTURE_APPROVAL", "untrusted")
				settings = filepath.Join(target.Home, "config.toml")
			}
			originalSettings := fileText(t, settings)
			runtimeRoots := []string{pub.plugin(pluginpkg.RuntimeName), filepath.Join(target.Home, "plugins", "cache", rec.ID, pluginpkg.RuntimeName, rec.Packages[pluginpkg.RuntimeName].Version)}
			// Simulate a different executable beside the installer's program.
			// Install would attempt an unbound-generation upgrade with it.
			put(t, f.Opts.LifecycleBinary, "#!/bin/sh\nexit 91\n")
			link := filepath.Join(target.Home, "skills", "cairn")
			if err := os.MkdirAll(filepath.Dir(link), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("standalone", link); err != nil {
				t.Fatal(err)
			}

			assets := f.Opts.Assets.(fstest.MapFS)
			original := assets["skills/cairn/SKILL.md"]
			assets["skills/cairn/SKILL.md"] = &fstest.MapFile{Data: []byte(fixtureSkill("updated fixture"))}
			ctx := t.Context()
			changed, err := f.Svc.RefreshSkill(ctx, target, assets)
			if err != nil || !changed.Changed || changed.BeforeSHA256 != rec.Packages[pluginpkg.SkillName].SHA256 || changed.AfterSHA256 == changed.BeforeSHA256 {
				t.Fatalf("refresh = %+v, %v", changed, err)
			}
			for _, root := range roots {
				if got := fileText(t, filepath.Join(root, "skills", "cairn", "SKILL.md")); got != fixtureSkill("updated fixture") {
					t.Fatalf("%s has unexpected skill content: %q", root, got)
				}
			}
			after, err := f.Svc.Store.Load(rec.ID)
			if err != nil || after.Packages[pluginpkg.SkillName].SHA256 != changed.AfterSHA256 {
				t.Fatalf("load refreshed digest: %v", err)
			}
			after.Packages[pluginpkg.SkillName] = rec.Packages[pluginpkg.SkillName]
			if !reflect.DeepEqual(rec, after) {
				t.Fatal("refresh changed installation fields besides skill digest")
			}
			for _, root := range runtimeRoots {
				files, err := readPackage(root)
				if err != nil || digestFiles(files) != rec.Packages[pluginpkg.RuntimeName].SHA256 {
					t.Fatalf("runtime package changed at %s: %v", root, err)
				}
			}
			if got := fileText(t, settings); got != originalSettings {
				t.Fatal("refresh changed harness settings")
			}
			if dest, err := os.Readlink(link); err != nil || dest != "standalone" {
				t.Fatalf("standalone link changed: %q, %v", dest, err)
			}
			log := fileText(t, filepath.Join(f.Root, "commands"))
			if strings.Count(log, "plugin marketplace add") != 1 || strings.Count(log, "plugin add")+strings.Count(log, "plugin install") != 2 {
				t.Fatalf("refresh invoked native installation: %s", log)
			}

			refreshedJournal := fileText(t, journal)
			same, err := f.Svc.RefreshSkill(ctx, target, assets)
			if err != nil || same.Changed || same.BeforeSHA256 != changed.AfterSHA256 || same.AfterSHA256 != changed.AfterSHA256 || fileText(t, journal) != refreshedJournal {
				t.Fatalf("idempotent refresh = %+v, %v", same, err)
			}

			assets["skills/cairn/SKILL.md"] = original
			reversed, err := f.Svc.RefreshSkill(ctx, target, assets)
			if err != nil || !reversed.Changed || reversed.BeforeSHA256 != changed.AfterSHA256 || reversed.AfterSHA256 != changed.BeforeSHA256 {
				t.Fatalf("reverse refresh = %+v, %v", reversed, err)
			}
			final, err := f.Svc.Store.Load(rec.ID)
			if err != nil || !reflect.DeepEqual(rec, final) || fileText(t, journal) != originalJournal {
				t.Fatalf("reversal did not restore original installation and journal: %v", err)
			}
		})
	}
}

func TestRefreshSkillRejectsWithoutChangingAccount(t *testing.T) {
	for _, test := range []struct {
		name string
		want string
	}{
		{"pending", "requires an active"},
		{"off", "requires an active"},
		{"disabled", "registration"},
		{"edited cache on same digest", "existing skill files"},
		{"staged directory", "staging directory"},
		{"interrupted undo", "interrupted plugin transaction"},
	} {
		t.Run(test.name, func(t *testing.T) {
			f, rec := refreshFixture(t, installation.HarnessClaude)
			target := f.Opts.Target
			file := f.Svc.accountFile(target)
			settings := filepath.Join(target.Home, "settings.json")
			client := newClaude(target.Home)
			pub := f.Svc.publication(rec)
			roots := client.skillRoots(pub)
			skill := filepath.Join("skills", "cairn", "SKILL.md")
			switch test.name {
			case "pending", "off":
				if _, err := f.Svc.Store.Update(rec.ID, func(r *installation.Record) error {
					r.State = installation.State(test.name)
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			case "disabled":
				body := fileText(t, settings)
				put(t, settings, strings.Replace(body, `"cairn-skill@`+rec.ID+`":true`, `"cairn-skill@`+rec.ID+`":false`, 1))
			case "edited cache on same digest":
				put(t, filepath.Join(roots[1], skill), "operator edit")
			case "staged directory":
				put(t, filepath.Join(roots[1]+".cairn-refresh-"+rec.ID, "keep"), "foreign stage")
			case "interrupted undo":
				if err := file.Update(func(j journal, _ func(journal) error) (journal, bool, error) {
					j.Operation, j.Step = "undo", "fixture interruption"
					return j, true, nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			before, err := f.Svc.Store.Load(rec.ID)
			if err != nil {
				t.Fatal(err)
			}
			beforeJournal, beforeSettings := fileText(t, file.Path), fileText(t, settings)
			beforeSource, beforeCache := fileText(t, filepath.Join(roots[0], skill)), fileText(t, filepath.Join(roots[1], skill))
			if _, err := f.Svc.RefreshSkill(t.Context(), target, f.Opts.Assets); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("refusal = %v, want %q", err, test.want)
			}
			after, err := f.Svc.Store.Load(rec.ID)
			if err != nil || !reflect.DeepEqual(before, after) || fileText(t, file.Path) != beforeJournal ||
				fileText(t, settings) != beforeSettings || fileText(t, filepath.Join(roots[0], skill)) != beforeSource ||
				fileText(t, filepath.Join(roots[1], skill)) != beforeCache {
				t.Fatalf("refusal changed account state: %v", err)
			}
		})
	}
}

func TestRefreshSkillRollsBackPackagesOnCommitConflict(t *testing.T) {
	f, rec := refreshFixture(t, installation.HarnessClaude)
	target := f.Opts.Target
	h := newClaude(target.Home)
	pub := f.Svc.publication(rec)
	assets := f.Opts.Assets.(fstest.MapFS)
	old := bytes.Clone(assets["skills/cairn/SKILL.md"].Data)
	assets["skills/cairn/SKILL.md"].Data = []byte(fixtureSkill("conflicting refresh"))

	err := f.Svc.withAccountRecovery(target, recoverNone, func(_ harness, rec installation.Record, j journal, save func(journal) error) error {
		injectConflict := func(j journal) error {
			if err := save(j); err != nil || j.Operation != "refresh" {
				return err
			}
			// Change the package version but retain the old digest, so the
			// refresh's compare-and-swap fails and must restore both roots.
			_, err := f.Svc.Store.Update(rec.ID, func(r *installation.Record) error {
				pkg := r.Packages[pluginpkg.SkillName]
				pkg.Version = "1.0.1"
				r.Packages[pluginpkg.SkillName] = pkg
				return nil
			})
			return err
		}
		return f.Svc.refreshSkill(t.Context(), f.Opts, rec, pub, h, j, injectConflict, true)
	})
	if err == nil || !strings.Contains(err.Error(), "skill package changed during refresh") {
		t.Fatalf("refresh conflict = %v", err)
	}
	for _, root := range h.skillRoots(pub) {
		got := fileText(t, filepath.Join(root, "skills", "cairn", "SKILL.md"))
		if got != string(old) {
			t.Fatalf("%s still has the uncommitted skill", root)
		}
		if _, err := os.Lstat(root + ".cairn-refresh-" + rec.ID); !os.IsNotExist(err) {
			t.Fatalf("%s still has a refresh staging directory: %v", root, err)
		}
	}
	if err := f.Svc.withAccountRecovery(target, recoverNone, func(_ harness, rec installation.Record, j journal, _ func(journal) error) error {
		pkg := rec.Packages[pluginpkg.SkillName]
		if pkg.SHA256 != pub.packages[pluginpkg.SkillName].SHA256 || pkg.Version != "1.0.1" || j.Skill != nil || j.Step != "" {
			t.Fatal("rollback overwrote the concurrent update or left a recovery plan")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRefreshSkillExtendedHarnesses(t *testing.T) {
	for _, kind := range []installation.Harness{installation.HarnessMuse, installation.HarnessAgy, installation.HarnessOpenCode, installation.HarnessHermes} {
		t.Run(string(kind), func(t *testing.T) {
			f := newAdapterFixture(t, kind, false)
			installAdapterLegacy(t, f, false)
			ctx := t.Context()
			result, err := f.Svc.Install(ctx, f.Opts)
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("PLUGIN_FIXTURE_MUSE_APPROVED", "1")
			if _, err := f.Svc.Switch(ctx, f.Opts.Target); err != nil {
				t.Fatal(err)
			}
			rec, err := f.Svc.Store.Load(result.ID)
			if err != nil {
				t.Fatal(err)
			}
			pub := f.Svc.publication(rec)
			h, err := f.Svc.selectHarness(kind, rec.Home)
			if err != nil {
				t.Fatal(err)
			}
			readCache := func() string {
				t.Helper()
				if m, ok := h.(muse); ok {
					reg, err := museEntries(m.registry())
					if err != nil {
						t.Fatal(err)
					}
					info, cache, err := m.packageInfo(m.registry(), reg[pluginpkg.SkillName])
					if err != nil || !info.Enabled {
						t.Fatalf("Muse skill registration: %v", err)
					}
					return cache
				}
				roots := h.skillRoots(pub)
				return roots[len(roots)-1]
			}
			contents := func() pluginpkg.Files {
				t.Helper()
				files, err := readPackage(readCache())
				if err != nil {
					t.Fatal(err)
				}
				return files
			}
			old := contents()
			assets := f.Opts.Assets.(fstest.MapFS)
			initialSkill := bytes.Clone(assets["skills/cairn/SKILL.md"].Data)
			assets["skills/cairn/SKILL.md"].Data = []byte(fixtureSkill("new adapter skill"))
			updated, err := f.Svc.RefreshSkill(ctx, f.Opts.Target, assets)
			if err != nil || !updated.Changed {
				t.Fatalf("refresh = %+v, %v", updated, err)
			}
			current := contents()
			if !strings.Contains(string(current["skills/cairn/SKILL.md"]), "new adapter skill") {
				t.Fatal("activated package did not get the new skill")
			}
			for path, data := range old {
				if !strings.HasPrefix(path, "skills/") && !bytes.Equal(data, current[path]) {
					t.Fatalf("refresh changed non-skill file %s", path)
				}
			}
			assets["skills/cairn/SKILL.md"].Data = initialSkill
			reversed, err := f.Svc.RefreshSkill(ctx, f.Opts.Target, assets)
			if err != nil || !reversed.Changed || !reflect.DeepEqual(contents(), old) {
				t.Fatalf("rollback = %+v, %v", reversed, err)
			}
			after, err := f.Svc.Store.Load(rec.ID)
			if err != nil || !reflect.DeepEqual(rec, after) {
				t.Fatalf("refresh and rollback changed the installed record: %v", err)
			}
		})
	}
}

// Leave a durable refresh journal and both skill roots at actual interruption
// points. The fallback binary carries the original content in both cases.
func TestRefreshSkillRecoversOnEitherSideOfCommit(t *testing.T) {
	for _, phase := range []string{"first swap", "after commit", "install refresh", "wrong target", "wrong swap", "inactive"} {
		t.Run(phase, func(t *testing.T) {
			f, rec := refreshFixture(t, installation.HarnessClaude)
			target := f.Opts.Target
			file := f.Svc.accountFile(target)
			h := newClaude(target.Home)
			pub := f.Svc.publication(rec)
			before := fileText(t, file.Path)
			assets := f.Opts.Assets.(fstest.MapFS)
			original := bytes.Clone(assets["skills/cairn/SKILL.md"].Data)
			assets["skills/cairn/SKILL.md"].Data = []byte(fixtureSkill("interrupted"))
			stop := errors.New("stop after journal write")
			var plan skillRefresh
			err := f.Svc.withAccount(target, func(_ harness, r installation.Record, j journal, save func(journal) error) error {
				interrupt := func(next journal) error {
					plan = *next.Skill
					if phase == "wrong target" {
						next.Target.Home = filepath.Join(target.Home, "other")
					}
					if phase == "wrong swap" {
						next.Skill.Swaps[1].Temp += "-other"
					}
					if err := save(next); err != nil {
						return err
					}
					return stop
				}
				return f.Svc.refreshSkill(t.Context(), f.Opts, r, pub, h, j, interrupt, phase != "install refresh")
			})
			if !errors.Is(err, stop) || len(plan.Swaps) != 2 {
				t.Fatalf("interruption = %v, swaps = %d", err, len(plan.Swaps))
			}
			files, err := readPackage(plan.Swaps[0].Path)
			if err != nil {
				t.Fatal(err)
			}
			files["skills/cairn/SKILL.md"] = bytes.Clone(assets["skills/cairn/SKILL.md"].Data)
			if digestFiles(files) != plan.New {
				t.Fatal("interrupted fixture package mismatch")
			}
			for i, swap := range plan.Swaps {
				if err := os.Mkdir(swap.Temp, 0700); err != nil {
					t.Fatal(err)
				}
				if err := writeTree(swap.Temp, files); err != nil {
					t.Fatal(err)
				}
				if i == 0 || phase == "after commit" {
					if err := swap.exchange(); err != nil {
						t.Fatal(err)
					}
				}
			}
			if phase == "after commit" || phase == "inactive" {
				if _, err := f.Svc.Store.Update(rec.ID, func(r *installation.Record) error {
					if phase == "inactive" {
						r.State = installation.StateOff
					} else {
						pkg := r.Packages[pluginpkg.SkillName]
						pkg.SHA256 = plan.New
						r.Packages[pluginpkg.SkillName] = pkg
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			assets["skills/cairn/SKILL.md"].Data = original
			journalBeforeRecovery := fileText(t, file.Path)
			got, err := f.Svc.RefreshSkill(t.Context(), target, assets)
			if phase != "after commit" && phase != "first swap" {
				if err == nil || !strings.Contains(err.Error(), "interrupted plugin transaction") || fileText(t, file.Path) != journalBeforeRecovery {
					t.Fatalf("unrelated recovery: %+v, %v", got, err)
				}
				live, err := readPackage(plan.Swaps[0].Path)
				if err != nil || digestFiles(live) != plan.New {
					t.Fatalf("refusal changed live files: %v", err)
				}
				return
			}
			if err != nil || got.AfterSHA256 != plan.Old || got.Changed != (phase == "after commit") {
				t.Fatalf("fallback result = %+v, %v", got, err)
			}
			restored, err := f.Svc.Store.Load(rec.ID)
			if err != nil || !reflect.DeepEqual(restored, rec) || fileText(t, file.Path) != before {
				t.Fatalf("interruption recovery did not restore record and journal: %v", err)
			}
			for _, swap := range plan.Swaps {
				live, err := readPackage(swap.Path)
				if err != nil || digestFiles(live) != plan.Old {
					t.Fatalf("wrong package after interruption: %v", err)
				}
				if _, err := os.Lstat(swap.Temp); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("staging directory remained after recovery: %v", err)
				}
			}
		})
	}
}
