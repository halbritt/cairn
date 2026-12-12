package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/halbritt/cairn/internal/lifecycle/campaignlaunch"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "cairn-campaign-launch: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: cairn-campaign-launch <check|serve|run|status|withdraw> --config PATH [--attempt UUID]")
	}
	sub := args[0]
	fs := flag.NewFlagSet(sub, flag.ContinueOnError)
	cfgFlag := fs.String("config", "", "absolute path to campaign launcher JSON config")
	attemptFlag := fs.String("attempt", "", "campaign start role attempt UUID")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if strings.TrimSpace(*cfgFlag) == "" {
		return fmt.Errorf("--config is required")
	}
	cfgPath, err := filepath.Abs(*cfgFlag)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	switch sub {
	case "check":
		cfg, err := campaignlaunch.LoadConfig(cfgPath)
		if err != nil {
			return err
		}
		if err := campaignlaunch.CheckProfiles(cfg); err != nil {
			return err
		}
		ready, reason := campaignlaunch.CheckRouteReady(cfg, os.Getenv)
		enc, err := json.MarshalIndent(map[string]any{
			"ok":           true,
			"name":         cfg.Name,
			"harness":      cfg.Harness,
			"model":        cfg.Model,
			"driver":       cfg.Driver,
			"route":        cfg.Route,
			"route_ready":  ready,
			"route_reason": reason,
			"launcher_ids": campaignlaunch.LauncherIDs(cfg),
		}, "", "  ")
		if err != nil {
			return err
		}
		fmt.Println(string(enc))
		return nil

	case "serve":
		return campaignlaunch.Serve(ctx, cfgPath, campaignlaunch.SupervisorOptions{
			Log: os.Stderr,
		})

	case "run":
		if strings.TrimSpace(*attemptFlag) == "" {
			return fmt.Errorf("--attempt is required for run")
		}
		return campaignlaunch.RunAttempt(ctx, cfgPath, *attemptFlag, campaignlaunch.RunOptions{
			Log: os.Stderr,
		})

	case "status", "withdraw":
		cfg, err := campaignlaunch.LoadConfig(cfgPath)
		if err != nil {
			return err
		}
		ready, reason := campaignlaunch.CheckRouteReady(cfg, os.Getenv)
		if sub == "withdraw" {
			return campaignlaunch.Withdraw(ctx, cfg)
		}
		active, err := campaignlaunch.RunnerFor(cfg).ActiveAttempts(ctx)
		if err != nil {
			return err
		}
		enc, err := json.MarshalIndent(map[string]any{
			"name":            cfg.Name,
			"route_ready":     ready,
			"route_reason":    reason,
			"unit_prefix":     campaignlaunch.UnitPrefix(cfg),
			"active_attempts": active,
		}, "", "  ")
		if err != nil {
			return err
		}
		fmt.Println(string(enc))
		return nil

	default:
		return fmt.Errorf("unknown subcommand %q", sub)
	}
}
