//go:build linux

package plugininstall

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/halbritt/cairn/internal/installation"
	"github.com/halbritt/cairn/internal/procpeer"
)

type source struct {
	Files   []legacyPath              `json:"files,omitempty"`
	Paths   []string                  `json:"paths"`
	Servers []installation.Connection `json:"servers"`
	Access  installation.Access       `json:"access"`
	Memory  installation.Pin          `json:"memory"`
	Coord   installation.Pin          `json:"coordination"`
	Recall  bool                      `json:"recall"`
	Capture bool                      `json:"capture"`
}

const transactionSchema = "cairn.plugin-transaction/2"

type journal struct {
	Schema   string       `json:"schema,omitempty"`
	ID       string       `json:"id"`
	Target   Target       `json:"target"`
	Source   source       `json:"source"`
	Program  string       `json:"hook_program"`
	Edits    []entry      `json:"legacy_edits,omitempty"`
	Native   []entry      `json:"native_entries,omitempty"`
	Dirs     []packageDir `json:"package_directories,omitempty"`
	Deferred []packageDir `json:"deferred_directories,omitempty"`
	Routes   []entry      `json:"deferred_entries,omitempty"`
	Moved    []legacyPath `json:"saved_paths,omitempty"`
	// Links are standalone skill links moved aside when the package was
	// published at install; SwitchLinks moved at switch. Rolling back a
	// switch restores only SwitchLinks; undo restores both.
	Links       []legacyPath  `json:"skill_links,omitempty"`
	SwitchLinks []legacyPath  `json:"switch_skill_links,omitempty"`
	AgyDisabled []string      `json:"agy_disabled,omitempty"`
	AgyObjects  []string      `json:"agy_existing_plugin_objects"`
	AgyRecorded bool          `json:"agy_flags_recorded,omitempty"`
	Cutover     bool          `json:"cutover,omitempty"`
	Operation   string        `json:"operation,omitempty"`
	Skill       *skillRefresh `json:"skill_refresh,omitempty"`
	Step        string        `json:"step,omitempty"`
}

func legacySource(l legacy) (source, error) {
	s := source{Files: l.paths, Servers: l.servers, Access: l.access, Recall: l.recall, Capture: l.capture}
	for _, edit := range l.edits {
		var decoded any
		body := edit.Before
		if json.Unmarshal(body, &decoded) == nil {
			body = jsonBytes(decoded)
		}
		s.Paths = append(s.Paths, edit.label()+":"+digest(body))
	}
	slices.Sort(s.Paths)
	slices.SortFunc(s.Servers, func(a, b installation.Connection) int {
		return slices.Compare([]string{a.Socket, a.TokenFile, a.Collection, a.Destination}, []string{b.Socket, b.TokenFile, b.Collection, b.Destination})
	})
	for _, item := range []struct {
		path string
		pin  *installation.Pin
	}{{l.memory, &s.Memory}, {l.coord, &s.Coord}} {
		if item.path == "" {
			continue
		}
		f, err := readFile(item.path)
		if err != nil || f.Bytes == nil {
			return s, fmt.Errorf("cannot read legacy Cairn profile %s: %w", item.path, errors.Join(err, os.ErrNotExist))
		}
		*item.pin = installation.Pin{Path: item.path, SHA256: digest(f.Bytes)}
	}
	return s, nil
}

func (s Service) discard(id string) error {
	p := s.packageDir(id)
	var recordErr error
	if _, err := s.Store.Load(id); err == nil {
		if recordErr = s.Store.Delete(id); recordErr == nil {
			path, _ := s.Store.Path(id)
			recordErr = os.Remove(path + ".lock")
			if errors.Is(recordErr, os.ErrNotExist) {
				recordErr = nil
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if recordErr != nil {
		return recordErr
	}
	return errors.Join(os.RemoveAll(p),
		os.RemoveAll(filepath.Join(filepath.Dir(p), "."+id+"-native")),
		os.RemoveAll(filepath.Join(s.Store.Dir, "runtime", id)))
}

func (s Service) recover(j journal, rec installation.Record, save func(journal) error) (journal, installation.Record, error) {
	if !installation.ValidID(j.ID) || rec.ID != "" && rec.ID != j.ID {
		return j, rec, errors.New("installation record and transaction disagree")
	}
	entries := j.Edits
	forward := rec.IsActive()
	removePackages := false
	switch j.Operation {
	case "refresh":
		if j.Skill == nil {
			return j, rec, errors.New("missing skill refresh plan")
		}
		want := rec.Packages["cairn-skill"].SHA256
		if want != j.Skill.Old && want != j.Skill.New {
			return j, rec, errors.New("skill refresh and installation record disagree")
		}
		if j.Skill.Muse != nil {
			if err := j.Skill.Muse.finish(j.ID, want == j.Skill.New, &j); err != nil {
				return j, rec, err
			}
		}
		if err := os.RemoveAll(filepath.Join(filepath.Dir(s.packageDir(j.ID)), "."+j.ID+"-native")); err != nil {
			return j, rec, err
		}
		if err := j.Skill.recover(want); err != nil {
			return j, rec, err
		}
		for _, dirs := range [][]packageDir{j.Dirs, j.Deferred} {
			for i := range dirs {
				if filepath.Base(dirs[i].Source) == "cairn-skill" {
					dirs[i].SHA256 = want
				}
			}
		}

		j.Skill, j.Operation, j.Step = nil, "", ""
		return j, rec, save(j)
	case "install":
		// Active is the final commit for a fresh install. A pending migration
		// can safely roll back provisioning and retry while the old route runs.
		entries = j.Native
		removePackages = !forward
	case "undo":
		if rec.State != installation.StateOff {
			j.Operation, j.Step = "", ""
			return j, rec, save(j)
		}
		removePackages = true

	case "switch":
		// A pending installation rolls back both registrations and directories.
	default:
		return j, rec, errors.New("unknown interrupted plugin operation")
	}
	if removePackages {
		forward = false
	}
	var changes []fileChange
	var err error
	if j.Operation == "undo" && removePackages {
		changes, err = undoPlan(j, rec, true)
	} else {
		changes, err = planEntries(entries, forward, true)
	}
	if err != nil {
		return j, rec, err
	}
	if err := publishEntries(j.ID, changes); err != nil {
		return j, rec, err
	}
	if !forward && (j.Operation == "switch" || j.Operation == "undo") {
		if err := removeCutover(j, rec); err != nil {
			return j, rec, err
		}
	}
	if !forward && j.Operation == "switch" && !removePackages {
		if err := restoreLinks(j.Target, j.ID, j.SwitchLinks); err != nil {
			return j, rec, err
		}
		j.SwitchLinks = nil
	}
	if removePackages {
		for _, d := range j.Dirs {
			if j.Operation == "undo" {
				if err := checkUndoPackage(d, rec); err != nil {
					return j, rec, err
				}
			}
			if j.Operation == "undo" {
				d.Prune = append(slices.Clone(d.DataPrune), d.Prune...)
			}
			if err := d.apply(false); err != nil {
				return j, rec, err
			}
		}
		j.Native, j.Dirs, j.Deferred, j.Routes = nil, nil, nil, nil
		// The plugin's skill is gone, so the user's links come back.
		if err := restoreLinks(j.Target, j.ID, append(slices.Clone(j.Links), j.SwitchLinks...)); err != nil {
			return j, rec, err
		}
		j.Links, j.SwitchLinks = nil, nil
	}
	if j.Operation == "install" && removePackages {
		if err := s.discard(j.ID); err != nil {
			return j, rec, err
		}
		return journal{}, installation.Record{}, save(journal{})
	}
	if !forward {
		j.Edits, j.Moved, j.Cutover = nil, nil, false
	}
	j.Operation, j.Step = "", ""
	return j, rec, save(j)
}

func removeCutover(j journal, rec installation.Record) error {
	if !j.Cutover {
		// Pending installs never applied their deferred plan.
		return nil
	}
	for _, d := range j.Deferred {
		// On a retried undo the original directory may already be back.
		if slices.ContainsFunc(j.Moved, func(p legacyPath) bool {
			return p.Path == d.Path && p.restored(j.Target, j.ID)
		}) {
			continue
		}
		if err := checkUndoPackage(d, rec); err != nil {
			return err
		}
		if err := d.apply(false); err != nil {
			return err
		}
	}
	for _, path := range j.Moved {
		if err := path.move(j.Target, j.ID, false, true); err != nil {
			return err
		}
	}
	for _, path := range j.Moved {
		saved, err := path.backup(j.Target, j.ID)
		if err != nil {
			return err
		}
		for dir := filepath.Dir(saved); dir != j.Target.Home; dir = filepath.Dir(dir) {
			if err := os.Remove(dir); err != nil && !errors.Is(err, os.ErrNotExist) {
				break // another restored path may still need this directory
			}
		}
	}
	return nil
}

func hookExecutable(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("hook program %q: %w", path, err)
	}
	if !filepath.IsAbs(path) || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return fmt.Errorf("hook program %q is not executable", path)
	}
	return nil
}

// checkHook is the sole caller of the CAIRN-1128 non-mutating probe. Pending
// installations must be checkable without delivering recall, capture or inbox.
func checkHook(ctx context.Context, program, id string, kinds ...installation.Harness) error {
	if err := hookExecutable(program); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	event := "SessionStart"
	if len(kinds) != 0 && kinds[0] == installation.HarnessAgy {
		event = "PreInvocation"
	}
	cmd := exec.CommandContext(ctx, program, "hook", "--installation", id, "--event", event, "--check")
	reply, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			if reason := strings.TrimSpace(string(exit.Stderr)); reason != "" {
				return fmt.Errorf("hook installation check for %s using %s failed: %s: %w", id, program, reason, errors.Join(err, ctx.Err()))
			}
		}
		return fmt.Errorf("hook installation check for %s using %s failed: %w", id, program, errors.Join(err, ctx.Err()))
	}
	if string(reply) != "cairn.installation-check/1 "+id+"\n" {
		return fmt.Errorf("hook installation check for %s using %s did not confirm the installation", id, program)
	}
	return nil
}

func (s Service) generation(ctx context.Context, gen *installation.Generation) error {
	if gen == nil {
		return errors.New("no checked generation")
	}
	verify := s.verify
	if verify == nil {
		verify = installation.VerifyGeneration
	}
	return verify(ctx, *gen)
}

// Switch removes the legacy route and activates the installed packages.
func (s Service) Switch(ctx context.Context, t Target) (result Status, err error) {
	t, err = t.canonical()
	if err != nil {
		return result, err
	}
	if err := s.checkHookStore(t); err != nil {
		return result, err
	}
	err = s.withAccount(t, func(h harness, rec installation.Record, j journal, save func(journal) error) error {
		if rec.ID == "" || rec.ID != j.ID {
			return errors.New("no installed Cairn package for this account")
		}
		if rec.State == installation.StateOff {
			return errors.New("this account's packages were removed. Run cairn plugin install before switching")
		}
		old, err := h.locate(s.Project)
		if err != nil {
			return err
		}
		if err := old.check(); err != nil {
			return err
		}
		if err := s.generation(ctx, rec.Generation); err != nil {
			return fmt.Errorf("verify the selected generation: %w", err)
		}
		approval, err := h.approval(ctx, s.publication(rec))
		if err != nil {
			return err
		}
		if approval != "approved" && approval != "no approval required" {
			instruction := h.instructions()
			if a, ok := h.(accountInstructions); ok {
				instruction = a.instructionsFor(s.publication(rec))
			}
			return fmt.Errorf("Cairn hooks are %s. %s", approval, instruction)
		}
		if rec.IsActive() {
			result = s.status(ctx, h, rec)
			return nil
		}
		selection, err := legacySource(old)
		if err != nil {
			return err
		}
		dir, _ := skillDiscovery(h, j.Target)
		if !reflect.DeepEqual(withoutSkillLinks(selection, dir), withoutSkillLinks(j.Source, dir)) {
			return errors.New("old Cairn entries or profiles changed after install. Restore the selected settings before switching")
		}
		if err := checkHook(ctx, j.Program, rec.ID, rec.Harness); err != nil {
			return err
		}
		links, err := skillLinks(h, j.Target, rec.Access)
		if err != nil {
			return err
		}
		if err := checkLinks(j.Target, j.ID, links, true); err != nil {
			return err
		}
		j.Edits, j.Moved, j.Cutover, j.Operation, j.Step = append(old.edits, j.Routes...), old.paths, true, "switch", "replace legacy entries"
		j.SwitchLinks = slices.DeleteFunc(slices.Clone(links), samePath(j.Links, j.Moved))
		changes, err := planEntries(j.Edits, true, false)
		if err != nil {
			return err
		}
		for _, path := range j.Moved {
			if err := path.move(j.Target, j.ID, true, false); err != nil {
				return err
			}
		}
		for i := range j.Deferred {
			d := &j.Deferred[i]
			if rec.Harness == installation.HarnessAgy {
				d.Prune = missingDirectories(filepath.Dir(d.Path), j.Target.Home)
			}
			if slices.ContainsFunc(j.Moved, func(path legacyPath) bool { return d.Path == path.Path }) {
				continue // the legacy directory occupies this path until cutover
			}
			if err := d.check(false); err != nil {
				return err
			}
		}
		if err := save(j); err != nil {
			return err
		}
		cutover := func() error {
			if err := moveLinks(j.Target, j.ID, links); err != nil {
				return err
			}
			for _, path := range j.Moved {
				if err := path.move(j.Target, j.ID, true, true); err != nil {
					return err
				}
			}
			for _, d := range j.Deferred {
				if err := d.check(false); err != nil {
					return err
				}
				if err := d.apply(true); err != nil {
					return err
				}
			}
			return publishEntries(j.ID, changes)
		}
		if err := cutover(); err != nil {
			_, _, recoverErr := s.recover(j, rec, save)
			return errors.Join(err, recoverErr)
		}
		next, err := s.Store.Update(rec.ID, func(next *installation.Record) error {
			if next.State != rec.State || !reflect.DeepEqual(next.Generation, rec.Generation) {
				return errors.New("installation changed during switch")
			}
			next.State = installation.StateActive
			return nil
		})
		if err != nil {
			actual, loadErr := s.Store.Load(rec.ID)
			if loadErr != nil {
				return errors.Join(err, loadErr)
			}
			_, _, recoverErr := s.recover(j, actual, save)
			return errors.Join(err, recoverErr)
		}
		j.Operation, j.Step = "", ""
		if err := save(j); err != nil {
			return err
		}
		result = s.status(ctx, h, next)
		return nil
	})
	return result, err
}

func undoPlan(j journal, rec installation.Record, replay bool) ([]fileChange, error) {
	entries := append(slices.Clone(j.Native), j.Edits...)
	var codexFallback *entry
	codexConfig := filepath.Join(rec.Home, "config.toml")
	if rec.Harness == installation.HarnessCodex {
		for i, edit := range entries {
			if edit.Path != codexConfig || edit.Added || len(edit.Key) != 0 {
				continue
			}
			current, err := readFile(codexConfig)
			if err != nil {
				return nil, err
			}
			if digest(current.Bytes) != edit.AfterDigest {
				// A native rewrite lost the exact insertion point. Remove
				// the plugin tables before placing the restored MCP table.
				codexFallback = &edit
				entries = slices.Delete(entries, i, i+1)
			}
			break
		}
	}
	changes, err := planEntries(entries, false, replay)
	if err != nil {
		return nil, err
	}
	if rec.Harness == installation.HarnessCodex {
		for i := range changes {
			if changes[i].Path != codexConfig {
				continue
			}
			after := &changes[i].After
			after.Bytes, err = removeCodexPluginTrust(codexConfig, after.Bytes, rec.ID)
			if err == nil && codexFallback != nil {
				after.Bytes, err = codexFallback.applyTOML(after.Bytes, false, replay)
			}
			if err != nil {
				return nil, err
			}
			break
		}
	}
	if rec.Harness == installation.HarnessAgy && j.AgyRecorded {
		flags, err := (agy{rec.Home}).undoDisabledPackages(j.AgyDisabled, j.AgyObjects)
		if err != nil {
			return nil, err
		}
		changes = append(changes, flags...)
	}
	return changes, nil
}

func checkUndoPackage(d packageDir, rec installation.Record) error {
	if p, ok := rec.Packages[filepath.Base(d.Source)]; ok {
		d.SHA256 = p.SHA256
	}
	info, err := os.Lstat(d.Path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s: installed package directory was replaced", d.Path)
	}
	current, err := readPackage(d.Path)
	if err != nil {
		return err
	}
	if digestFiles(current) == d.SHA256 {
		return nil
	}
	// A native uninstall or an interrupted undo may have removed some of
	// the directory already. Verify the bytes that are still present.
	source, err := readPackage(d.Source)
	if err != nil || digestFiles(source) != d.SHA256 {
		return fmt.Errorf("%s: cannot verify remaining installed files", d.Path)
	}
	for path, body := range current {
		if rec.Harness == installation.HarnessClaude && path == ".orphaned_at" {
			// Claude's native uninstall leaves an epoch-millisecond cache
			// marker until its next cleanup. It belongs to this package.
			if timestamp, err := strconv.ParseUint(string(body), 10, 64); err == nil && timestamp > 0 {
				continue
			}
		}
		if want, ok := source[path]; !ok || !bytes.Equal(body, want) {
			return fmt.Errorf("%s: installed package was edited", filepath.Join(d.Path, path))
		}
	}
	return nil
}

func shouldRollbackGeneration(ctx context.Context, h harness, p publication, j journal, rec installation.Record) bool {
	if rec.Previous == nil {
		return false
	}
	if !rec.IsActive() || len(j.Edits)+len(j.Moved) == 0 {
		return true
	}
	// When the native runtime was removed or disabled, a generation
	// rollback cannot give this migrated account a working route.
	for _, d := range j.Dirs {
		if filepath.Base(d.Source) == "cairn" {
			if _, err := os.Lstat(d.Path); errors.Is(err, os.ErrNotExist) {
				return false
			}
		}
	}
	approval, _ := h.approval(ctx, p)
	return approval != "disabled"
}

// Undo selects the previous checked generation when present. Otherwise it
// turns the installation off and restores the legacy settings byte for byte.
func (s Service) Undo(ctx context.Context, t Target) (result Status, err error) {
	t, err = t.canonical()
	if err != nil {
		return result, err
	}
	err = s.withAccount(t, func(h harness, rec installation.Record, j journal, save func(journal) error) error {
		if rec.ID == "" || rec.ID != j.ID {
			return errors.New("no installed Cairn package for this account")
		}
		if rec.State == installation.StateOff {
			result = s.status(ctx, h, rec)
			return nil
		}
		if shouldRollbackGeneration(ctx, h, s.publication(rec), j, rec) {
			if err := s.generation(ctx, rec.Previous); err != nil {
				return fmt.Errorf("verify the previous generation: %w", err)
			}
			next, err := s.Store.RollbackGeneration(rec.ID)
			if err == nil {
				result = s.status(ctx, h, next)
			}
			return err
		}
		if _, err := undoPlan(j, rec, false); err != nil {
			return err
		}
		for _, d := range j.Dirs {
			if err := checkUndoPackage(d, rec); err != nil {
				return err
			}
		}
		if rec.IsActive() {
			for _, d := range j.Deferred {
				if err := checkUndoPackage(d, rec); err != nil {
					return err
				}
			}
			if _, err := planEntries(j.Routes, false, false); err != nil {
				return err
			}
			for _, path := range j.Moved {
				if err := path.checkRestore(j.Target, j.ID, j.Deferred); err != nil {
					return err
				}
			}
		}
		if err := checkLinks(j.Target, j.ID, append(slices.Clone(j.Links), j.SwitchLinks...), false); err != nil {
			return err
		}
		j.Operation, j.Step = "undo", "restore legacy entries and remove packages"
		if err := save(j); err != nil {
			return err
		}
		next, err := s.Store.Update(rec.ID, func(next *installation.Record) error {
			if next.State != rec.State || !reflect.DeepEqual(next.Previous, rec.Previous) || !reflect.DeepEqual(next.Generation, rec.Generation) {
				return errors.New("installation changed during undo")
			}
			next.State = installation.StateOff
			return nil
		})
		if err != nil {
			return err
		}
		if _, _, err := s.recover(j, next, save); err != nil {
			return err
		}
		result = s.status(ctx, h, next)
		return nil
	})
	return result, err
}

// ListStatus inspects every installation in the selected Cairn store.
func (s Service) ListStatus(ctx context.Context) ([]Status, error) {
	records, err := s.Store.List()
	if err != nil {
		return nil, err
	}
	statuses := make([]Status, 0, len(records))
	for _, rec := range records {
		h, err := s.selectHarness(rec.Harness, rec.Home)
		if err != nil {
			continue
		}
		statuses = append(statuses, s.status(ctx, h, rec))
	}
	files, _ := os.ReadDir(filepath.Join(s.Store.Dir, "transactions"))
	for _, f := range files {
		if filepath.Ext(f.Name()) != ".json" {
			continue
		}
		var j journal
		raw, err := readFile(filepath.Join(s.Store.Dir, "transactions", f.Name()))
		if err != nil || jsonObject(raw.Bytes, &j) != nil || j.Operation == "" || !installation.ValidID(j.ID) {
			continue
		}
		if !slices.ContainsFunc(statuses, func(st Status) bool { return st.ID == j.ID }) {
			statuses = append(statuses, Status{ID: j.ID, Target: j.Target, State: installation.StatePending, Recovery: recoveryMessage(j)})
		}
	}
	return statuses, nil
}

func recoveryMessage(j journal) string {
	command := j.Operation
	if command == "refresh" {
		command = "install"
		if j.Skill != nil && j.Skill.SkillOnly {
			command = "refresh-skill"
		}
	}
	return fmt.Sprintf("Interrupted %s (%s). Rerun cairn plugin %s %s --home %q.", j.Operation, j.Step, command, j.Target.Harness, j.Target.Home)
}

func (s Service) status(ctx context.Context, h harness, rec installation.Record) Status {
	status := Status{
		ID: rec.ID, Target: Target{Harness: rec.Harness, Home: rec.Home}, State: rec.State,
		Connection: rec.Connection, Access: rec.Access, Recall: rec.Roles.Recall,
		Inbox: rec.Roles.Inbox, Capture: rec.Roles.Capture && checkedCapture(rec.Harness), Legacy: []string{},
		IdleWake: "No idle wake registration was found for this account.",
	}
	var journal journal
	file := s.accountFile(status.Target)
	if f, err := readFile(file.Path); err == nil && jsonObject(f.Bytes, &journal) == nil {
		if journal.Operation != "" {
			status.Recovery = recoveryMessage(journal)
		}
		if journal.Program != "" {
			status.HookProgram = journal.Program
			if err := hookExecutable(journal.Program); err != nil {
				status.HookProgram = err.Error()
			}
		}
	}
	status.Approval, _ = h.approval(ctx, s.publication(rec))
	if status.Approval == "" {
		status.Approval = "unknown (native hook readback unavailable)"
	}
	status.Generation = "checked"
	if err := s.generation(ctx, rec.Generation); err != nil {
		status.Generation = "check failed: " + err.Error()
	}
	old, err := h.locate(s.Project)
	if err == nil {
		for _, path := range old.paths {
			status.Legacy = append(status.Legacy, path.Path)
		}
		for _, edit := range old.edits {
			status.Legacy = append(status.Legacy, edit.Path)
		}
		status.Legacy = append(status.Legacy, old.blockers...)
		if old.idleWake != "" {
			status.IdleWake = old.idleWake
		}
	} else {
		status.Legacy = append(status.Legacy, "inspection failed: "+err.Error())
	}
	if status.Recovery == "" {
		switch {
		case rec.State == installation.StatePending:
			if status.Approval == "approved" || status.Approval == "no approval required" {
				status.Recovery = fmt.Sprintf("Run cairn plugin switch %s --home %q when ready to activate.", rec.Harness, rec.Home)
			} else if a, ok := h.(accountInstructions); ok {
				status.Recovery = a.instructionsFor(s.publication(rec))
			} else {
				status.Recovery = h.instructions()
			}
		case rec.IsActive() && (status.Approval == "disabled" || status.Approval == "changed"):
			if len(journal.Edits)+len(journal.Moved) > 0 {
				status.Recovery = fmt.Sprintf("Cairn plugin hooks are %s. Run cairn plugin undo %s --home %q to restore the legacy route.", status.Approval, rec.Harness, rec.Home)
			} else {
				status.Recovery = fmt.Sprintf("Cairn plugin hooks are %s. Run cairn plugin undo %s --home %q, then reinstall Cairn for this account.", status.Approval, rec.Harness, rec.Home)
			}
		case rec.State == installation.StateOff && err == nil:
			if c, ok := h.(codex); ok {
				status.LegacyApproval = c.legacyApproval(ctx, s.publication(rec).cwd(), old.edits)
				if status.LegacyApproval != "" && status.LegacyApproval != "approved" {
					status.Recovery = fmt.Sprintf("Restored Cairn hooks in Codex are %s. Open this Codex account, run /hooks, then review, approve and enable the restored Cairn hooks.", status.LegacyApproval)
				}
			}
		}
	}
	status.Restart = restartSessions(rec)
	slices.Sort(status.Legacy)
	status.Legacy = slices.Compact(status.Legacy)
	return status
}

func restartSessions(r installation.Record) []string {
	if r.StateDir == "" {
		return nil
	}
	entries, _ := os.ReadDir(r.StateDir)
	var sessions []string
	for _, entry := range entries {
		if entry.IsDir() || len(entry.Name()) != len(digest(nil))+len(".json") || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		f, err := readFile(filepath.Join(r.StateDir, entry.Name()))
		if err != nil {
			continue
		}
		var state struct {
			Process procpeer.ProcessRef `json:"process"`
			Agent   struct {
				NativeID string `json:"native_session_id"`
			} `json:"agent"`
			Ending  bool `json:"ending"`
			Retired bool `json:"retired"`
		}
		if jsonObject(f.Bytes, &state) != nil || state.Retired || state.Ending || !procpeer.Live(state.Process) {
			continue
		}
		id := state.Agent.NativeID
		if id != "" && digest([]byte(r.Binding+"\x00"+id))+".json" == entry.Name() {
			sessions = append(sessions, id)
		}
	}
	slices.Sort(sessions)
	return sessions
}
