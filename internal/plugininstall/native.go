//go:build linux

package plugininstall

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/halbritt/cairn/internal/configedit"
	"github.com/halbritt/cairn/internal/installation"
	"github.com/halbritt/cairn/internal/pluginpkg"
	"github.com/halbritt/cairn/internal/statefile"
	"golang.org/x/sys/unix"
)

type nativeClient struct {
	name, home, homeEnv, add, manifest string
}

type publication struct {
	id, root string
	kind     installation.Harness
	state    installation.State
	roles    installation.Roles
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

// Native clients generate the registration in a private account. Only the
// owned registration entries and verified package directories are published.
func (n nativeClient) packagePlan(ctx context.Context, p publication, step func(string) error) ([]entry, []packageDir, error) {
	stage := filepath.Join(p.cwd(), "."+p.id+"-native")
	if err := step("prepare native account"); err != nil {
		return nil, nil, err
	}
	if err := os.Mkdir(stage, 0700); err != nil {
		return nil, nil, err
	}
	defer os.RemoveAll(stage)
	if err := os.MkdirAll(n.home, 0700); err != nil {
		return nil, nil, err
	}
	test := n
	test.home = stage
	run := func(args ...string) error {
		if err := step(strings.Join(args, " ")); err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		cmd := test.command(ctx, p.cwd(), append([]string{"plugin"}, args...)...)
		cmd.Env = append(cmd.Env, "HOME="+stage, "XDG_CONFIG_HOME="+filepath.Join(stage, "config"),
			"XDG_CACHE_HOME="+filepath.Join(stage, "cache"), "XDG_DATA_HOME="+filepath.Join(stage, "data"),
			"XDG_STATE_HOME="+filepath.Join(stage, "state"), "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1")
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("%s plugin %s: %w", n.name, strings.Join(args, " "), errors.Join(err, ctx.Err()))
		}
		return nil
	}
	if err := run("marketplace", "add", p.root); err != nil {
		return nil, nil, err
	}
	var dirs []packageDir
	for _, name := range []string{pluginpkg.RuntimeName, pluginpkg.SkillName} {
		if err := run(n.add, name+"@"+p.id); err != nil {
			return nil, nil, err
		}
		if err := test.checkPackage(p, name); err != nil {
			return nil, nil, err
		}
		path := n.cache(p, name)
		dirs = append(dirs, packageDir{
			Path: path, Source: filepath.Join(p.root, "plugins", name), SHA256: p.packages[name].SHA256,
			Prune: []string{filepath.Dir(path), filepath.Dir(filepath.Dir(path))},
		})
	}
	var entries []entry
	if n.name == "codex" {
		raw, err := readFile(filepath.Join(stage, "config.toml"))
		if err != nil {
			return nil, nil, err
		}
		for _, item := range [][2]string{{"marketplaces", p.id}, {"plugins", "cairn@" + p.id}, {"plugins", "cairn-skill@" + p.id}} {
			start, end, err := configedit.TOMLTable(raw.Bytes, item[0], item[1])
			if err != nil {
				return nil, nil, err
			}
			entries = append(entries, entry{Path: filepath.Join(n.home, "config.toml"), After: raw.Bytes[start:end], Added: true})
		}
	} else {
		locs := []struct {
			file string
			key  []string
		}{
			{"settings.json", []string{"extraKnownMarketplaces", p.id}},
			{"plugins/known_marketplaces.json", []string{p.id}},
			{"settings.json", []string{"enabledPlugins", "cairn@" + p.id}},
			{"settings.json", []string{"enabledPlugins", "cairn-skill@" + p.id}},
			{"plugins/installed_plugins.json", []string{"plugins", "cairn@" + p.id}},
			{"plugins/installed_plugins.json", []string{"plugins", "cairn-skill@" + p.id}},
		}
		for _, loc := range locs {
			f, err := readFile(filepath.Join(stage, loc.file))
			if err != nil {
				return nil, nil, err
			}
			start, end, err := jsonLookup(f.Bytes, loc.key)
			if err != nil || start < 0 {
				return nil, nil, fmt.Errorf("native Claude registration is missing %s %v", loc.file, loc.key)
			}
			body := f.Bytes[start:end]
			e := entry{Path: filepath.Join(n.home, loc.file), Key: loc.key, After: body, Added: true}
			if loc.file == "plugins/installed_plugins.json" {
				e.Default = []byte(`{"version":2}`)
				var records []map[string]json.RawMessage
				if err := json.Unmarshal(body, &records); err != nil || len(records) != 1 {
					return nil, nil, errors.New("unexpected native Claude install registration")
				}
				name, _, _ := strings.Cut(loc.key[1], "@")
				if !jsonEqual(records[0]["installPath"], quoted(test.cache(p, name))) {
					return nil, nil, errors.New("unexpected native Claude cache path")
				}
				records[0]["installPath"] = quoted(n.cache(p, name))
				e.After, _ = json.Marshal(records)
			}
			entries = append(entries, e)
		}
	}
	return entries, dirs, nil
}

func quoted(s string) []byte { raw, _ := json.Marshal(s); return raw }

type packageDir struct {
	Path, Source, SHA256 string
	Prune                []string
	DataPrune            []string `json:",omitempty"`
	StageRoot            string
}

func (d packageDir) check(present bool) error {
	if !present {
		if _, err := os.Lstat(d.Path); errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("%s: package directory already exists", d.Path)
	}
	files, err := readPackage(d.Path)
	if err != nil {
		return err
	}
	if digestFiles(files) != d.SHA256 {
		return fmt.Errorf("%s: installed package was edited", d.Path)
	}
	return nil
}

// Changes only selected directories. Its caller persists the entire plan
// before the first change, so a harness may publish any number together.
func (d packageDir) apply(present bool) error {
	parent := filepath.Dir(d.Path)
	stageRoot := d.StageRoot
	if stageRoot == "" {
		stageRoot = parent
	}
	stage := filepath.Join(stageRoot, ".cairn-publish-"+digest([]byte(d.Path))[:16])
	if err := os.RemoveAll(stage); err != nil {
		return err
	}
	if !present {
		if err := os.RemoveAll(d.Path); err != nil {
			return err
		}
		if err := statefile.SyncDir(parent); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		for _, dir := range d.Prune {
			info, err := os.Lstat(dir)
			if errors.Is(err, os.ErrNotExist) || err == nil && !info.IsDir() {
				continue
			}
			if err != nil {
				return err
			}
			if err := os.Remove(dir); err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, unix.ENOTEMPTY) {
				return err
			}
		}
		return nil
	}
	files, err := readPackage(d.Source)
	if err != nil {
		return err
	}
	if digestFiles(files) != d.SHA256 {
		return fmt.Errorf("%s: staged package was edited", d.Source)
	}
	if err := os.MkdirAll(parent, 0700); err != nil {
		return err
	}
	if err := os.MkdirAll(stage, 0700); err != nil {
		return err
	}
	if err := writeTree(stage, files); err != nil {
		return err
	}
	if err := unix.Renameat2(unix.AT_FDCWD, stage, unix.AT_FDCWD, d.Path, unix.RENAME_NOREPLACE); err != nil {
		return err
	}
	return statefile.SyncDir(parent)
}

// Record only absent parents, in the order to remove them when empty.
func missingDirectories(start, stop string) []string {
	var dirs []string
	for dir := start; dir != stop && dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
			break
		}
		dirs = append(dirs, dir)
	}
	return dirs
}

func digest(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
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
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s: package is not a directory", dir)
	}
	files := pluginpkg.Files{}
	err = fs.WalkDir(os.DirFS(dir), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if source := pythonBytecodeSource(path); source != "" && d.Type().IsRegular() {
			if info, err := os.Lstat(filepath.Join(dir, source)); err == nil && info.Mode().IsRegular() {
				return nil
			}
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
		meta := files[manifest]
		if p.kind == installation.HarnessHermes && name != pluginpkg.SkillName {
			meta = files["installation.json"]
		}
		if err := jsonObject(meta, &m); err != nil {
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
	runtime := filepath.Join(p.root, "plugins", "cairn")
	switch p.kind {
	case installation.HarnessMuse:
		var manifest museManifest
		if err := readJSONObject(filepath.Join(runtime, ".muse-plugin", "plugin.json"), &manifest); err != nil {
			return nil, err
		}
		commands := map[string]string{}
		for _, hook := range manifest.Capabilities.Hooks {
			commands[hook.ID] = displayArgv(hook.Command)
		}
		return commands, nil
	case installation.HarnessAgy:
		var namespaces map[string]map[string][]hookRow
		if err := readJSONObject(filepath.Join(runtime, "hooks.json"), &namespaces); err != nil {
			return nil, err
		}
		commands := map[string]string{}
		for event, rows := range namespaces["cairn"] {
			if len(rows) != 1 {
				return nil, fmt.Errorf("unexpected Antigravity hook list for %s", event)
			}
			commands[event] = rows[0].Command
		}
		return commands, nil
	case installation.HarnessOpenCode:
		var config struct{ HookCommand []string }
		if err := readJSONObject(filepath.Join(runtime, "cairn.json"), &config); err != nil {
			return nil, err
		}
		return map[string]string{"dispatch": displayArgv(config.HookCommand)}, nil
	case installation.HarnessHermes:
		commands := map[string]string{}
		for _, name := range []string{"cairn", "cairn-coordination"} {
			var config struct{ Commands map[string][]string }
			if err := readJSONObject(filepath.Join(p.root, "plugins", name, "installation.json"), &config); err != nil {
				return nil, err
			}
			for event, argv := range config.Commands {
				commands[event] = displayArgv(argv)
			}
		}
		return commands, nil
	}
	path := filepath.Join(runtime, "hooks", "hooks.json")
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

type skillSwap struct{ Path, Temp string }
type skillRefresh struct {
	SkillOnly bool `json:"skill_only,omitempty"`
	Old, New  string
	Swaps     []skillSwap
	Muse      *museSkillUpdate
}

func (r skillRefresh) recover(want string) error {
	if want != r.Old && want != r.New {
		return errors.New("skill refresh and installation record disagree")
	}
	for _, item := range r.Swaps {
		files, err := readPackage(item.Path)
		if err != nil {
			return err
		}
		got := digestFiles(files)
		if got != want {
			if got != r.Old && got != r.New {
				return fmt.Errorf("%s: skill was edited during refresh", item.Path)
			}
			staged, err := readPackage(item.Temp)
			if err != nil || digestFiles(staged) != want {
				return fmt.Errorf("%s: cannot recover the selected skill package", item.Temp)
			}
			if err := item.exchange(); err != nil {
				return err
			}
		}
		if err := os.RemoveAll(item.Temp); err != nil {
			return err
		}
	}
	return nil
}

func (item skillSwap) exchange() error {
	return unix.Renameat2(unix.AT_FDCWD, item.Path, unix.AT_FDCWD, item.Temp, unix.RENAME_EXCHANGE)
}

// Refresh only skill content. Invoking the native installer again could
// re-enable a plugin the user disabled.
func (s Service) refreshSkill(ctx context.Context, opts InstallOptions, rec installation.Record, p publication, h harness, j journal, save func(journal) error, skillOnly bool) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	cairnHome, err := s.codexCairnHome(rec.Harness)
	if err != nil {
		return err
	}
	files, err := pluginpkg.Render(opts.Assets, pluginpkg.Options{
		Harness: string(rec.Harness), InstallationID: rec.ID, Access: string(rec.Access),
		CairnPath: opts.CairnBinary, LifecyclePath: opts.LifecycleBinary, Collection: rec.Connection.Collection,
		CairnHome: cairnHome,
	})
	if err != nil {
		return err
	}
	name := pluginpkg.SkillName
	next, previous := files[name], rec.Packages[name]
	roots := h.skillRoots(p)
	if skillOnly {
		// Keep package files outside skills/ byte-for-byte, including the
		// Hermes MCP command pointing at its original Cairn executable.
		current, err := readPackage(roots[0])
		if err != nil || digestFiles(current) != previous.SHA256 {
			return fmt.Errorf("%s: existing skill package differs from the installed version", roots[0])
		}
		if !bytes.Equal(current[h.manifestPath()], next[h.manifestPath()]) {
			return fmt.Errorf("%s: the new skill manifest differs from the installed version", roots[0])
		}
		maps.DeleteFunc(next, func(path string, _ []byte) bool { return !strings.HasPrefix(path, "skills/") })
		for path, data := range current {
			if !strings.HasPrefix(path, "skills/") {
				next[path] = data
			}
		}
	}
	sum := digestFiles(next)
	if !skillOnly && sum == previous.SHA256 {
		return nil
	}
	refresh := skillRefresh{Old: previous.SHA256, New: sum, SkillOnly: skillOnly}
	for _, root := range roots {
		current, err := readPackage(root)
		if err != nil || digestFiles(current) != previous.SHA256 || !bytes.Equal(current[h.manifestPath()], next[h.manifestPath()]) {
			return fmt.Errorf("%s: existing skill files or the new skill manifest differ from the installed version", root)
		}
		temp := root + ".cairn-refresh-" + rec.ID
		if _, err := os.Lstat(temp); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%s: refresh staging directory is already present", temp)
		}
		refresh.Swaps = append(refresh.Swaps, skillSwap{root, temp})
	}
	if sum == previous.SHA256 {
		return nil
	}
	j.Operation, j.Step, j.Skill = "refresh", "refresh skill directories", &refresh
	if err := save(j); err != nil {
		return err
	}
	defer func() {
		actual, readErr := s.Store.Load(rec.ID)
		if readErr == nil {
			_, _, readErr = s.recover(j, actual, save)
		}
		err = errors.Join(err, readErr)
	}()
	for _, item := range refresh.Swaps {
		if err := os.Mkdir(item.Temp, 0700); err != nil {
			return err
		}
		if err := writeTree(item.Temp, next); err != nil {
			return err
		}
	}
	if m, ok := h.(muse); ok {
		step := func(description string) error { j.Step = description; return save(j) }
		update, err := m.planSkillUpdate(ctx, p, refresh.Swaps[0], j, sum, step)
		if err != nil {
			return err
		}
		refresh.Muse = update
		if err := step("publish Muse skill cache and registration"); err != nil {
			return err
		}
		next := update.Next
		next.Source = refresh.Swaps[0].Temp
		if err := next.apply(true); err != nil {
			return err
		}
		if err := update.registration(j.ID, true); err != nil {
			return err
		}
	}
	for _, item := range refresh.Swaps {
		if err := item.exchange(); err != nil {
			return err
		}
	}
	_, err = s.Store.Update(rec.ID, func(r *installation.Record) error {
		if r.Packages[name] != previous {
			return errors.New("skill package changed during refresh")
		}
		r.Packages[name] = installation.Package{Version: previous.Version, SHA256: sum}
		return nil
	})
	return err
}
