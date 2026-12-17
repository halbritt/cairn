//go:build linux

package plugininstall

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/halbritt/cairn/internal/installation"
	"github.com/halbritt/cairn/internal/lifecycle/harnesshook"
	"github.com/halbritt/cairn/internal/pluginpkg"
)

type muse struct{ home string }

type museManifest struct {
	Name         string
	Capabilities struct {
		Hooks []struct {
			ID, Event string
			Command   []string
		}
	}
}

type museRegistration struct {
	Enabled bool
	Cache   string `json:"cache_path"`
}

func (m muse) manifestPath() string { return ".muse-plugin/plugin.json" }

func envOr(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func (m muse) configRoot() string {
	if data := os.Getenv("XDG_DATA_HOME"); data != "" && m.home == filepath.Join(data, "muse") {
		home, _ := os.UserHomeDir()
		return envOr("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	}
	if home, ok := strings.CutSuffix(m.home, "/.local/share/muse"); ok {
		return envOr("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	}
	return envOr("XDG_CONFIG_HOME", filepath.Join(filepath.Dir(m.home), "config"))
}

func (m muse) registry() string { return filepath.Join(m.home, "plugins", "installed.json") }

func museEntries(path string) (map[string]json.RawMessage, error) {
	var reg struct{ Plugins map[string]json.RawMessage }
	err := readJSONObject(path, &reg)
	if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	return reg.Plugins, err
}

func (m muse) packageInfo(path string, raw json.RawMessage) (museRegistration, string, error) {
	var rec museRegistration
	if err := json.Unmarshal(raw, &rec); err != nil {
		return rec, "", fmt.Errorf("%s: invalid installed plugin", path)
	}
	if !filepath.IsLocal(rec.Cache) || !strings.HasPrefix(filepath.ToSlash(rec.Cache), "plugins/cache/") {
		return rec, "", fmt.Errorf("%s: invalid installed plugin cache path", path)
	}
	return rec, filepath.Join(m.home, rec.Cache), nil
}

func (m muse) locate(project string) (legacy, error) {
	l := legacy{idleWake: "Muse does not support idle wake."}
	reg, err := museEntries(m.registry())
	if err != nil {
		return l, err
	}
	if raw := reg["cairn"]; raw != nil {
		old, dir, err := m.packageInfo(m.registry(), raw)
		if err != nil {
			return l, err
		}
		// The native ID is also used on a fresh account. Only the package
		// with the old launcher is a legacy registration.
		marker, err := readFile(filepath.Join(dir, "mcp", "launch.sh"))
		if err != nil {
			return l, err
		}
		if marker.Bytes != nil {
			if !old.Enabled {
				l.blockers = append(l.blockers, m.registry()+" plugins.cairn is explicitly disabled")
			}
			l.edits = append(l.edits, entry{Path: m.registry(), Key: []string{"plugins", "cairn"}, Before: raw})
			home, _ := os.UserHomeDir()
			if root, ok := strings.CutSuffix(m.home, "/.local/share/muse"); ok {
				home = root
			}
			selection := filepath.Join(home, ".config", "cairn", "lifecycle", "muse", "hook-selection.json")
			selected, err := harnesshook.ReadSelection(selection)
			if err != nil {
				return l, err
			}
			if selected != nil {
				if selected.Harness != "muse" {
					return l, fmt.Errorf("%s belongs to another harness", selection)
				}
				for _, row := range selected.Hooks {
					if err := l.hookProfile(selection, row.Event, row.Role, row.Argv); err != nil {
						return l, err
					}
				}
			}
			// Match the defaults of the shipped legacy MCP launcher.
			conn := installation.Connection{
				Socket:     envOr("CAIRN_SOCKET", filepath.Join(home, ".local/share/cairn/api.sock")),
				TokenFile:  envOr("CAIRN_TOKEN_FILE", filepath.Join(home, ".local/share/cairn/hosted-agent.token")),
				Collection: envOr("CAIRN_REPO", filepath.Join(home, "git/cairn")), Destination: "hosted",
			}
			l.servers = append(l.servers, conn)
			if os.Getenv("CAIRN_MESSAGING") == "0" {
				l.access = installation.AccessMemory
			} else {
				l.access = installation.AccessMessaging
			}
		}
	}
	settings := filepath.Join(m.configRoot(), "muse", "settings.json")
	user, err := optionalObject(settings)
	if err != nil {
		return l, err
	}
	if err := l.mcpJSON(settings, []string{"mcpServers"}, user, true); err != nil {
		return l, err
	}
	err = eachProject(project, m.home, func(dir string) error {
		for _, path := range []string{filepath.Join(dir, ".mcp.json"), filepath.Join(dir, ".muse", "settings.json")} {
			project, err := optionalObject(path)
			if err != nil {
				return err
			}
			if err := l.mcpJSON(path, []string{"mcpServers"}, project, false); err != nil {
				return err
			}
		}
		for _, path := range []string{filepath.Join(dir, ".muse", "plugins", "installed.json"), filepath.Join(dir, ".muse-plugin", "plugin.json")} {
			f, err := readFile(path)
			if err != nil {
				return err
			}
			if strings.Contains(string(f.Bytes), "cairn") {
				l.blockers = append(l.blockers, path)
			}
		}
		return nil
	})
	return l, err
}

func (m muse) render(_ InstallOptions, r installation.Record, old legacy, files pluginpkg.Packages) error {
	if slices.ContainsFunc(old.edits, func(e entry) bool { return e.Path == m.registry() }) {
		var manifest map[string]json.RawMessage
		if err := jsonObject(files["cairn"][m.manifestPath()], &manifest); err != nil {
			return err
		}
		manifest["name"] = quoted(r.ID)
		body, err := json.MarshalIndent(manifest, "", "  ")
		if err != nil {
			return err
		}
		files["cairn"][m.manifestPath()] = append(body, '\n')
	}
	return nil
}

func (m muse) runtimeID(p publication) string {
	var manifest museManifest
	_ = readJSONObject(filepath.Join(p.plugin("cairn"), m.manifestPath()), &manifest)
	return manifest.Name
}

func (m muse) skillRoots(p publication) []string { return []string{p.plugin("cairn-skill")} }

func (m muse) packagePlan(ctx context.Context, p publication, step func(string) error) (entries []entry, dirs []packageDir, err error) {
	err = nativeStage(p, step, func(stage string) error {
		scratch := muse{filepath.Join(stage, "data", "muse")}
		for _, name := range []string{"cairn", "cairn-skill"} {
			if err := step("muse plugins install " + name); err != nil {
				return err
			}
			if _, err := localClient(ctx, "muse", stage, nil, "plugins", "install", p.plugin(name), "--scope", "user", "--json"); err != nil {
				return err
			}
			id := name
			if name == "cairn" {
				id = m.runtimeID(p)
			}
			reg, err := museEntries(scratch.registry())
			if err != nil {
				return err
			}
			info, from, err := scratch.packageInfo(scratch.registry(), reg[id])
			if err != nil {
				return err
			}
			files, err := readPackage(from)
			if err != nil || digestFiles(files) != p.packages[name].SHA256 {
				return fmt.Errorf("Muse cached package %s differs from the rendered package", name)
			}
			entries = append(entries, entry{Path: m.registry(), Key: []string{"plugins", id}, After: reg[id], Added: true, Default: []byte("{\"version\":1}\n")})
			d := m.pruneCache(p.directory(name, filepath.Join(m.home, info.Cache)))
			d.DataPrune = missingDirectories(filepath.Join(m.home, "plugins", "data", id), filepath.Join(m.home, "plugins"))
			dirs = append(dirs, d)
		}
		return nil
	})
	return
}

func (m muse) manualSwitch() bool { return false }

func (m muse) splitPlan(entries []entry, dirs []packageDir, old legacy) ([]entry, []packageDir, []entry, []packageDir) {
	if slices.ContainsFunc(old.edits, func(e entry) bool { return e.Path == m.registry() }) {
		// Keep the legacy bundle's skill visible pending approval. Publish
		// the replacement skill when the legacy registration is removed.
		return entries[:1], dirs, entries[1:], nil
	}
	return entries, dirs, nil, nil
}

func (m muse) pruneCache(d packageDir) packageDir {
	d.Prune = missingDirectories(filepath.Dir(d.Path), filepath.Dir(filepath.Dir(m.home)))
	return d
}

func (m muse) approval(ctx context.Context, p publication) (string, error) {
	id := m.runtimeID(p)
	reg, err := museEntries(m.registry())
	if err != nil {
		return "", err
	}
	if reg[id] == nil {
		return "disabled", nil
	}
	info, dir, err := m.packageInfo(m.registry(), reg[id])
	if err != nil {
		return "", err
	}
	if !info.Enabled {
		return "disabled", nil
	}
	files, err := readPackage(dir)
	if err != nil || digestFiles(files) != p.packages["cairn"].SHA256 {
		return "changed", nil
	}
	stage, err := os.MkdirTemp(p.cwd(), ".muse-readback-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stage)
	data := filepath.Dir(m.home)
	if filepath.Base(m.home) != "muse" {
		return "", fmt.Errorf("Muse --home must name the muse directory under its XDG data root")
	}
	body, err := localClient(ctx, "muse", stage, []string{"XDG_CONFIG_HOME=" + m.configRoot(), "XDG_DATA_HOME=" + data}, "plugins", "inspect", id, "--json")
	if err != nil {
		return "", err
	}
	var result struct {
		Active       bool
		Capabilities []struct {
			Status    string
			Candidate struct {
				ID   string `json:"capability_id"`
				Kind string
			}
		} `json:"runtime_capabilities"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return "", err
	}
	if !result.Active {
		return "disabled", nil
	}
	want, err := p.hooks()
	if err != nil {
		return "", err
	}
	want["mcp:cairn"] = ""
	state := "waiting for approval"
	for _, cap := range result.Capabilities {
		name := cap.Candidate.ID
		if cap.Candidate.Kind == "mcp_server" {
			name = "mcp:" + name
		}
		if _, needed := want[name]; !needed {
			continue
		}
		switch cap.Status {
		case "trusted_enabled":
			delete(want, name)
		case "trusted_disabled", "disabled":
			return "disabled", nil
		case "changed", "definition_changed", "trusted_changed":
			state = "changed"
		}
	}
	if len(want) != 0 {
		return state, nil
	}
	return "approved", nil
}

func (m muse) instructions() string {
	return "Review and approve the runtime package with muse plugins approve."
}
func (m muse) instructionsFor(p publication) string {
	return "In the selected Muse account, run muse plugins approve " + m.runtimeID(p) + " after reviewing its hooks and tools. The workspace must be trusted."
}

// Muse records a content-addressed native cache directory. Refresh its skill
// through the native package builder without touching the runtime registration.
type museSkillUpdate struct {
	Registry      string
	Before, After json.RawMessage
	Old, Next     packageDir
}

func (m muse) planSkillUpdate(ctx context.Context, p publication, swap skillSwap, j journal, hash string, step func(string) error) (*museSkillUpdate, error) {
	reg, err := museEntries(m.registry())
	if err != nil {
		return nil, err
	}
	old := reg["cairn-skill"]
	if old == nil && p.state == installation.StatePending {
		return nil, errors.New("switch the pending Muse installation, then rerun install to refresh its skill")
	}
	var update *museSkillUpdate
	err = nativeStage(p, step, func(stage string) error {
		if err := step("muse plugins install cairn-skill in disposable account"); err != nil {
			return err
		}
		if _, err := localClient(ctx, "muse", stage, nil, "plugins", "install", swap.Temp, "--scope", "user", "--json"); err != nil {
			return err
		}
		scratch := muse{filepath.Join(stage, "data", "muse")}
		reg, err := museEntries(scratch.registry())
		if err != nil {
			return err
		}
		item, installed, err := scratch.packageInfo(scratch.registry(), reg["cairn-skill"])
		if err != nil {
			return err
		}
		files, err := readPackage(installed)
		if err != nil || digestFiles(files) != hash {
			return errors.New("Muse skill cache differs from the refreshed package")
		}
		_, oldPath, err := m.packageInfo(m.registry(), old)
		if err != nil {
			return err
		}
		at := slices.IndexFunc(j.Dirs, func(d packageDir) bool { return d.Path == oldPath && d.Source == swap.Path })
		if at < 0 {
			return errors.New("Muse skill cache is missing from the installation transaction")
		}
		next := packageDir{Path: filepath.Join(m.home, item.Cache), Source: swap.Path, SHA256: hash}
		if err := next.check(false); err != nil {
			return err
		}
		previous := j.Dirs[at]
		next = m.pruneCache(next)
		next.Prune = append(next.Prune, previous.Prune...)
		next.DataPrune = previous.DataPrune
		previous.SHA256 = j.Skill.Old
		update = &museSkillUpdate{Registry: m.registry(), Before: old, After: reg["cairn-skill"], Old: previous, Next: next}
		return nil
	})
	return update, err
}

func (u museSkillUpdate) registration(id string, forward bool) error {
	f, err := readFile(u.Registry)
	if err != nil || f.Bytes == nil {
		return err
	}
	start, end, err := jsonLookup(f.Bytes, []string{"plugins", "cairn-skill"})
	if err != nil || start < 0 {
		return err
	}
	var installed, before, after map[string]json.RawMessage
	for _, item := range []struct {
		raw []byte
		out *map[string]json.RawMessage
	}{
		{f.Bytes[start:end], &installed}, {u.Before, &before}, {u.After, &after},
	} {
		if err := jsonObject(item.raw, item.out); err != nil {
			return err
		}
	}
	if !forward {
		before, after = after, before
	}
	// Preserve user enablement and source, even if changed during refresh.
	for _, key := range []string{"package_sha256", "manifest_sha256", "cache_path", "agent_definition_inventory", "version"} {
		cur := installed[key]
		if (cur == nil && after[key] == nil) || jsonEqual(cur, after[key]) {
			continue
		}
		if !(cur == nil && before[key] == nil) && !jsonEqual(cur, before[key]) {
			return fmt.Errorf("%s: Muse skill registration %s was edited", u.Registry, key)
		}
		if after[key] == nil {
			delete(installed, key)
		} else {
			installed[key] = after[key]
		}
	}
	next := snapshot{Bytes: splice(f.Bytes, start, end, jsonBytes(installed)), Mode: f.Mode}
	return writeFile(id, u.Registry, f, next)
}

func (u museSkillUpdate) finish(id string, commit bool, j *journal) error {
	if err := u.registration(id, commit); err != nil {
		return err
	}
	discard := u.Next
	if commit {
		discard = u.Old
		for i, d := range j.Dirs {
			if d.Path == u.Old.Path {
				j.Dirs[i] = u.Next
			}
		}
	}
	if _, err := os.Lstat(discard.Path); err == nil {
		if err := discard.check(true); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return discard.apply(false)
}
