//go:build linux

// Package plugininstall manages native plugin installation and reversible migration.
package plugininstall

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"github.com/halbritt/cairn/internal/installation"
	"github.com/halbritt/cairn/internal/pluginpkg"
	"github.com/halbritt/cairn/internal/statefile"
)

type harness interface {
	locate(project string) (legacy, error)
	skillRoots(publication) []string
	installPackages(context.Context, publication, func() error) error
	approval(context.Context, publication) (string, error)
	instructions() string
	manifestPath() string
}

func selectHarness(kind installation.Harness, home string) (harness, error) {
	switch kind {
	case installation.HarnessClaude:
		return newClaude(home), nil
	case installation.HarnessCodex:
		return newCodex(home), nil
	default:
		return nil, fmt.Errorf("plugin command supports claude and codex, got %q", kind)
	}
}

// Service manages installations in the chosen Cairn store.
type Service struct {
	Store   *installation.Store
	Project string
	stage   func(context.Context, installation.UnboundGenerationOptions) (installation.Generation, error)
	verify  func(context.Context, installation.Generation) error
}

type Target struct {
	Harness installation.Harness `json:"harness"`
	Home    string               `json:"home"`
}

type InstallOptions struct {
	Target
	Profile, Collection                     string
	CairnBinary, LifecycleBinary, ClaudeCLI string
	Assets                                  fs.FS
}

type Status struct {
	ID         string                  `json:"id"`
	Target     Target                  `json:"target"`
	State      installation.State      `json:"state"`
	Approval   string                  `json:"approval"`
	Generation string                  `json:"generation"`
	Connection installation.Connection `json:"connection"`
	Access     installation.Access     `json:"access"`
	Recall     bool                    `json:"recall"`
	Inbox      bool                    `json:"inbox"`
	Capture    bool                    `json:"capture"`
	IdleWake   string                  `json:"idle_wake"`
	Legacy     []string                `json:"legacy"`
	Restart    []string                `json:"sessions_to_restart,omitempty"`
}

type InstallResult struct {
	Status
	Instructions string   `json:"instructions"`
	HookCommands []string `json:"hook_commands"`
	CaptureInfo  string   `json:"capture_info"`
}

// DefaultHome selects a harness account directory, honoring its native variable.
func DefaultHome(kind installation.Harness) (string, error) {
	var env, sub string
	switch kind {
	case installation.HarnessClaude:
		env, sub = "CLAUDE_CONFIG_DIR", ".claude"
	case installation.HarnessCodex:
		env, sub = "CODEX_HOME", ".codex"
	default:
		return "", fmt.Errorf("unsupported harness %q", kind)
	}
	if dir := os.Getenv(env); dir != "" {
		return dir, nil
	}
	home, err := os.UserHomeDir()
	return filepath.Join(home, sub), err
}

func (t Target) canonical() (Target, error) {
	if t.Home == "" {
		home, err := DefaultHome(t.Harness)
		if err != nil {
			return t, err
		}
		t.Home = home
	}
	abs, err := filepath.Abs(t.Home)
	if err != nil {
		return t, err
	}
	resolved := abs
	for parent := abs; ; parent = filepath.Dir(parent) {
		real, err := filepath.EvalSymlinks(parent)
		if err == nil {
			suffix, _ := filepath.Rel(parent, abs)
			resolved = filepath.Join(real, suffix)
			break
		}
		if !errors.Is(err, os.ErrNotExist) || parent == "/" {
			return t, err
		}
	}
	if resolved == "/" {
		return t, errors.New("the harness home must be an account directory")
	}
	t.Home = resolved
	return t, nil
}

func (s Service) find(t Target) (installation.Record, error) {
	records, err := s.Store.List()
	if err != nil {
		return installation.Record{}, err
	}
	var selected installation.Record
	for _, r := range records {
		if r.Harness == t.Harness && r.Home == t.Home {
			if selected.ID != "" {
				return selected, errors.New("multiple installations claim this account")
			}
			selected = r
		}
	}
	return selected, nil
}

func (s Service) packageDir(id string) string { return filepath.Join(s.Store.Dir, "packages", id) }

func (s Service) publication(r installation.Record) publication {
	return publication{id: r.ID, root: s.packageDir(r.ID), packages: r.Packages}
}

func (s Service) withAccount(t Target, work func(harness, installation.Record, journal, func(journal) error) error) error {
	h, err := selectHarness(t.Harness, t.Home)
	if err != nil {
		return err
	}
	root := filepath.Join(s.Store.Dir, "transactions")
	if err := privateDir(root); err != nil {
		return err
	}
	key := digest([]byte(string(t.Harness) + "\x00" + t.Home))
	file := statefile.File[journal]{
		Path: filepath.Join(root, key+".json"), MaxBytes: 64 << 20,
		RequirePrivateDir: true, RequirePrivateFile: true, StrictJSON: true, NonBlocking: true,
	}
	return file.Update(func(j journal, save func(journal) error) (journal, bool, error) {
		j.backupPath = file.Path
		rec, err := s.find(t)
		if err == nil && j.InFlight {
			j, err = j.recover(rec, save)
		}
		if err == nil {
			err = work(h, rec, j, save)
		}
		return j, false, err
	})
}

func (s Service) Install(ctx context.Context, opts InstallOptions) (result InstallResult, err error) {
	opts.Target, err = opts.Target.canonical()
	if err != nil {
		return result, err
	}
	err = s.withAccount(opts.Target, func(h harness, rec installation.Record, j journal, save func(journal) error) error {
		old, err := h.locate(s.Project)
		if err != nil {
			return err
		}
		if err := old.check(); err != nil {
			return err
		}
		if rec.ID != "" {
			if err := s.checkRequestedConnection(rec.Connection, opts); err != nil {
				return err
			}
			if rec.ID != j.ID {
				return errors.New("the account's installation did not finish. Inspect the native plugin list and the installation record")
			}
			p := s.publication(rec)
			if err := s.upgradeUnbound(ctx, opts, rec); err != nil {
				return err
			}
			if err := s.refreshSkill(ctx, opts, rec, p, h); err != nil {
				return err
			}
			rec, err = s.Store.Load(rec.ID)
			if err != nil {
				return err
			}
			result, err = s.installResult(ctx, h, rec, s.publication(rec))
			return err
		}
		rec.ID, err = installation.NewID(opts.Harness)
		if err != nil {
			return err
		}
		rec.Schema, rec.Harness, rec.Home, rec.State = installation.RecordSchema, opts.Harness, opts.Home, installation.StatePending
		p := s.publication(rec)
		p.packages = make(map[string]installation.Package)
		source, err := legacySource(old)
		if err != nil {
			return err
		}
		if err := s.prepare(ctx, &rec, opts, old); err != nil {
			return err
		}
		if opts.Assets == nil {
			return errors.New("Cairn plugin assets are required")
		}
		files, err := pluginpkg.Render(opts.Assets, pluginpkg.Options{
			Harness: string(rec.Harness), InstallationID: rec.ID, Access: string(rec.Access),
			CairnPath: opts.CairnBinary, LifecyclePath: opts.LifecycleBinary,
		})
		if err != nil {
			return err
		}
		catalog, err := pluginpkg.RenderMarketplace(string(rec.Harness), rec.ID)
		if err != nil {
			return err
		}
		if err := privateDir(filepath.Dir(p.root)); err != nil {
			return err
		}
		if err := writePackages(p, catalog, files, h.manifestPath()); err != nil {
			return errors.Join(err, os.RemoveAll(p.root))
		}
		rec.Packages = p.packages
		if err := s.createRecord(rec); err != nil {
			return errors.Join(err, os.RemoveAll(p.root))
		}
		err = h.installPackages(ctx, p, func() error {
			if err := save(journal{ID: rec.ID, Source: source}); err != nil {
				return err
			}
			if len(old.edits) == 0 {
				next, err := s.Store.Update(rec.ID, func(next *installation.Record) error {
					next.State = installation.StateActive
					return nil
				})
				if err != nil {
					actual, loadErr := s.Store.Load(rec.ID)
					if loadErr != nil || actual.State != installation.StateActive {
						return errors.Join(err, loadErr)
					}
					next = actual
				}
				rec = next
			}
			return nil
		})
		if err != nil {
			return errors.Join(err, s.Store.Delete(p.id), os.RemoveAll(p.root))
		}
		result, err = s.installResult(ctx, h, rec, p)
		return err
	})
	return result, err
}

// Serialize registration across accounts so two different homes cannot
// concurrently adopt the same existing binding or coordination state directory.
func (s Service) createRecord(rec installation.Record) error {
	file := statefile.File[struct{}]{
		Path:              filepath.Join(s.Store.Dir, "transactions", "registration"),
		RequirePrivateDir: true, RequirePrivateFile: true,
	}
	return file.Update(func(state struct{}, _ func(struct{}) error) (struct{}, bool, error) {
		records, err := s.Store.List()
		if err != nil {
			return state, false, err
		}
		for _, existing := range records {
			if rec.Roles.Inbox && existing.Roles.Inbox && (rec.StateDir == existing.StateDir ||
				(rec.Connection == existing.Connection && rec.Binding == existing.Binding)) {
				err := fmt.Errorf("the existing Cairn binding or state directory is already used by installation %s", existing.ID)
				return state, false, err
			}
		}
		return state, false, s.Store.Create(rec)
	})
}

// An ordinary program upgrade keeps the registered marketplace and package
// bytes. The bound migration path keeps using the adopted receipt and image.
func (s Service) upgradeUnbound(ctx context.Context, opts InstallOptions, rec installation.Record) error {
	if rec.Generation == nil || rec.Generation.Bound {
		return nil
	}
	sum, err := digestProgram(opts.LifecycleBinary)
	if err != nil || sum == rec.Generation.Binary.SHA256 {
		return err
	}
	_, err = installation.UpgradeUnboundGeneration(ctx, s.Store, rec.ID, installation.UpgradeUnboundOptions{
		InstallRoot:         filepath.Join(s.Store.Dir, "runtime", rec.ID, "checked"),
		LifecycleBinaryPath: opts.LifecycleBinary, LifecycleBinarySHA256: sum,
		CairnBinary: opts.CairnBinary,
	})
	return err
}

func (s Service) installResult(ctx context.Context, h harness, rec installation.Record, p publication) (InstallResult, error) {
	commands, err := p.hooks()
	if err != nil {
		return InstallResult{}, err
	}
	result := InstallResult{Status: s.status(ctx, h, rec), Instructions: h.instructions()}
	for _, command := range commands {
		result.HookCommands = append(result.HookCommands, command)
	}
	slices.Sort(result.HookCommands)
	if rec.Roles.Capture {
		result.CaptureInfo = "Capture invokes the Claude command-line program with an excerpt of the conversation at compaction or session end."
	} else {
		result.CaptureInfo = "Capture is off."
	}
	return result, nil
}

func (l legacy) check() error {
	if len(l.blockers) == 0 {
		return nil
	}
	slices.Sort(l.blockers)
	return fmt.Errorf("Cairn plugin would bypass an existing configuration. Resolve %s", strings.Join(l.blockers, "; "))
}

var profileName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

func (s Service) requestedConnection(opts InstallOptions) (installation.Connection, error) {
	if !profileName.MatchString(opts.Profile) || opts.Collection == "" {
		return installation.Connection{}, errors.New("select a hosted profile with --profile NAME and --collection NAME")
	}
	dir := filepath.Dir(s.Store.Dir)
	conn := installation.Connection{
		Socket: filepath.Join(dir, "api.sock"), TokenFile: filepath.Join(dir, "event-profiles", opts.Profile+".token"),
		Collection: opts.Collection, Destination: "hosted",
	}
	return conn, conn.Validate()
}

func (s Service) checkRequestedConnection(current installation.Connection, opts InstallOptions) error {
	if opts.Profile == "" && opts.Collection == "" {
		return nil
	}
	want, err := s.requestedConnection(opts)
	if err != nil {
		return err
	}
	if want != current {
		return errors.New("requested profile or collection differs from the existing Cairn socket, token file, collection or destination")
	}
	return nil
}

func (s Service) prepare(ctx context.Context, rec *installation.Record, opts InstallOptions, old legacy) error {
	mem, memRaw, err := loadProfile(old.memory, *rec)
	if err != nil {
		return err
	}
	coord, coordRaw, err := loadProfile(old.coord, *rec)
	if err != nil {
		return err
	}
	conns := slices.Clone(old.servers)
	if memRaw != nil {
		conns = append(conns, mem.connection())
	}
	if coordRaw != nil {
		conns = append(conns, coord.connection())
	}
	if len(conns) == 0 {
		rec.Connection, err = s.requestedConnection(opts)
		if err != nil {
			return err
		}
	} else {
		rec.Connection = conns[0]
		for _, conn := range conns[1:] {
			if conn != rec.Connection {
				return errors.New("legacy Cairn settings disagree on socket, token file, collection or destination")
			}
		}
		if err := s.checkRequestedConnection(rec.Connection, opts); err != nil {
			return err
		}
	}
	if err := rec.Connection.Validate(); err != nil {
		return err
	}
	if rec.Connection.Destination != "hosted" {
		return errors.New("a local-destination Cairn profile cannot be used by this hosted harness plugin")
	}
	if err := checkProfileMetadata(rec.Connection); err != nil {
		return err
	}
	// Check shape only. Credentials are opened by the authenticated runtime.
	token, err := os.Lstat(rec.Connection.TokenFile)
	if err != nil {
		return fmt.Errorf("inspect the selected profile token: %w", err)
	}
	owner, ok := token.Sys().(*syscall.Stat_t)
	if !ok || owner.Uid != uint32(os.Geteuid()) || !token.Mode().IsRegular() || token.Mode().Perm()&0077 != 0 {
		return errors.New("the selected Cairn profile needs a token file owned by this user with private permissions")
	}
	rec.Access = old.access
	if rec.Access == "" {
		rec.Access = installation.AccessMessaging
		if coordRaw == nil && memRaw != nil {
			rec.Access = installation.AccessMemory
		}
	}
	if rec.Access != installation.AccessMessaging && coordRaw != nil {
		return errors.New("legacy Cairn inbox hooks and MCP access disagree")
	}
	if rec.Access == installation.AccessReadOnly && memRaw != nil {
		return errors.New("legacy read-only Cairn MCP settings conflict with a memory hook")
	}
	if mem.BindingFile != "" && coord.BindingFile != "" && mem.BindingFile != coord.BindingFile {
		return errors.New("legacy Cairn profiles disagree on the recall binding")
	}
	binding := coord.BindingFile
	if binding == "" {
		binding = mem.BindingFile
	}
	if binding != "" {
		if !filepath.IsAbs(binding) {
			return errors.New("legacy Cairn recall binding path must be absolute")
		}
		var mode struct {
			Enabled *bool `json:"enabled"`
		}
		f, err := readFile(binding)
		if err != nil {
			return err
		}
		if jsonObject(f.Bytes, &mode) != nil || mode.Enabled == nil {
			return fmt.Errorf("%s: cannot determine the existing recall binding state", binding)
		}
		if *mode.Enabled {
			gen, info, err := adoptBound(ctx, binding, old.coord)
			if err != nil {
				return err
			}
			if info.Harness != rec.Harness || (info.ConfigHome != "" && info.ConfigHome != rec.Home) ||
				info.Binding != coord.Binding || info.StateDir != coord.StateDir || gen.MemoryConfig == nil ||
				gen.MemoryConfig.Path != old.memory || gen.Binding.Path != binding {
				return errors.New("retained Cairn binding differs from the selected account or profiles")
			}
			rec.Generation, rec.Binding, rec.StateDir = &gen, info.Binding, info.StateDir
			rec.Roles = installation.Roles{Recall: true, Inbox: true, Capture: old.capture && info.ClaudeCLI != ""}
			return nil
		}
	}

	dir := filepath.Join(s.Store.Dir, "runtime", rec.ID)
	rec.Binding, rec.StateDir = coord.Binding, coord.StateDir
	if rec.Binding == "" {
		rec.Binding = rec.ID
		rec.StateDir = filepath.Join(dir, "coordination")
	}
	if rec.Access != installation.AccessReadOnly {
		rec.Roles.Recall = old.recall || len(old.edits) == 0
		rec.Roles.Inbox = rec.Access == installation.AccessMessaging
		rec.Roles.Capture = (memRaw == nil && len(old.edits) == 0 && opts.ClaudeCLI != "") ||
			(old.capture && mem.Claude != "")
	}
	memoryState := mem.StateDir
	if memoryState == "" {
		memoryState = filepath.Join(dir, "memory")
	}
	claudeCLI := mem.Claude
	if memRaw == nil && rec.Roles.Capture {
		claudeCLI = opts.ClaudeCLI
	}
	native := coord.Native || (coordRaw == nil && rec.Roles.Inbox)
	memRaw, coordRaw, err = installation.BuildUnboundProfiles(installation.UnboundProfileInput{
		Record: *rec, CairnBinary: opts.CairnBinary, MemoryStateDir: memoryState,
		ClaudeCLI: claudeCLI, NativeDelivery: &native,
		MemoryAbsent: memRaw == nil && !rec.Roles.Recall && !rec.Roles.Capture, ExistingMemory: memRaw, ExistingCoordination: coordRaw,
	})
	if err != nil {
		return err
	}
	stage := s.stage
	if stage == nil {
		stage = installation.StageUnboundGeneration
	}
	gen, err := stage(ctx, installation.UnboundGenerationOptions{
		InstallRoot: filepath.Join(dir, "checked"), LifecycleBinaryPath: opts.LifecycleBinary,
		MemoryConfig: memRaw, CoordinationConfig: coordRaw,
	})
	if err != nil {
		return fmt.Errorf("stage checked generation: %w", err)
	}
	rec.Generation = &gen
	return nil
}

// A locally provisioned named profile has metadata adjacent to the standard API
// socket. Older or externally provisioned connections can lack this file. The
// runtime still authenticates the credential and enforces the server's scope.
func checkProfileMetadata(conn installation.Connection) error {
	base := filepath.Dir(conn.Socket)
	if conn.Socket != filepath.Join(base, "api.sock") || filepath.Dir(conn.TokenFile) != filepath.Join(base, "event-profiles") {
		return nil
	}
	name, ok := strings.CutSuffix(filepath.Base(conn.TokenFile), ".token")
	if !ok {
		return nil
	}
	path := filepath.Join(base, "identities.json")
	f, err := readFile(path)
	if err != nil || f.Bytes == nil {
		return err
	}
	var identities []struct {
		Principal   string `json:"principal"`
		Collection  string `json:"repo"`
		Destination string `json:"destination"`
		Role        string `json:"role"`
	}
	if err := json.Unmarshal(f.Bytes, &identities); err != nil {
		return fmt.Errorf("%s: invalid Cairn profile metadata", path)
	}
	for _, identity := range identities {
		if identity.Principal == "agent/"+name {
			if identity.Collection != conn.Collection || identity.Destination != conn.Destination || identity.Role != "agent" {
				return fmt.Errorf("profile %q does not have the selected hosted collection and agent role", name)
			}
			return nil
		}
	}
	return fmt.Errorf("%s has no matching identity for profile %q", path, name)
}
