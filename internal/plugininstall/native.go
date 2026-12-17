//go:build linux

package plugininstall

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/halbritt/cairn/internal/installation"
	"github.com/halbritt/cairn/internal/pluginpkg"
	"golang.org/x/sys/unix"
)

type nativeClient struct {
	name, home, homeEnv, add, manifest string
	settings                           []string
}

type publication struct {
	id, root string
	packages map[string]installation.Package
}

func (p publication) cwd() string { return filepath.Dir(p.root) }

func (n nativeClient) command(ctx context.Context, cwd string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, n.name, args...)
	cmd.Dir = cwd
	cmd.Env = append(cmd.Environ(), n.homeEnv+"="+n.home)
	cmd.WaitDelay = 2 * time.Second
	return cmd
}

func (n nativeClient) run(ctx context.Context, p publication, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := n.command(ctx, p.cwd(), append([]string{"plugin"}, args...)...).Run(); err != nil {
		return fmt.Errorf("%s plugin %s: %w", n.name, strings.Join(args, " "), errors.Join(err, ctx.Err()))
	}
	return nil
}

func (n nativeClient) cache(p publication, name string) string {
	return filepath.Join(n.home, "plugins", "cache", p.id, name, p.packages[name].Version)
}

func (n nativeClient) checkPackage(p publication, name string) error {
	files, err := readPackage(n.cache(p, name))
	if err != nil {
		return err
	}
	if digestFiles(files) != p.packages[name].SHA256 {
		return fmt.Errorf("%s installed package differs from the rendered package", name)
	}
	return nil
}

func (n nativeClient) installPackages(ctx context.Context, p publication, commit func() error) (err error) {
	if err := os.MkdirAll(n.home, 0700); err != nil {
		return err
	}
	before := make([]edit, 0, len(n.settings))
	for _, name := range n.settings {
		path := filepath.Join(n.home, name)
		file, err := readFile(path)
		if err != nil {
			return err
		}
		before = append(before, edit{Path: path, Before: file})
	}
	cache := filepath.Join(n.home, "plugins", "cache", p.id)
	if _, err := os.Lstat(cache); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("plugin cache %s already exists or is inaccessible", cache)
	}
	defer func() {
		if err == nil {
			return
		}
		for _, file := range before {
			current, readErr := readFile(file.Path)
			if readErr != nil {
				err = errors.Join(err, readErr)
				continue
			}
			if restoreErr := writeFile(file.Path, current, file.Before); restoreErr != nil {
				err = errors.Join(err, fmt.Errorf("restore %s: %w", file.Path, restoreErr))
			}
		}
		err = errors.Join(err, os.RemoveAll(cache))
	}()
	if err = n.run(ctx, p, "marketplace", "add", p.root); err != nil {
		return err
	}
	for _, name := range []string{pluginpkg.RuntimeName, pluginpkg.SkillName} {
		if err = n.run(ctx, p, n.add, name+"@"+p.id); err != nil {
			return err
		}
		if err = n.checkPackage(p, name); err != nil {
			return err
		}
	}
	return commit()
}

func digest(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func digestProgram(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func digestFiles(files pluginpkg.Files) string {
	hash := sha256.New()
	for _, path := range slices.Sorted(maps.Keys(files)) {
		fmt.Fprintf(hash, "%s\x00%d\x00", path, len(files[path]))
		hash.Write(files[path])
	}
	return hex.EncodeToString(hash.Sum(nil))
}

func readPackage(dir string) (pluginpkg.Files, error) {
	files := pluginpkg.Files{}
	err := fs.WalkDir(os.DirFS(dir), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		f, err := readFile(filepath.Join(dir, filepath.FromSlash(path)))
		if err == nil {
			files[path] = f.Bytes
		}
		return err
	})
	return files, err
}

func writePackages(p publication, catalog pluginpkg.Files, packages pluginpkg.Packages, manifest string) error {
	if err := os.Mkdir(p.root, 0700); err != nil {
		return err
	}
	for name, files := range packages {
		var m struct {
			Version string `json:"version"`
		}
		if err := jsonObject(files[manifest], &m); err != nil {
			return fmt.Errorf("%s package manifest: %w", name, err)
		}
		entry := installation.Package{Version: m.Version, SHA256: digestFiles(files)}
		if err := entry.Validate(); err != nil {
			return err
		}
		p.packages[name] = entry
		for path, body := range files {
			catalog[filepath.ToSlash(filepath.Join("plugins", name, path))] = body
		}
	}
	return writeTree(p.root, catalog)
}

func writeTree(root string, files pluginpkg.Files) error {
	for path, body := range files {
		target := filepath.Join(root, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			return err
		}
		if err := os.WriteFile(target, body, 0600); err != nil {
			return err
		}
	}
	return nil
}

func (p publication) hooks() (map[string]string, error) {
	path := filepath.Join(p.root, "plugins", "cairn", "hooks", "hooks.json")
	f, err := readFile(path)
	if err != nil {
		return nil, err
	}
	var hooks struct {
		Events map[string][]struct {
			Hooks []hookRow `json:"hooks"`
		} `json:"hooks"`
	}
	if err := jsonObject(f.Bytes, &hooks); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	commands := map[string]string{}
	for event, groups := range hooks.Events {
		if len(event) == 0 || len(groups) != 1 || len(groups[0].Hooks) != 1 || groups[0].Hooks[0].Command == "" {
			return nil, fmt.Errorf("%s: unexpected rendered hook structure", path)
		}
		commands[strings.ToLower(event[:1])+event[1:]] = groups[0].Hooks[0].Command
	}
	if len(commands) == 0 {
		return nil, errors.New("rendered package has no hooks")
	}
	return commands, nil
}

func (n nativeClient) manifestPath() string { return n.manifest }

func (n nativeClient) skillRoots(p publication) []string {
	return []string{filepath.Join(p.root, "plugins", pluginpkg.SkillName), n.cache(p, pluginpkg.SkillName)}
}

// Skill content can be replaced at its existing locations without invoking a
// native reinstall, which could re-enable a plugin the user disabled.
func (s Service) refreshSkill(ctx context.Context, opts InstallOptions, rec installation.Record, p publication, h harness) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	files, err := pluginpkg.Render(opts.Assets, pluginpkg.Options{
		Harness: string(rec.Harness), InstallationID: rec.ID, Access: string(rec.Access),
		CairnPath: opts.CairnBinary, LifecyclePath: opts.LifecycleBinary,
	})
	if err != nil {
		return err
	}
	// Program-path or runtime-manifest changes require a new review. Check the
	// existing package independently of the chosen assets or install invocation.
	name := pluginpkg.SkillName
	next := files[name]
	previous := p.packages[name]
	sum := digestFiles(next)
	if sum == previous.SHA256 {
		return nil
	}
	roots := h.skillRoots(p)
	for _, root := range roots {
		current, err := readPackage(root)
		if err != nil || digestFiles(current) != previous.SHA256 || !bytes.Equal(current[h.manifestPath()], next[h.manifestPath()]) {
			return fmt.Errorf("%s: existing skill files or the new skill manifest differ from the installed version", root)
		}
	}
	type replacement struct{ path, temp string }
	staged := make([]replacement, 0, len(roots))
	published := 0
	defer func() {
		for _, item := range staged {
			_ = os.RemoveAll(item.temp)
		}
	}()
	flip := func(item replacement) error {
		return unix.Renameat2(unix.AT_FDCWD, item.path, unix.AT_FDCWD, item.temp, unix.RENAME_EXCHANGE)
	}
	rollback := func(err error) error {
		for i := published - 1; i >= 0; i-- {
			if flipErr := flip(staged[i]); flipErr != nil {
				err = errors.Join(err, fmt.Errorf("restore skill files in %s: %w (backup %s)", staged[i].path, flipErr, staged[i].temp))
				staged[i].temp = ""
			}
		}
		return err
	}
	for _, root := range roots {
		temp, err := os.MkdirTemp(filepath.Dir(root), ".cairn-skill-*")
		if err != nil {
			return rollback(err)
		}
		staged = append(staged, replacement{root, temp})
		if err := writeTree(temp, next); err != nil {
			return rollback(err)
		}
	}
	for _, item := range staged {
		if err := flip(item); err != nil {
			return rollback(err)
		}
		published++
	}
	_, err = s.Store.Update(rec.ID, func(r *installation.Record) error {
		if r.Packages[name] != previous {
			return errors.New("skill package changed during refresh")
		}
		r.Packages[name] = installation.Package{Version: previous.Version, SHA256: sum}
		return nil
	})
	if err != nil {
		actual, loadErr := s.Store.Load(rec.ID)
		if loadErr != nil || actual.Packages[name].SHA256 != sum {
			return rollback(errors.Join(err, loadErr))
		}
	}
	return err
}
