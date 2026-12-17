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
	relative, err := filepath.Rel(t.Home, p.Path)
	if err != nil || relative == "." || !filepath.IsLocal(relative) {
		return "", fmt.Errorf("%s: legacy plugin path is outside its account", p.Path)
	}
	// Hermes also discovers hidden subdirectories of its plugins directory.
	// Keep retained copies outside every native plugin and skill directory.
	return filepath.Join(t.Home, ".cairn-undo-"+id, relative), nil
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
	hash, err := p.digest(from)
	other, otherErr := p.digest(to)
	if errors.Is(err, os.ErrNotExist) && otherErr == nil && other == p.SHA256 {
		return nil
	}
	if err != nil || hash != p.SHA256 || !errors.Is(otherErr, os.ErrNotExist) {
		return fmt.Errorf("%s: cannot move the saved Cairn path because a path was edited or recreated", p.Path)
	}
	if !apply {
		return nil
	}
	if forward {
		if err := privateDir(filepath.Join(t.Home, ".cairn-undo-"+id)); err != nil {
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
