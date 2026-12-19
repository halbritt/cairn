//go:build linux

package plugininstall

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/halbritt/cairn/internal/installation"
)

// UpgradeOptions names the programs a release installed.
type UpgradeOptions struct {
	CairnBinary     string
	LifecycleBinary string
}

// Upgrade outcomes, one per installation record.
const (
	UpgradeUpgraded = "upgraded"
	UpgradeCurrent  = "current"
	UpgradePinned   = "pinned"
	UpgradeSkipped  = "skipped"
	UpgradeFailed   = "failed"
)

// UpgradeResult reports what an upgrade did for one installation.
type UpgradeResult struct {
	ID      string             `json:"id"`
	Target  Target             `json:"target"`
	State   installation.State `json:"state"`
	Outcome string             `json:"outcome"`
	Notice  string             `json:"notice,omitempty"`
}

// UpgradeAll moves each pending or active installation that was installed from
// opts.LifecycleBinary to a checked unbound generation of that program. It
// changes only the installation record and its runtime directory: registered
// hooks, approval, harness settings and package bytes stay as they are, and it
// never creates, switches or undoes an installation. A failure leaves that
// record on its current generation and does not stop the others.
func (s Service) UpgradeAll(ctx context.Context, opts UpgradeOptions) ([]UpgradeResult, error) {
	if s.Store == nil {
		return nil, errors.New("installation store is required")
	}
	if opts.CairnBinary == "" || opts.LifecycleBinary == "" {
		return nil, errors.New("upgrade requires the installed cairn and cairn-lifecycle programs")
	}
	records, err := s.Store.List()
	if err != nil {
		return nil, fmt.Errorf("read Cairn plugin installations: %w", err)
	}
	results := make([]UpgradeResult, 0, len(records))
	for _, listed := range records {
		results = append(results, s.upgradeOne(ctx, opts, listed))
	}
	return results, nil
}

func (s Service) upgradeOne(ctx context.Context, opts UpgradeOptions, listed installation.Record) UpgradeResult {
	t := Target{Harness: listed.Harness, Home: listed.Home}
	result := UpgradeResult{ID: listed.ID, Target: t, State: listed.State}
	fail := func(err error) UpgradeResult {
		result.Outcome = UpgradeFailed
		result.Notice = fmt.Sprintf("%v. The installation keeps its current generation. Run cairn plugin status, then cairn plugin install %s --home %s to retry", err, t.Harness, shellQuote(t.Home))
		return result
	}
	if listed.State == installation.StateOff {
		result.Outcome = UpgradeSkipped
		result.Notice = "turned off by undo; install it again to use the plugins"
		return result
	}
	if listed.Generation == nil {
		return fail(errors.New("installation has no generation"))
	}
	if listed.Generation.Bound {
		result.Outcome = UpgradePinned
		result.Notice = "uses an adopted bound generation, which stays pinned to its program; recall and inbox keep using it"
		return result
	}
	if err := s.checkHookStore(t); err != nil {
		return fail(err)
	}
	// Upgrade never finishes another command's interrupted transaction.
	err := s.withAccountRecovery(t, recoverNone, func(_ harness, rec installation.Record, j journal, _ func(journal) error) error {
		if rec.ID != listed.ID || rec.ID != j.ID {
			return errors.New("installation changed during upgrade")
		}
		result.State = rec.State
		if rec.State == installation.StateOff {
			result.Outcome, result.Notice = UpgradeSkipped, "turned off by undo; install it again to use the plugins"
			return nil
		}
		if rec.Generation == nil || rec.Generation.Bound {
			result.Outcome, result.Notice = UpgradePinned, "uses an adopted bound generation, which stays pinned to its program"
			return nil
		}
		if j.Program != opts.LifecycleBinary {
			// Another installed copy of Cairn owns this installation.
			result.Outcome = UpgradeSkipped
			result.Notice = fmt.Sprintf("installed from %s; upgrade it from that program", j.Program)
			return nil
		}
		before := *rec.Generation
		if err := s.upgradeUnbound(ctx, InstallOptions{CairnBinary: opts.CairnBinary, LifecycleBinary: opts.LifecycleBinary}, rec); err != nil {
			return err
		}
		next, err := s.Store.Load(rec.ID)
		if err != nil {
			return err
		}
		if next.Generation != nil && next.Generation.Binary == before.Binary {
			result.Outcome = UpgradeCurrent
			return nil
		}
		result.Outcome = UpgradeUpgraded
		result.Notice = fmt.Sprintf("now uses the new program; cairn plugin undo %s --home %s returns to the previous generation", t.Harness, shellQuote(t.Home))
		return nil
	})
	if err != nil {
		return fail(err)
	}
	return result
}

// UpgradeSummary renders results as lines for the release installer.
func UpgradeSummary(results []UpgradeResult) string {
	var b strings.Builder
	for _, r := range results {
		if r.Outcome == UpgradeCurrent {
			continue
		}
		fmt.Fprintf(&b, "Cairn plugin %s for %s (%s): %s", r.Target.Harness, r.Target.Home, r.ID, r.Outcome)
		if r.Notice != "" {
			fmt.Fprintf(&b, ": %s", r.Notice)
		}
		b.WriteString("\n")
	}
	return b.String()
}

// UpgradeFailures counts failed results.
func UpgradeFailures(results []UpgradeResult) int {
	n := 0
	for _, r := range results {
		if r.Outcome == UpgradeFailed {
			n++
		}
	}
	return n
}

func shellQuote(s string) string {
	if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789/._-+=:@") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
