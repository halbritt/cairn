//go:build linux

package plugininstall

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/halbritt/cairn/internal/statefile"
	"golang.org/x/sys/unix"
)

// A legacy path is a dedicated Cairn file or directory, never a shared settings
// file. Rename preserves its contents and mode without including them in the journal.
type legacyPath struct {
	Path, SHA256 string
	Link         bool `json:",omitempty"`
	// Root holds the backup directory when the path is outside the account
	// home, as Muse's skills are. Empty means the account home.
	Root string `json:",omitempty"`
}

func (p legacyPath) root(t Target) string {
	if p.Root != "" {
		return p.Root
	}
	return t.Home
}

func pathDigest(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if info.IsDir() {
		files, err := readPackage(path)
		return digestFiles(files), err
	}
	f, err := readFile(path)
	if err != nil {
		return "", err
	}
	if f.Bytes == nil {
		return "", os.ErrNotExist
	}
	return digest(f.Bytes), nil
}

func (l *legacy) retain(path string) error {
	hash, err := pathDigest(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	l.paths = append(l.paths, legacyPath{Path: path, SHA256: hash})
	return nil
}

func (p legacyPath) digest(path string) (string, error) {
	if p.Link {
		value, err := os.Readlink(path)
		return digest([]byte(value)), err
	}
	return pathDigest(path)
}

func (p legacyPath) backup(t Target, id string) (string, error) {
	root := p.root(t)
	relative, err := filepath.Rel(root, p.Path)
	if err != nil || relative == "." || !filepath.IsLocal(relative) {
		return "", fmt.Errorf("%s: legacy plugin path is outside its account", p.Path)
	}
	// Hermes also discovers hidden subdirectories of its plugins directory.
	// Keep retained copies outside every native plugin and skill directory.
	return filepath.Join(root, ".cairn-undo-"+id, relative), nil
}

// A journaled rename is replayable in either direction, including after the
// rename succeeded but its caller was killed before committing the record.
func (p legacyPath) move(t Target, id string, forward, apply bool) error {
	saved, err := p.backup(t, id)
	if err != nil {
		return err
	}
	from, to := p.Path, saved
	if !forward {
		from, to = to, from
	}
	if p.Link {
		// A skill link moves by path. If a parent directory was swapped for a
		// symbolic link since install, every read below and the rename or
		// duplicate unlink would act on another tree, so check first.
		if err := linkParentsReal(p.Path, p.root(t), saved); err != nil {
			return err
		}
	}
	hash, err := p.digest(from)
	other, otherErr := p.digest(to)
	if errors.Is(err, os.ErrNotExist) && otherErr == nil && other == p.SHA256 {
		return nil
	}
	if p.Link && err == nil && hash == p.SHA256 && otherErr == nil && other == p.SHA256 {
		// The link was recreated with the same target, for example by a
		// skill installer. The other copy keeps that target, so drop this one.
		if !apply {
			return nil
		}
		return unlinkDuplicate(from)
	}
	if err != nil || hash != p.SHA256 || !errors.Is(otherErr, os.ErrNotExist) {
		return p.moveConflict(saved, forward, err == nil && hash == p.SHA256, otherErr)
	}
	if !apply {
		return nil
	}
	if forward {
		if err := privateDir(filepath.Join(p.root(t), ".cairn-undo-"+id)); err != nil {
			return err
		}
		if err := privateDir(filepath.Dir(to)); err != nil {
			return err
		}
	} else if err := os.MkdirAll(filepath.Dir(to), 0700); err != nil {
		return err
	}
	if err := unix.Renameat2(unix.AT_FDCWD, from, unix.AT_FDCWD, to, unix.RENAME_NOREPLACE); err != nil {
		return fmt.Errorf("%s: %w", p.Path, err)
	}
	return errors.Join(statefile.SyncDir(filepath.Dir(from)), statefile.SyncDir(filepath.Dir(to)))
}

// moveConflict names the paths involved and what the owner can do. intact
// reports whether the source of the move still holds the recorded bytes, and
// destination is the error from reading where the move would go.
func (p legacyPath) moveConflict(saved string, forward, intact bool, destination error) error {
	kind := "path"
	if p.Link {
		kind = "link"
	}
	if forward {
		return fmt.Errorf("%s: cannot move the Cairn %s aside to %s because one of them was edited or recreated; restore %s as it was when install ran and remove %s, then run the command again", p.Path, kind, saved, p.Path, saved)
	}
	if !intact {
		return fmt.Errorf("%s: cannot restore the Cairn %s because the copy saved at %s is missing or was edited; put the original back at %s, then run undo again", p.Path, kind, saved, saved)
	}
	if destination == nil {
		// Another tool, or the owner, published a new path where the old one was.
		return fmt.Errorf("%s: a new %s was created here after Cairn moved the original aside to %s; move the new %s away (or delete it if you do not need it), then run undo again to restore the original", p.Path, kind, saved, kind)
	}
	return fmt.Errorf("%s: cannot check the path before restoring the Cairn %s saved at %s: %w", p.Path, kind, saved, destination)
}

func (p legacyPath) restored(t Target, id string) bool {
	saved, err := p.backup(t, id)
	if err != nil {
		return false
	}
	_, err = os.Lstat(saved)
	if !errors.Is(err, os.ErrNotExist) {
		return false
	}
	hash, err := p.digest(p.Path)
	return err == nil && hash == p.SHA256
}

func (p legacyPath) checkRestore(t Target, id string, deferred []packageDir) error {
	saved, err := p.backup(t, id)
	if err != nil {
		return err
	}
	for _, d := range deferred {
		if d.Path == p.Path {
			hash, err := p.digest(saved)
			if err == nil && hash == p.SHA256 {
				return nil // the validated new package still occupies this path
			}
			return fmt.Errorf("%s: saved Cairn directory was edited", p.Path)
		}
	}
	return p.move(t, id, false, false)
}
