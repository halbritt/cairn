#!/usr/bin/env python3
import importlib.util
import fcntl
import hashlib
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest

ROOT = Path(__file__).resolve().parent.parent


def load_installer():
    spec = importlib.util.spec_from_file_location("install_campaign_launcher", ROOT / "scripts" / "install-campaign-launcher.py")
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


class InstallCampaignLauncherTest(unittest.TestCase):
    def test_validate_and_render_unit_without_systemctl(self):
        mod = load_installer()
        with tempfile.TemporaryDirectory() as td:
            tmp = Path(td)
            bin_path = ROOT / "bin" / "cairn-campaign-launch"
            if not bin_path.exists():
                bin_path = tmp / "cairn-campaign-launch"
                subprocess.run(["go", "build", "-o", str(bin_path), "./cmd/cairn-campaign-launch"], cwd=ROOT, check=True)
            dummy_driver = tmp / "driver.sh"
            dummy_driver.write_text("#!/bin/sh\nexit 0\n")
            dummy_driver.chmod(0o755)
            auth = tmp / "auth.json"
            auth.write_text('{"tokens":{"access_token":"oauth"}}')
            for token in ("token", "session-token"):
                (tmp / token).write_text("fixture-" + token)
                (tmp / token).chmod(0o600)
            cfg_file = tmp / "src.json"
            cfg_file.write_text(json.dumps({
                "schema": "cairn.campaign-launcher/1",
                "name": "starter-codex",
                "repo": str(tmp / "repo"),
                "socket": str(tmp / "api.sock"),
                "token_file": str(tmp / "token"),
                "session_token_file": str(tmp / "session-token"),
                "harness": "codex",
                "model": "gpt-5-codex",
                "driver": "command-session",
                "route": "subscription:openai-codex",
                "capacity_key": "codex-main",
                "max_concurrent": 2,
                "launch_spacing_seconds": 1,
                "capabilities": ["lead", "builder", "reviewer"],
                "workspaces": [str(tmp / "repo")],
                "subscription_only": True,
                "no_paid_fallback": True,
                "state_directory": str(tmp / "state"),
                "command": [str(dummy_driver)],
                "subscription_auth_files": [str(auth)],
            }))
            home = tmp / "cairn-home"
            units = tmp / "systemd-user"
            dest, unit_path = mod.install(bin_path, cfg_file, home, units, activate_unit=False)
            self.assertEqual(dest, home / "campaign-launchers" / "starter-codex.json")
            self.assertTrue(dest.exists())
            self.assertEqual(os.stat(dest).st_mode & 0o777, 0o600)
            self.assertEqual(os.stat(unit_path).st_mode & 0o777, 0o644)
            unit_text = unit_path.read_text()
            self.assertIn("ExecStart=", unit_text)
            self.assertIn("serve --config", unit_text)
            self.assertIn("KillMode=control-group", unit_text)

            self.assertIn("Type=notify", unit_text)
            config = json.loads(cfg_file.read_bytes())
            cfg_file.write_text(json.dumps(dict(config, route="subscription:other")))
            with self.assertRaisesRegex(ValueError, "--force"):
                mod.install(bin_path, cfg_file, home, units, activate_unit=False)
            cfg_file.write_text(json.dumps(config))
            state = Path(config["state_directory"])
            state.mkdir(exist_ok=True)
            digest = hashlib.sha256((config["repo"] + "\0" + config["name"]).encode()).hexdigest()[:32]
            with (state / ("cairn-campaign-launcher-" + digest + ".lock")).open("w") as lock:
                fcntl.flock(lock, fcntl.LOCK_EX)
                with self.assertRaisesRegex(ValueError, "live launcher"):
                    mod.install(bin_path, cfg_file, home, units, activate_unit=False, force=True)
                with self.assertRaisesRegex(ValueError, "live launcher"):
                    mod.uninstall(config["name"], home, units, deactivate_unit=False)
            attempts = state / "attempts"
            attempts.mkdir()
            (attempts / "live.json").write_text("{}")
            with self.assertRaisesRegex(ValueError, "finish or cancel"):
                mod.uninstall(config["name"], home, units, deactivate_unit=False)
            (attempts / "live.json").unlink()
            self.assertEqual(json.loads(dest.read_bytes()), config)

            # Changing capacity_key/model without --force must be refused; --force succeeds.
            changed_cfg = json.loads(cfg_file.read_text())
            changed_cfg["model"] = "gpt-5-codex-v2"
            cfg_file.write_text(json.dumps(changed_cfg))
            with self.assertRaises(ValueError):
                mod.install(bin_path, cfg_file, home, units, activate_unit=False)
            mod.install(bin_path, cfg_file, home, units, activate_unit=False, force=True)

            # Route not ready (missing auth file) must fail closed unless --allow-not-ready.
            auth.unlink()
            with self.assertRaises(ValueError):
                mod.install(bin_path, cfg_file, home, units, activate_unit=False, force=True)

            # Uninstall removes both config and unit cleanly.
            mod.uninstall("starter-codex", home, units, deactivate_unit=False)
            self.assertFalse(dest.exists())
            self.assertFalse(unit_path.exists())


if __name__ == "__main__":
    unittest.main()
