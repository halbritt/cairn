//go:build linux

package plugininstall

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"

	"github.com/halbritt/cairn/internal/installation"
	"github.com/halbritt/cairn/internal/procpeer"
)

type source struct {
	Paths   []string                  `json:"paths"`
	Servers []installation.Connection `json:"servers"`
	Access  installation.Access       `json:"access"`
	Memory  installation.Pin          `json:"memory"`
	Coord   installation.Pin          `json:"coordination"`
	Recall  bool                      `json:"recall"`
	Capture bool                      `json:"capture"`
}

type journal struct {
	ID         string             `json:"id"`
	Source     source             `json:"source"`
	Edits      []edit             `json:"edits,omitempty"`
	From       installation.State `json:"from,omitempty"`
	To         installation.State `json:"to,omitempty"`
	InFlight   bool               `json:"in_flight,omitempty"`
	backupPath string
}

func legacySource(l legacy) (source, error) {
	s := source{Servers: l.servers, Access: l.access, Recall: l.recall, Capture: l.capture}
	for _, edit := range l.edits {
		s.Paths = append(s.Paths, edit.Path)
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

func (j journal) recover(rec installation.Record, save func(journal) error) (journal, error) {
	if rec.ID != j.ID || rec.State != j.From && rec.State != j.To {
		return j, errors.New("installation record and switch backup disagree")
	}
	active := rec.State == installation.StateActive
	var restoreErr error
	for _, change := range j.Edits {
		chosen, other := change.Before, change.After
		if active {
			chosen, other = other, chosen
		}
		got, err := readFile(change.Path)
		if err != nil {
			restoreErr = errors.Join(restoreErr, j.manual(change.Path, err))
			continue
		}
		if sameFile(got, chosen) {
			continue
		}
		if err := writeFile(change.Path, other, chosen); err != nil {
			restoreErr = errors.Join(restoreErr, j.manual(change.Path, err))
		}
	}
	if restoreErr != nil {
		return j, restoreErr
	}
	if !active {
		j.Edits = nil
	}
	j.InFlight = false
	return j, save(j)
}

func (j journal) manual(path string, err error) error {
	return fmt.Errorf("%s: %w. Restore the legacy Cairn entries from the before copy in %s by hand", path, err, j.backupPath)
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
	err = s.withAccount(t, func(h harness, rec installation.Record, j journal, save func(journal) error) error {
		if rec.ID == "" || rec.ID != j.ID {
			return errors.New("no installed Cairn package for this account")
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
			return fmt.Errorf("Cairn hooks are %s. %s", approval, h.instructions())
		}
		if rec.IsActive() {
			result = s.status(ctx, h, rec)
			return nil
		}
		selection, err := legacySource(old)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(selection, j.Source) {
			return errors.New("old Cairn entries or profiles changed after install. Restore the selected settings before switching")
		}
		j.Edits, j.From, j.To, j.InFlight = old.edits, rec.State, installation.StateActive, true
		if err := save(j); err != nil {
			return err
		}
		for _, edit := range j.Edits {
			if err := writeFile(edit.Path, edit.Before, edit.After); err != nil {
				_, recoverErr := j.recover(rec, save)
				return errors.Join(err, recoverErr)
			}
		}
		next, err := s.Store.Update(rec.ID, func(next *installation.Record) error {
			if next.State != rec.State || !reflect.DeepEqual(rec.Generation, next.Generation) {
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
			_, recoverErr := j.recover(actual, save)
			return errors.Join(err, recoverErr)
		}
		j.InFlight = false
		if err := save(j); err != nil {
			return err
		}
		result = s.status(ctx, h, next)
		return nil
	})
	return result, err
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
		for _, change := range j.Edits {
			got, err := readFile(change.Path)
			if err != nil {
				return j.manual(change.Path, err)
			}
			if !sameFile(got, change.After) {
				return j.manual(change.Path, errors.New("settings were edited after switch"))
			}
		}
		if rec.Previous != nil {
			if err := s.generation(ctx, rec.Previous); err != nil {
				return fmt.Errorf("verify the previous generation: %w", err)
			}
			next, err := s.Store.Update(rec.ID, func(next *installation.Record) error {
				if !reflect.DeepEqual(next.Generation, rec.Generation) || !reflect.DeepEqual(next.Previous, rec.Previous) {
					return errors.New("generation changed during undo")
				}
				next.Generation, next.Previous = next.Previous, nil
				return nil
			})
			if err == nil {
				result = s.status(ctx, h, next)
			}
			return err
		}
		if rec.State == installation.StateOff {
			result = s.status(ctx, h, rec)
			return nil
		}
		j.From, j.To, j.InFlight = rec.State, installation.StateOff, true
		if err := save(j); err != nil {
			return err
		}
		next, err := s.Store.Update(rec.ID, func(next *installation.Record) error {
			if next.State != rec.State || next.Previous != nil || !reflect.DeepEqual(rec.Generation, next.Generation) {
				return errors.New("installation changed during undo")
			}
			next.State = installation.StateOff
			return nil
		})
		if err != nil {
			actual, loadErr := s.Store.Load(rec.ID)
			if loadErr != nil {
				return errors.Join(err, loadErr)
			}
			_, recoverErr := j.recover(actual, save)
			return errors.Join(err, recoverErr)
		}
		if _, err := j.recover(next, save); err != nil {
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
		h, err := selectHarness(rec.Harness, rec.Home)
		if err != nil {
			continue
		}
		statuses = append(statuses, s.status(ctx, h, rec))
	}
	return statuses, nil
}

func (s Service) status(ctx context.Context, h harness, rec installation.Record) Status {
	status := Status{
		ID: rec.ID, Target: Target{Harness: rec.Harness, Home: rec.Home}, State: rec.State,
		Connection: rec.Connection, Access: rec.Access, Recall: rec.Roles.Recall,
		Inbox: rec.Roles.Inbox, Capture: rec.Roles.Capture, Legacy: []string{},
		IdleWake: "No idle wake registration was found for this account.",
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
	status.Restart = restartSessions(rec)
	slices.Sort(status.Legacy)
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
