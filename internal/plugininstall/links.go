//go:build linux

package plugininstall

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"syscall"

	"github.com/halbritt/cairn/internal/installation"
	"github.com/halbritt/cairn/internal/statefile"
	"golang.org/x/sys/unix"
)

// Standalone skill links are the user's own symbolic links, such as
// ~/.claude/skills/cairn, that point at a checked-out Cairn source skill.
// When the plugin publishes a skill of the same name, the link is moved aside
// with the journaled no-replace rename used for legacy paths, keeping its
// exact target for undo. The backup sits beside the skills directory, under
// the directory that holds it, so the rename stays on one filesystem and the
// backup stays out of skill discovery.

// skillDiscovery returns the directory where the harness finds user skills
// and the directory that holds it.
func skillDiscovery(h harness, t Target) (dir, root string) {
	root = t.Home
	if m, ok := h.(muse); ok {
		root = filepath.Join(m.configRoot(), "muse")
	}
	return filepath.Join(root, "skills"), root
}

// skillLinkNames lists the skills the rendered package contains.
func skillLinkNames(access installation.Access) []string {
	if access == installation.AccessMessaging {
		return []string{"cairn", "cairn-coordinator"}
	}
	return []string{"cairn"}
}

// skillLinks finds the standalone links that the plugin would duplicate. A
// path the harness does not hold is skipped. Anything else that Cairn cannot
// prove is the user's link to the Cairn source skill is refused with its path
// and a remedy, and nothing is moved.
func skillLinks(h harness, t Target, access installation.Access) ([]legacyPath, error) {
	dir, root := skillDiscovery(h, t)
	_, isHermes := h.(hermes)
	var links []legacyPath
	for _, name := range skillLinkNames(access) {
		path := filepath.Join(dir, name)
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("%s: cannot inspect the standalone skill: %w", path, err)
		}
		remedy := fmt.Sprintf("The Cairn plugin brings its own %s skill. Move %s out of %s yourself, then run the command again.", name, path, dir)
		if info.Mode()&os.ModeSymlink == 0 {
			if isHermes {
				continue // the Hermes inventory check decides about copied skills
			}
			return nil, fmt.Errorf("%s: this skill is not a link that Cairn can move aside. %s", path, remedy)
		}
		if real, err := filepath.EvalSymlinks(dir); err != nil || real != dir {
			return nil, fmt.Errorf("%s: the skills directory is reached through a symbolic link, and Cairn does not move links through one. %s", path, remedy)
		}
		if stat, ok := info.Sys().(*syscall.Stat_t); !ok || stat.Uid != uint32(os.Geteuid()) {
			return nil, fmt.Errorf("%s: the link belongs to another user. %s", path, remedy)
		}
		target, err := os.Readlink(path)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		if err := checkSkillSource(name, target, dir); err != nil {
			return nil, fmt.Errorf("%s: %w. %s", path, err, remedy)
		}
		links = append(links, legacyPath{Path: path, SHA256: digest([]byte(target)), Link: true, Root: root})
	}
	return links, nil
}

// checkSkillSource accepts a link target that is a Cairn source skill of the
// same name: a directory NAME inside a skills directory whose SKILL.md
// declares that name.
func checkSkillSource(name, target, dir string) error {
	resolved := target
	if !filepath.IsAbs(resolved) {
		resolved = filepath.Join(dir, resolved)
	}
	resolved = filepath.Clean(resolved)
	if filepath.Base(resolved) != name || filepath.Base(filepath.Dir(resolved)) != "skills" {
		return fmt.Errorf("it points to %s, which is not a checked-out Cairn %s skill", target, name)
	}
	f, err := readFile(filepath.Join(resolved, "SKILL.md"))
	if err != nil || f.Bytes == nil {
		return fmt.Errorf("it points to %s, which has no SKILL.md (a stale or unreadable link)", target)
	}
	front, _, found := bytes.Cut(bytes.TrimPrefix(f.Bytes, []byte("---\n")), []byte("\n---"))
	if !bytes.HasPrefix(f.Bytes, []byte("---\n")) || !found || !slices.ContainsFunc(bytes.Split(front, []byte("\n")), func(line []byte) bool { return string(bytes.TrimSpace(line)) == "name: "+name }) {
		return fmt.Errorf("it points to %s, whose SKILL.md does not declare the Cairn %s skill", target, name)
	}
	return nil
}

func samePath(paths ...[]legacyPath) func(legacyPath) bool {
	return func(p legacyPath) bool {
		for _, list := range paths {
			if slices.ContainsFunc(list, func(q legacyPath) bool { return q.Path == p.Path }) {
				return true
			}
		}
		return false
	}
}

// checkLinks validates every move before anything changes.
func checkLinks(t Target, id string, links []legacyPath, forward bool) error {
	for _, link := range links {
		if err := link.move(t, id, forward, false); err != nil {
			return err
		}
	}
	return nil
}

func moveLinks(t Target, id string, links []legacyPath) error {
	for _, link := range links {
		if err := link.move(t, id, true, true); err != nil {
			return err
		}
	}
	return nil
}

// restoreLinks puts each saved link back and removes the emptied backup
// directories. A link recreated with the same target counts as restored.
func restoreLinks(t Target, id string, links []legacyPath) error {
	for _, link := range links {
		if err := link.move(t, id, false, true); err != nil {
			return err
		}
	}
	for _, link := range links {
		saved, err := link.backup(t, id)
		if err != nil {
			return err
		}
		for dir := filepath.Dir(saved); dir != link.root(t) && dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
			if err := os.Remove(dir); err != nil && !errors.Is(err, os.ErrNotExist) {
				break // another saved path may still need this directory
			}
		}
	}
	return nil
}

// linksDeferred reports whether the plugin's skill becomes visible only at
// switch: Hermes needs the user to enable the plugin first, and a migration
// that defers its packages publishes them at switch.
func linksDeferred(h harness, j journal) bool {
	adapter, ok := h.(cutoverAdapter)
	return ok && (adapter.manualSwitch() || len(j.Routes)+len(j.Deferred) > 0)
}

// withoutSkillLinks drops skill links from a legacy selection. Older Hermes
// transactions listed them as legacy paths; they now move with the links.
func withoutSkillLinks(s source, dir string) source {
	s.Files = slices.DeleteFunc(slices.Clone(s.Files), func(p legacyPath) bool { return p.Link && filepath.Dir(p.Path) == dir })
	if len(s.Files) == 0 {
		s.Files = nil
	}
	return s
}

// unlinkDuplicate removes a link whose saved copy has the same target.
func unlinkDuplicate(path string) error {
	if err := unix.Unlinkat(unix.AT_FDCWD, path, 0); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return statefile.SyncDir(filepath.Dir(path))
}

// linkParentsReal refuses when the directory holding the link or its saved
// copy resolves elsewhere, from the backup root down.
func linkParentsReal(path, root, saved string) error {
	for _, dir := range []string{filepath.Dir(path), filepath.Dir(saved)} {
		for ; ; dir = filepath.Dir(dir) {
			real, err := filepath.EvalSymlinks(dir)
			if err == nil && real != dir {
				return fmt.Errorf("%s: %s is now a symbolic link to %s, so Cairn will not move the skill link through it. Put the real directory back at %s, then run the command again", path, dir, real, dir)
			}
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("%s: cannot check %s: %w", path, dir, err)
			}
			if dir == root || dir == filepath.Dir(dir) {
				break
			}
		}
	}
	return nil
}
