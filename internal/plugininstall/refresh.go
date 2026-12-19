//go:build linux

package plugininstall

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/halbritt/cairn/internal/installation"
	"github.com/halbritt/cairn/internal/pluginpkg"
)

// SkillRefreshResult describes the skill package change for one installation.
type SkillRefreshResult struct {
	ID           string `json:"id"`
	Target       Target `json:"target"`
	BeforeSHA256 string `json:"before_sha256"`
	AfterSHA256  string `json:"after_sha256"`
	Changed      bool   `json:"changed"`
}

// RefreshSkill updates the embedded skill on an active account.
func (s Service) RefreshSkill(ctx context.Context, target Target, assets fs.FS) (result SkillRefreshResult, err error) {
	target, err = target.canonical()
	if err != nil {
		return result, err
	}
	err = s.withAccountRecovery(target, recoverSkillOnly, func(h harness, rec installation.Record, j journal, save func(journal) error) error {
		if rec.ID == "" {
			return errors.New("no installed Cairn package for this account")
		}
		if !rec.IsActive() {
			return fmt.Errorf("refresh-skill requires an active Cairn installation (state: %s)", rec.State)
		}
		if rec.ID != j.ID || j.Target != target || j.Step != "" || j.Skill != nil {
			return errors.New("installation has no consistent transaction record")
		}
		if assets == nil {
			return errors.New("embedded Cairn plugin assets are unavailable")
		}
		before := rec.Packages[pluginpkg.SkillName].SHA256
		if before == "" {
			return errors.New("installation has no recorded skill package")
		}
		if err := s.generation(ctx, rec.Generation); err != nil {
			return fmt.Errorf("check installed generation: %w", err)
		}
		p := s.publication(rec)
		if err := checkSkillRegistration(h, p, j); err != nil {
			return err
		}
		approval, err := h.approval(ctx, p)
		if err != nil {
			return err
		}
		// Codex can have an active installation before the user trusts
		// the registered hooks. "waiting" confirms their definitions and
		// enablement, so the skill can change without granting approval.
		if approval != "approved" && approval != "no approval required" && !(rec.Harness == installation.HarnessCodex && approval == "waiting") {
			return fmt.Errorf("Cairn installation cannot refresh its skill: %s", approval)
		}
		// The renderer requires absolute program paths even though this
		// operation publishes only skill content. No sibling binary is used.
		program, err := os.Executable()
		if err != nil {
			return err
		}
		opts := InstallOptions{Target: target, Assets: assets, CairnBinary: program, LifecycleBinary: rec.Generation.Binary.Path}
		if err := s.refreshSkill(ctx, opts, rec, p, h, j, save, true); err != nil {
			return err
		}
		updated, err := s.Store.Load(rec.ID)
		if err != nil {
			return err
		}
		after := updated.Packages[pluginpkg.SkillName].SHA256
		result = SkillRefreshResult{ID: rec.ID, Target: target, BeforeSHA256: before, AfterSHA256: after, Changed: before != after}
		return nil
	})
	return result, err
}

// Only an explicit refresh-skill transaction for these exact package roots
// may be completed by the rollback build. The install command also refreshes
// skills, but its journal is deliberately left for install to recover.
func (s Service) ownedSkillRecovery(t Target, h harness, rec installation.Record, j journal) bool {
	if j.Operation != "refresh" || j.Skill == nil || !j.Skill.SkillOnly || !rec.IsActive() ||
		rec.ID == "" || rec.ID != j.ID || j.Target != t {
		return false
	}
	roots := h.skillRoots(s.publication(rec))
	if len(roots) == 0 || len(roots) != len(j.Skill.Swaps) {
		return false
	}
	for i, root := range roots {
		if j.Skill.Swaps[i] != (skillSwap{Path: root, Temp: root + ".cairn-refresh-" + rec.ID}) {
			return false
		}
	}
	_, isMuse := h.(muse)
	return j.Skill.Muse == nil || isMuse
}

func checkSkillRegistration(h harness, p publication, j journal) error {
	stage := filepath.Join(p.cwd(), "."+j.ID+"-native")
	if _, err := os.Lstat(stage); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%s: native staging directory is unavailable", stage)
	}
	switch h := h.(type) {
	case claude, codex:
		// Their approval readback checks runtime hooks, not the skill
		// registration. Verify the owned marketplace and registrations
		// against the transaction without publishing any proposed changes.
		if len(j.Native) == 0 {
			return errors.New("installation has no native plugin registration in its transaction")
		}
		changes, err := planEntries(j.Native, true, true)
		if err != nil {
			return fmt.Errorf("check Cairn plugin registration: %w", err)
		}
		for _, change := range changes {
			if !bytes.Equal(change.Before.Bytes, change.After.Bytes) {
				return errors.New("Cairn plugin registration is missing, disabled, or changed")
			}
		}
	case muse:
		reg, err := museEntries(h.registry())
		if err != nil {
			return err
		}
		item, cache, err := h.packageInfo(h.registry(), reg[pluginpkg.SkillName])
		if err != nil {
			return err
		}
		if !item.Enabled {
			return errors.New("Cairn skill is disabled")
		}
		index := slices.IndexFunc(j.Dirs, func(dir packageDir) bool {
			return dir.Path == cache && dir.Source == p.plugin(pluginpkg.SkillName) && dir.SHA256 == p.packages[pluginpkg.SkillName].SHA256
		})
		if index < 0 {
			return errors.New("Muse skill cache does not match the installation transaction")
		}
		if err := j.Dirs[index].check(true); err != nil {
			return err
		}
	}
	return nil
}
