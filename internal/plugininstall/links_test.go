//go:build linux

package plugininstall

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/halbritt/cairn/internal/installation"
)

var allHarnesses = []installation.Harness{installation.HarnessClaude, installation.HarnessCodex, installation.HarnessMuse,
	installation.HarnessAgy, installation.HarnessOpenCode, installation.HarnessHermes}

type linkFixture struct {
	fixture
	dir    string            // where the harness discovers user skills
	root   string            // the directory holding dir
	source string            // a checked-out Cairn source tree
	links  map[string]string // name -> exact link target
}

// newLinkFixture links skills/cairn, skills/cairn-coordinator and a foreign
// skills/cairn-successor the way a source checkout installs them.
func newLinkFixture(t *testing.T, kind installation.Harness) linkFixture {
	t.Helper()
	var f fixture
	if kind == installation.HarnessClaude || kind == installation.HarnessCodex {
		f = newFixture(t, kind, false)
		f.useClientStub(t)
	} else {
		f = newAdapterFixture(t, kind, false)
	}
	h, err := f.Svc.selectHarness(kind, f.Opts.Home)
	if err != nil {
		t.Fatal(err)
	}
	target, _ := f.Opts.Target.canonical()
	dir, root := skillDiscovery(h, target)
	lf := linkFixture{fixture: f, dir: dir, root: root, source: filepath.Join(f.Root, "git", "cairn"), links: map[string]string{}}
	for _, name := range []string{"cairn", "cairn-coordinator"} {
		put(t, filepath.Join(lf.source, "skills", name, "SKILL.md"), "---\nname: "+name+"\ndescription: source\n---\n")
		lf.links[name] = filepath.Join(lf.source, "skills", name)
	}
	put(t, filepath.Join(f.Root, "git", "skillpack", "skills", "cairn-successor", "SKILL.md"), "---\nname: cairn-successor\n---\n")
	lf.links["cairn-successor"] = filepath.Join(f.Root, "git", "skillpack", "skills", "cairn-successor")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for name, target := range lf.links {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	return lf
}

// visible reports which of the links are published with their exact targets.
func (lf linkFixture) visible(t *testing.T) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	for name, want := range lf.links {
		got, err := os.Readlink(filepath.Join(lf.dir, name))
		switch {
		case errors.Is(err, os.ErrNotExist):
		case err != nil || got != want:
			t.Fatalf("%s: link %q %v, want %q", name, got, err, want)
		default:
			out[name] = true
		}
	}
	return out
}

func (lf linkFixture) expect(t *testing.T, when string, names ...string) {
	t.Helper()
	got := lf.visible(t)
	want := map[string]bool{"cairn-successor": true}
	for _, name := range names {
		want[name] = true
	}
	if len(got) != len(want) {
		t.Fatalf("%s: visible links %v, want %v", when, got, want)
	}
	for name := range want {
		if !got[name] {
			t.Fatalf("%s: visible links %v, want %v", when, got, want)
		}
	}
}

func (lf linkFixture) switchPlugin(t *testing.T) {
	t.Helper()
	t.Setenv("PLUGIN_FIXTURE_APPROVAL", "trusted")
	t.Setenv("PLUGIN_FIXTURE_MUSE_APPROVED", "1")
	config := filepath.Join(lf.Opts.Home, "config.yaml")
	if _, err := os.Lstat(config); lf.Opts.Harness == installation.HarnessHermes && errors.Is(err, os.ErrNotExist) {
		// The user enables the new packages; Cairn never does.
		put(t, config, "memory:\n  provider: cairn\nplugins:\n  enabled: [cairn-skill, cairn-controls, cairn-coordination]\n")
	}
	if _, err := lf.Svc.Switch(t.Context(), lf.Opts.Target); err != nil {
		t.Fatalf("switch: %v", err)
	}
}

func (lf linkFixture) undo(t *testing.T) {
	t.Helper()
	if _, err := lf.Svc.Undo(t.Context(), lf.Opts.Target); err != nil {
		t.Fatalf("undo: %v", err)
	}
	lf.expect(t, "after undo", "cairn", "cairn-coordinator")
	backups, _ := filepath.Glob(filepath.Join(lf.root, ".cairn-undo-*"))
	if len(backups) != 0 {
		t.Fatalf("undo left backups: %v", backups)
	}
}

// A fresh messaging install moves both links aside when its package is
// published (at switch for Hermes, which waits for the user to enable it),
// a rerun keeps them aside, and undo restores the exact targets.
func TestPluginSkillLinksFreshRedoAndUndo(t *testing.T) {
	for _, kind := range allHarnesses {
		t.Run(string(kind), func(t *testing.T) {
			lf := newLinkFixture(t, kind)
			result, err := lf.Svc.Install(t.Context(), lf.Opts)
			if err != nil {
				t.Fatal(err)
			}
			if result.Access != installation.AccessMessaging {
				t.Fatalf("fresh access %s", result.Access)
			}
			if kind == installation.HarnessHermes {
				lf.expect(t, "pending Hermes install", "cairn", "cairn-coordinator")
				lf.switchPlugin(t)
			}
			lf.expect(t, "after publish")
			saved, err := os.Readlink(filepath.Join(lf.root, ".cairn-undo-"+result.ID, "skills", "cairn"))
			if err != nil || saved != lf.links["cairn"] {
				t.Fatalf("saved link %q %v", saved, err)
			}
			if _, err := lf.Svc.Install(t.Context(), lf.Opts); err != nil {
				t.Fatalf("rerun: %v", err)
			}
			lf.expect(t, "after rerun")
			lf.undo(t)
		})
	}
}

// A memory-only migration publishes only the cairn skill, so the
// coordinator link stays. Deferred migrations keep the old link visible
// until switch; undo of the pending install restores anything moved.
func TestPluginSkillLinksMemoryMigration(t *testing.T) {
	for _, kind := range allHarnesses {
		t.Run(string(kind), func(t *testing.T) {
			lf := newLinkFixture(t, kind)
			if kind == installation.HarnessClaude || kind == installation.HarnessCodex {
				lf.old(t, installation.AccessMemory)
			} else {
				installAdapterLegacy(t, lf.fixture, false)
			}
			result, err := lf.Svc.Install(t.Context(), lf.Opts)
			if err != nil {
				t.Fatal(err)
			}
			if result.Access != installation.AccessMemory || result.State != installation.StatePending {
				t.Fatalf("migration %+v", result)
			}
			target, _ := lf.Opts.Target.canonical()
			var deferred bool
			if err := lf.Svc.withAccount(target, func(h harness, _ installation.Record, j journal, _ func(journal) error) error {
				deferred = linksDeferred(h, j)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if deferred {
				lf.expect(t, "pending migration", "cairn", "cairn-coordinator")
			} else {
				lf.expect(t, "pending migration", "cairn-coordinator")
			}
			lf.switchPlugin(t)
			lf.expect(t, "after switch", "cairn-coordinator")
			lf.undo(t)
		})
	}
}

// Undo of a pending install, the rollback path, restores install-time moves.
func TestPluginSkillLinksPendingUndo(t *testing.T) {
	lf := newLinkFixture(t, installation.HarnessCodex)
	lf.old(t, installation.AccessMessaging)
	if _, err := lf.Svc.Install(t.Context(), lf.Opts); err != nil {
		t.Fatal(err)
	}
	lf.expect(t, "pending Codex install")
	lf.undo(t)
}

// A link recreated after install with the same target is dropped on rerun
// and undo, since the saved copy has that target. One with another target
// is refused with its path, and nothing is replaced.
func TestPluginSkillLinksRecreated(t *testing.T) {
	for _, kind := range []installation.Harness{installation.HarnessCodex, installation.HarnessMuse} {
		t.Run(string(kind), func(t *testing.T) {
			lf := newLinkFixture(t, kind)
			if _, err := lf.Svc.Install(t.Context(), lf.Opts); err != nil {
				t.Fatal(err)
			}
			link := filepath.Join(lf.dir, "cairn")
			if err := os.Symlink(lf.links["cairn"], link); err != nil {
				t.Fatal(err)
			}
			if _, err := lf.Svc.Install(t.Context(), lf.Opts); err != nil {
				t.Fatalf("rerun over a recreated link: %v", err)
			}
			lf.expect(t, "rerun drops the duplicate")

			other := filepath.Join(lf.Root, "elsewhere", "skills", "cairn")
			put(t, filepath.Join(other, "SKILL.md"), "---\nname: cairn\n---\n")
			if err := os.Symlink(other, link); err != nil {
				t.Fatal(err)
			}
			if _, err := lf.Svc.Install(t.Context(), lf.Opts); err == nil || !strings.HasPrefix(err.Error(), link+": cannot move the Cairn link aside") {
				t.Fatalf("rerun replaced a saved link: %v", err)
			}
			if _, err := lf.Svc.Undo(t.Context(), lf.Opts.Target); err == nil || !strings.HasPrefix(err.Error(), link+": a new link was created here") {
				t.Fatalf("undo over a different link: %v", err)
			}
			if got, _ := os.Readlink(link); got != other {
				t.Fatalf("refusals changed the new link: %q", got)
			}
			if err := os.Remove(link); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(lf.links["cairn"], link); err != nil {
				t.Fatal(err)
			}
			lf.undo(t) // the identical recreated link counts as restored
		})
	}
}

// Links that Cairn cannot prove are the user's links to the Cairn source
// skill are refused before anything changes, with the path and a remedy.
func TestPluginSkillLinksRefuseForeignSituations(t *testing.T) {
	cases := map[string]struct {
		setup func(t *testing.T, lf linkFixture, link string)
		want  string
	}{
		"stale link": {func(t *testing.T, lf linkFixture, link string) {
			if err := os.RemoveAll(lf.links["cairn"]); err != nil {
				t.Fatal(err)
			}
		}, "has no SKILL.md"},
		"unknown target": {func(t *testing.T, lf linkFixture, link string) {
			put(t, filepath.Join(lf.Root, "notes", "SKILL.md"), "---\nname: cairn\n---\n")
			os.Remove(link)
			if err := os.Symlink(filepath.Join(lf.Root, "notes"), link); err != nil {
				t.Fatal(err)
			}
		}, "is not a checked-out Cairn cairn skill"},
		"other skill name": {func(t *testing.T, lf linkFixture, link string) {
			os.Remove(link)
			if err := os.Symlink(lf.links["cairn-coordinator"], link); err != nil {
				t.Fatal(err)
			}
		}, "is not a checked-out Cairn cairn skill"},
		"real directory": {func(t *testing.T, lf linkFixture, link string) {
			os.Remove(link)
			put(t, filepath.Join(link, "SKILL.md"), "mine\n")
		}, "is not a link that Cairn can move aside"},
		"symlinked skills directory": {func(t *testing.T, lf linkFixture, link string) {
			moved := filepath.Join(lf.Root, "dotfiles-skills")
			if err := os.Rename(lf.dir, moved); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(moved, lf.dir); err != nil {
				t.Fatal(err)
			}
		}, "reached through a symbolic link"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			lf := newLinkFixture(t, installation.HarnessClaude)
			link := filepath.Join(lf.dir, "cairn")
			c.setup(t, lf, link)
			before, _ := os.Readlink(link)
			_, err := lf.Svc.Install(t.Context(), lf.Opts)
			if err == nil || !strings.HasPrefix(err.Error(), link+": ") || !strings.Contains(err.Error(), c.want) ||
				!strings.Contains(err.Error(), "Move "+link+" out of "+lf.dir+" yourself") {
				t.Fatalf("install: %v", err)
			}
			if after, _ := os.Readlink(link); after != before {
				t.Fatalf("refused install changed the link: %q -> %q", before, after)
			}
			if records, _ := lf.Svc.Store.List(); len(records) != 0 {
				t.Fatalf("refused install left a record: %v", records)
			}
		})
	}
}

// When a fresh install fails after the links moved (here the hook check),
// recovery removes the packages and puts the links back.
func TestPluginSkillLinksRollback(t *testing.T) {
	lf := newLinkFixture(t, installation.HarnessAgy)
	put(t, lf.Opts.LifecycleBinary, "#!/bin/sh\nexit 3\n")
	if err := os.Chmod(lf.Opts.LifecycleBinary, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := lf.Svc.Install(t.Context(), lf.Opts); err == nil {
		t.Fatal("install accepted a failing hook check")
	}
	lf.expect(t, "after rollback", "cairn", "cairn-coordinator")
	if backups, _ := filepath.Glob(filepath.Join(lf.root, ".cairn-undo-*")); len(backups) != 0 {
		t.Fatalf("rollback left backups: %v", backups)
	}
	if records, _ := lf.Svc.Store.List(); len(records) != 0 {
		t.Fatalf("rollback left a record: %v", records)
	}
}

// Older Hermes transactions listed a skill link among the legacy paths.
// Switch still accepts that selection and moves the link with the others.
func TestPluginSkillLinksOlderHermesTransaction(t *testing.T) {
	lf := newLinkFixture(t, installation.HarnessHermes)
	installAdapterLegacy(t, lf.fixture, false)
	if _, err := lf.Svc.Install(t.Context(), lf.Opts); err != nil {
		t.Fatal(err)
	}
	target, _ := lf.Opts.Target.canonical()
	link := filepath.Join(lf.dir, "cairn")
	if err := lf.Svc.withAccount(target, func(_ harness, _ installation.Record, j journal, save func(journal) error) error {
		j.Source.Files = append(j.Source.Files, legacyPath{Path: link, SHA256: digest([]byte(lf.links["cairn"])), Link: true})
		return save(j)
	}); err != nil {
		t.Fatal(err)
	}
	lf.expect(t, "pending", "cairn", "cairn-coordinator")
	lf.switchPlugin(t)
	lf.expect(t, "after switch", "cairn-coordinator")
	lf.undo(t)
}

// If the skills directory is swapped for a symbolic link after the links
// moved, undo refuses instead of restoring into the other tree, keeps the
// saved links, and succeeds once the real directory is back.
func TestPluginSkillLinksRefuseParentSwapOnRestore(t *testing.T) {
	lf := newLinkFixture(t, installation.HarnessClaude)
	result, err := lf.Svc.Install(t.Context(), lf.Opts)
	if err != nil {
		t.Fatal(err)
	}
	lf.expect(t, "after install")
	aside, elsewhere := lf.dir+"-real", filepath.Join(lf.Root, "elsewhere-skills")
	if err := os.MkdirAll(elsewhere, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(lf.dir, aside); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, lf.dir); err != nil {
		t.Fatal(err)
	}
	_, err = lf.Svc.Undo(t.Context(), lf.Opts.Target)
	if err == nil || !strings.Contains(err.Error(), lf.dir+" is now a symbolic link to "+elsewhere) {
		t.Fatalf("undo through a swapped parent: %v", err)
	}
	if entries, _ := os.ReadDir(elsewhere); len(entries) != 0 {
		t.Fatalf("undo wrote into the other tree: %v", entries)
	}
	if saved, err := os.Readlink(filepath.Join(lf.root, ".cairn-undo-"+result.ID, "skills", "cairn")); err != nil || saved != lf.links["cairn"] {
		t.Fatalf("saved link lost: %q %v", saved, err)
	}
	if err := os.Remove(lf.dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(aside, lf.dir); err != nil {
		t.Fatal(err)
	}
	lf.undo(t)
}

// The duplicate check must not read through a replaced parent either: a
// same-target link in the other tree would otherwise look like a restored
// link, and undo would delete the only saved copy.
func TestPluginSkillLinksDuplicateOnReplacedParent(t *testing.T) {
	lf := newLinkFixture(t, installation.HarnessCodex)
	result, err := lf.Svc.Install(t.Context(), lf.Opts)
	if err != nil {
		t.Fatal(err)
	}
	aside, elsewhere := lf.dir+"-real", filepath.Join(lf.Root, "elsewhere-skills")
	if err := os.MkdirAll(elsewhere, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"cairn", "cairn-coordinator"} {
		if err := os.Symlink(lf.links[name], filepath.Join(elsewhere, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Rename(lf.dir, aside); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, lf.dir); err != nil {
		t.Fatal(err)
	}
	_, err = lf.Svc.Undo(t.Context(), lf.Opts.Target)
	if err == nil || !strings.Contains(err.Error(), lf.dir+" is now a symbolic link to "+elsewhere) {
		t.Fatalf("undo through a replaced parent: %v", err)
	}
	for _, name := range []string{"cairn", "cairn-coordinator"} {
		saved := filepath.Join(lf.root, ".cairn-undo-"+result.ID, "skills", name)
		if target, err := os.Readlink(saved); err != nil || target != lf.links[name] {
			t.Fatalf("undo deleted the saved %s link: %q %v", name, target, err)
		}
		if target, err := os.Readlink(filepath.Join(elsewhere, name)); err != nil || target != lf.links[name] {
			t.Fatalf("undo changed the other tree: %q %v", target, err)
		}
	}
	if err := os.Remove(lf.dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(aside, lf.dir); err != nil {
		t.Fatal(err)
	}
	lf.undo(t)
}
