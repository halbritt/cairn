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
	"reflect"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"github.com/halbritt/cairn/internal/installation"
	"github.com/halbritt/cairn/internal/pluginpkg"
	"github.com/halbritt/cairn/internal/statefile"
)

type accountRenderer interface {
	render(InstallOptions, installation.Record, legacy, pluginpkg.Packages) error
}

type cutoverAdapter interface {
	manualSwitch() bool
	splitPlan([]entry, []packageDir, legacy) (early []entry, earlyDirs []packageDir, late []entry, lateDirs []packageDir)
}

type accountInstructions interface {
	instructionsFor(publication) string
}

type harness interface {
	locate(project string) (legacy, error)
	skillRoots(publication) []string
	packagePlan(context.Context, publication, func(string) error) ([]entry, []packageDir, error)
	approval(context.Context, publication) (string, error)
	instructions() string
	manifestPath() string
}

func (s Service) selectHarness(kind installation.Harness, home string) (harness, error) {
	switch kind {
	case installation.HarnessClaude:
		h := newClaude(home)
		h.managed = s.ManagedClaudeSettings
		return h, nil
	case installation.HarnessCodex:
		return newCodex(home), nil
	case installation.HarnessMuse:
		return muse{home}, nil
	case installation.HarnessAgy:
		return agy{home}, nil
	case installation.HarnessOpenCode:
		return openCode{home: home, store: s.Store}, nil
	case installation.HarnessHermes:
		return hermes{home}, nil
	default:
		return nil, fmt.Errorf("unsupported plugin harness %q", kind)
	}
}

// Service manages installations in the chosen Cairn store.
type Service struct {
	Store                 *installation.Store
	Project               string
	ManagedClaudeSettings string
	stage                 func(context.Context, installation.UnboundGenerationOptions) (installation.Generation, error)
	verify                func(context.Context, installation.Generation) error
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
	ID             string                  `json:"id"`
	Target         Target                  `json:"target"`
	State          installation.State      `json:"state"`
	LegacyApproval string                  `json:"legacy_approval,omitempty"`
	Approval       string                  `json:"approval"`
	Generation     string                  `json:"generation"`
	Connection     installation.Connection `json:"connection"`
	Access         installation.Access     `json:"access"`
	Recall         bool                    `json:"recall"`
	Inbox          bool                    `json:"inbox"`
	Capture        bool                    `json:"capture"`
	IdleWake       string                  `json:"idle_wake"`
	Legacy         []string                `json:"legacy"`
	Recovery       string                  `json:"recovery,omitempty"`
	HookProgram    string                  `json:"hook_program,omitempty"`
	Restart        []string                `json:"sessions_to_restart,omitempty"`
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
	case installation.HarnessMuse:
		if dir := os.Getenv("XDG_DATA_HOME"); dir != "" {
			return filepath.Join(dir, "muse"), nil
		}
		sub = ".local/share/muse"
	case installation.HarnessAgy:
		env, sub = "ANTIGRAVITY_CLI_CONFIG_DIR", ".gemini/config"
	case installation.HarnessOpenCode:
		env, sub = "OPENCODE_CONFIG_DIR", ".config/opencode"
		if os.Getenv(env) == "" && os.Getenv("XDG_CONFIG_HOME") != "" {
			return filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "opencode"), nil
		}
	case installation.HarnessHermes:
		env, sub = "HERMES_HOME", ".hermes"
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
	if t.Harness == installation.HarnessMuse && filepath.Base(resolved) != "muse" {
		resolved = filepath.Join(resolved, "muse")
	}
	t.Home = resolved
	return t, nil
}

func (s Service) accountFile(t Target) statefile.File[journal] {
	key := digest([]byte(string(t.Harness) + "\x00" + t.Home))
	return statefile.File[journal]{
		Path: filepath.Join(s.Store.Dir, "transactions", key+".json"), MaxBytes: maxSettings,
		RequirePrivateDir: true, RequirePrivateFile: true, StrictJSON: true, NonBlocking: true,
		LockError: "a Cairn plugin operation is already running for this account",
	}
}

func (s Service) packageDir(id string) string { return filepath.Join(s.Store.Dir, "packages", id) }

func (s Service) publication(r installation.Record) publication {
	return publication{id: r.ID, root: s.packageDir(r.ID), kind: r.Harness, state: r.State, roles: r.Roles, packages: r.Packages}
}

func (s Service) withAccount(t Target, work func(harness, installation.Record, journal, func(journal) error) error) error {
	return s.withAccountRecovery(t, recoverAny, work)
}

// Narrow operations must never finish a different installation transaction.
type recoveryMode int

const (
	recoverNone recoveryMode = iota
	recoverSkillOnly
	recoverAny
)

func (s Service) withAccountRecovery(t Target, mode recoveryMode, work func(harness, installation.Record, journal, func(journal) error) error) error {
	h, err := s.selectHarness(t.Harness, t.Home)
	if err != nil {
		return err
	}
	file := s.accountFile(t)
	if err := privateDir(filepath.Dir(file.Path)); err != nil {
		return err
	}
	return file.Update(func(j journal, save func(journal) error) (journal, bool, error) {
		if j.ID != "" && j.Schema != transactionSchema {
			return j, false, errors.New("unsupported plugin transaction format for this account")
		}
		rec, _, err := s.Store.FindByHome(t.Harness, t.Home)
		if err == nil && j.Operation != "" && mode != recoverAny &&
			!(mode == recoverSkillOnly && s.ownedSkillRecovery(t, h, rec, j)) {
			err = errors.New("an interrupted plugin transaction has not finished, and this command leaves it alone. " + recoveryMessage(j))
		} else if err == nil && j.Operation != "" {
			j, rec, err = s.recover(j, rec, save)
		}
		if err == nil {
			err = work(h, rec, j, save)
		}
		return j, false, err
	})
}

func (s Service) checkHookStore(t Target) error {
	if t.Harness != installation.HarnessMuse {
		return nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	want := filepath.Join(home, ".local", "share", "cairn", "installations")
	if s.Store.Dir != want {
		return fmt.Errorf("Muse hooks receive only HOME and PATH and cannot use this CAIRN_HOME; unset CAIRN_HOME and use the default store %s", want)
	}
	return nil
}

// codexCairnHome is the Cairn data directory a Codex package must name: the
// store's parent when it is not the default HOME/.local/share/cairn, which is
// all a Codex MCP server can find without CAIRN_HOME. Other harnesses pass
// their environment on, and get "".
func (s Service) codexCairnHome(h installation.Harness) (string, error) {
	if h != installation.HarnessCodex {
		return "", nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	if s.Store.Dir == filepath.Join(home, ".local", "share", "cairn", "installations") {
		return "", nil
	}
	return filepath.Dir(s.Store.Dir), nil
}

func (s Service) Install(ctx context.Context, opts InstallOptions) (result InstallResult, err error) {
	opts.Target, err = opts.Target.canonical()
	if err != nil {
		return result, err
	}
	if err := s.checkHookStore(opts.Target); err != nil {
		return result, err
	}
	err = s.withAccount(opts.Target, func(h harness, rec installation.Record, j journal, save func(journal) error) (err error) {
		old, err := h.locate(s.Project)
		if err != nil {
			return err
		}
		if err := old.check(); err != nil {
			return err
		}
		if opts.Assets == nil {
			return errors.New("embedded Cairn plugin assets are unavailable")
		}
		if rec.ID != "" {
			if err := s.checkRequestedConnection(rec.Connection, opts); err != nil {
				return err
			}
			if rec.ID != j.ID {
				return errors.New("installation has no matching transaction record")
			}
			if rec.State != installation.StateOff {
				if err := s.refreshLinks(h, rec, &j, save); err != nil {
					return err
				}
				if rec, err = s.addMissingRoles(ctx, opts, rec, h, j.Source); err != nil {
					return err
				}
				if err := s.upgradeUnbound(ctx, opts, rec); err != nil {
					return err
				}
				if err := s.refreshSkill(ctx, opts, rec, s.publication(rec), h, j, save, false); err != nil {
					return err
				}
				rec, err = s.Store.Load(rec.ID)
				if err == nil {
					result, err = s.installResult(ctx, h, rec, s.publication(rec))
				}
				return err
			}
			// An undone account has no native registration. Clean up the old
			// record before creating a new one, keeping shared bound files.
			if err := s.discard(rec.ID); err != nil {
				return err
			}
		}
		id, err := installation.NewID(opts.Harness)
		if err != nil {
			return err
		}
		rec = installation.Record{ID: id, Schema: installation.RecordSchema, Harness: opts.Harness, Home: opts.Home, State: installation.StatePending}
		src, err := legacySource(old)
		if err != nil {
			return err
		}
		j = journal{Schema: transactionSchema, ID: id, Target: opts.Target, Source: src, Program: opts.LifecycleBinary, Operation: "install", Step: "stage generation"}
		if a, ok := h.(agy); ok {
			flags, err := a.pluginFlags()
			if err != nil {
				return err
			}
			j.AgyDisabled, j.AgyRecorded = flags.disabled(), true
			j.AgyObjects = []string{}
			for _, name := range agyPackages {
				if _, existed := flags[name]; existed {
					j.AgyObjects = append(j.AgyObjects, name)
				}
			}
		}
		if err := save(j); err != nil {
			return err
		}
		defer func() {
			if err != nil && j.Operation == "install" {
				actual, _, readErr := s.Store.FindByHome(opts.Harness, opts.Home)
				if readErr == nil {
					_, _, readErr = s.recover(j, actual, save)
				}
				err = errors.Join(err, readErr)
			}
		}()
		if err := s.prepare(ctx, &rec, opts, old); err != nil {
			return err
		}
		p := s.publication(rec)
		p.packages = make(map[string]installation.Package)
		cairnHome, err := s.codexCairnHome(rec.Harness)
		if err != nil {
			return err
		}
		files, err := pluginpkg.Render(opts.Assets, pluginpkg.Options{Harness: string(rec.Harness), InstallationID: id,
			Access: string(rec.Access), Collection: rec.Connection.Collection, CairnPath: opts.CairnBinary, LifecyclePath: opts.LifecycleBinary,
			CairnHome: cairnHome})
		if err != nil {
			return err
		}
		catalog := pluginpkg.Files{}
		if rec.Harness == installation.HarnessClaude || rec.Harness == installation.HarnessCodex {
			catalog, err = pluginpkg.RenderMarketplace(string(rec.Harness), id)
			if err != nil {
				return err
			}
		}
		if renderer, ok := h.(accountRenderer); ok {
			if err := renderer.render(opts, rec, old, files); err != nil {
				return err
			}
		}
		step := func(description string) error { j.Step = description; return save(j) }
		if err := step("render packages"); err != nil {
			return err
		}
		if err := privateDir(p.cwd()); err != nil {
			return err
		}
		if err := writePackages(p, catalog, files, h.manifestPath()); err != nil {
			return err
		}
		rec.Packages = p.packages
		native, dirs, err := h.packagePlan(ctx, p, step)
		if err != nil {
			return err
		}
		pending := len(old.edits)+len(old.paths) > 0
		if adapter, ok := h.(cutoverAdapter); ok {
			pending = pending || adapter.manualSwitch()
			native, dirs, j.Routes, j.Deferred = adapter.splitPlan(native, dirs, old)
		}
		changes, err := planEntries(native, true, false)
		if err != nil {
			return err
		}
		links, err := skillLinks(h, opts.Target, rec.Access)
		if err != nil {
			return err
		}
		if err := checkLinks(opts.Target, id, links, true); err != nil {
			return err
		}
		if !linksDeferred(h, j) {
			j.Links = links
		}
		for _, dir := range dirs {
			if err := dir.check(false); err != nil {
				return err
			}
		}
		j.Native, j.Dirs = native, dirs
		if err := step("publish native registrations and package directories"); err != nil {
			return err
		}
		if err := s.createRecord(rec); err != nil {
			return err
		}
		for _, dir := range j.Dirs {
			if err := dir.apply(true); err != nil {
				return err
			}
		}
		if err := publishEntries(j.ID, changes); err != nil {
			return err
		}
		// The package's skill is published now, so its standalone links move
		// aside now. A deferred plan keeps them visible until switch.
		if err := step("move standalone skill links aside"); err != nil {
			return err
		}
		if err := moveLinks(j.Target, j.ID, j.Links); err != nil {
			return err
		}
		if !pending {
			if rec.Harness != installation.HarnessClaude && rec.Harness != installation.HarnessCodex {
				if err := checkHook(ctx, j.Program, id, rec.Harness); err != nil {
					return err
				}
			}
			rec, err = s.Store.Update(id, func(next *installation.Record) error { next.State = installation.StateActive; return nil })
			if err != nil {
				return err
			}
		}
		j.Operation, j.Step = "", ""
		if err := save(j); err != nil {
			return err
		}
		result, err = s.installResult(ctx, h, rec, p)
		return err
	})
	return result, err
}

// Serialize registration across accounts so two different homes cannot
// concurrently adopt the same existing binding or coordination state directory.
// refreshLinks moves aside a standalone link created after install, such as
// one a skill installer recreated, once the package's skill is published. A
// link with the same target as the saved copy is removed; one with another
// target is refused, so the saved copy is never replaced.
func (s Service) refreshLinks(h harness, rec installation.Record, j *journal, save func(journal) error) error {
	links, err := skillLinks(h, j.Target, rec.Access)
	if err != nil || len(links) == 0 {
		return err
	}
	if !rec.IsActive() && linksDeferred(h, *j) {
		return checkLinks(j.Target, j.ID, links, true)
	}
	if err := checkLinks(j.Target, j.ID, links, true); err != nil {
		return err
	}
	j.Links = append(j.Links, slices.DeleteFunc(slices.Clone(links), samePath(j.Links, j.SwitchLinks, j.Moved))...)
	if err := save(*j); err != nil {
		return err
	}
	return moveLinks(j.Target, j.ID, links)
}

// toolsOnlyMessaging reports a messaging MCP entry with no Cairn hook behind it.
// Its tools need a registered session, which only hooks provide, and it records
// no choice about recall or capture. It gets the roles of a fresh install.
func (l legacy) toolsOnlyMessaging() bool {
	return l.access == installation.AccessMessaging && len(l.servers) > 0 && len(l.paths) == 0 &&
		l.memory == "" && l.coord == "" && !l.recall && !l.capture
}

// addMissingRoles repairs an installation that an earlier installer made from a
// messaging entry without hooks and left with every hook role off. The packages
// of these harnesses do not depend on the roles, so approvals stay valid.
func (s Service) addMissingRoles(ctx context.Context, opts InstallOptions, rec installation.Record, h harness, src source) (installation.Record, error) {
	old := legacy{access: src.Access, servers: src.Servers, paths: src.Files, memory: src.Memory.Path, coord: src.Coord.Path,
		recall: src.Recall, capture: src.Capture}
	if _, renders := h.(accountRenderer); renders || rec.Access != installation.AccessMessaging ||
		rec.Roles != (installation.Roles{}) || !old.toolsOnlyMessaging() {
		return rec, nil
	}
	next := rec
	if err := s.prepare(ctx, &next, opts, old); err != nil {
		return rec, err
	}
	return s.Store.Update(rec.ID, func(r *installation.Record) error {
		if r.State != rec.State || !reflect.DeepEqual(r.Generation, rec.Generation) || r.Roles != rec.Roles {
			return errors.New("installation changed while its hook roles were added")
		}
		// The replaced generation has no memory profile and cannot serve the
		// new roles, so undo must turn the installation off instead.
		r.Roles, r.Generation, r.Previous = next.Roles, next.Generation, nil
		r.Binding, r.StateDir = next.Binding, next.StateDir
		return nil
	})
}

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
	sum, err := installation.HashRegularFile(opts.LifecycleBinary)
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

// checkedCapture reports whether the checked capture launcher accepts this
// harness (memoryhost.checkedCaptureCell). It refuses Muse and Antigravity, so
// those installations must never report capture, even with the Claude CLI.
func checkedCapture(h installation.Harness) bool {
	switch h {
	case installation.HarnessClaude, installation.HarnessCodex, installation.HarnessOpenCode, installation.HarnessHermes:
		return true
	}
	return false
}

func (s Service) installResult(ctx context.Context, h harness, rec installation.Record, p publication) (InstallResult, error) {
	commands, err := p.hooks()
	if err != nil {
		return InstallResult{}, err
	}
	instructions := h.instructions()
	if a, ok := h.(accountInstructions); ok {
		instructions = a.instructionsFor(p)
	}
	result := InstallResult{Status: s.status(ctx, h, rec), Instructions: instructions}
	for _, command := range commands {
		result.HookCommands = append(result.HookCommands, command)
	}
	slices.Sort(result.HookCommands)
	switch {
	case result.Capture && rec.Harness == installation.HarnessCodex:
		// Codex SessionEnd is too short to capture (docs/codex-lifecycle.md).
		result.CaptureInfo = "Capture queues a job at compaction and at the end of each turn; turns that end within 30 seconds of each other join one job. A background worker then invokes the Claude command-line program with an excerpt of the conversation once at least six new messages exist since the last capture."
	case result.Capture:
		result.CaptureInfo = "Capture invokes the Claude command-line program with an excerpt of the conversation at compaction or session end."
	case !checkedCapture(rec.Harness):
		result.CaptureInfo = "Capture is off: the installed " + string(rec.Harness) + " hooks do not save notes yet."
	default:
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
	if rec.Harness == installation.HarnessAgy && coord.Binding != "" && filepath.Base(coord.StateDir) != coord.Binding {
		return fmt.Errorf("%s state_dir: use a state root containing a directory named %q, the selected binding", old.coord, coord.Binding)
	}
	if old.wrapper && coordRaw == nil {
		return errors.New("cairn-messaging-mcp uses an implicit connection without a selected coordination profile")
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
			rec.Roles = installation.Roles{Recall: true, Inbox: true, Capture: checkedCapture(rec.Harness) && old.capture && info.ClaudeCLI != ""}
			return nil
		}
	}

	dir := filepath.Join(s.Store.Dir, "runtime", rec.ID)
	rec.Binding, rec.StateDir = coord.Binding, coord.StateDir
	if rec.Binding == "" {
		rec.Binding = rec.ID
		rec.StateDir = filepath.Join(dir, "coordination")
		if rec.Harness == installation.HarnessAgy {
			rec.StateDir = filepath.Join(filepath.Dir(s.Store.Dir), "coordination", "state", rec.Binding)
		}
	}
	if rec.Access != installation.AccessReadOnly {
		fresh := len(old.edits)+len(old.paths) == 0 || old.toolsOnlyMessaging()
		rec.Roles.Recall = old.recall || fresh
		rec.Roles.Inbox = rec.Access == installation.AccessMessaging && (coordRaw != nil || fresh || old.wrapper)
		rec.Roles.Capture = checkedCapture(rec.Harness) &&
			((memRaw == nil && fresh && opts.ClaudeCLI != "") || (old.capture && mem.Claude != ""))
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
