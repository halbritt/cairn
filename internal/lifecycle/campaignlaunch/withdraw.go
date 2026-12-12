package campaignlaunch

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/localapi"
)

type registration struct{ Repo, Name, SupervisorID string }

// Withdraw fences the stopped installation against a replacement with the
// same name. The store also checks the owner, current revision and live roles.
func Withdraw(ctx context.Context, cfg Config) error {
	lock, err := AcquireSupervisorLock(cfg)
	if err != nil {
		return err
	}
	defer lock.Close()
	active, err := RunnerFor(cfg).ActiveAttempts(ctx)
	if err != nil {
		return err
	}
	if len(active) > 0 {
		return errors.New("finish or cancel active campaign roles before uninstalling")
	}
	path := filepath.Join(cfg.StateDirectory, "registration.json")
	raw, err := readPrivateJSONFile(path, 4096)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	var reg registration
	if err == nil {
		if err := json.Unmarshal(raw, &reg); err != nil {
			return err
		}
	}
	lc, err := localapi.NewClient(cfg.Socket, cfg.TokenFile)
	if err != nil {
		return err
	}
	defer lc.Close()
	client := Client{API: LocalAPICaller{Client: lc}}
	var page core.CampaignLauncherPage
	if err := client.API.Call(ctx, "campaign-launcher-list", core.CampaignLauncherQuery{Repo: cfg.Repo, Name: cfg.Name, IncludeOffline: true}, &page); err != nil {
		return err
	}
	if len(page.Launchers) > 0 {
		slot := page.Launchers[0]
		if reg != (registration{cfg.Repo, cfg.Name, slot.SupervisorID}) {
			return errors.New("no matching local registration for this supervisor")
		}
		if _, err = client.ChangeLauncherHealth(ctx, cfg.Repo, cfg.Name, reg.SupervisorID, slot.Revision, "withdraw", "installation removed", nil, false, ""); err != nil {
			return err
		}
	}
	if err = os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}
