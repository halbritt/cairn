#!/usr/bin/env python3
"""Install or update one owner-configured Cairn continuing-role campaign launcher service."""
import argparse
import fcntl
import json
from pathlib import Path
import subprocess
import tempfile


def quoted(value):
    return '"' + str(value).replace("\\", "\\\\").replace('"', '\\"').replace("%", "%%").replace("$", "$$") + '"'


def render_unit(binary: Path, destination: Path, name: str) -> str:
    return f"""[Unit]
Description=Cairn continuing-role campaign launcher for {name}
After=cairn-api.service
StartLimitIntervalSec=0

[Service]
Type=simple
ExecStart={quoted(binary)} serve --config {quoted(destination)}
Restart=on-failure
RestartSec=5s
TimeoutStopSec=45s
KillMode=control-group
UMask=0077

[Install]
WantedBy=default.target
"""


def install(binary: Path, source: Path, home: Path, unit_directory: Path, activate_unit: bool = True):
    directory = home / "campaign-launchers"
    directory.mkdir(mode=0o700, parents=True, exist_ok=True)
    frozen_bytes = source.read_bytes()
    stream = tempfile.NamedTemporaryFile(mode="wb", dir=directory, prefix=".install-", suffix=".tmp", delete=False)
    temp_path = Path(stream.name)
    try:
        with stream:
            stream.write(frozen_bytes)
        subprocess.run([str(binary), "check", "--config", str(temp_path)], check=True)
        chosen = None

        def choose(pairs):
            nonlocal chosen
            for key, value in pairs:
                if key == "name" and value is not None:
                    chosen = value
            return dict(pairs)

        parsed = json.loads(frozen_bytes.decode(), object_pairs_hook=choose)
        name = parsed.get("name") or chosen
        if not name:
            raise ValueError("campaign launcher config missing name")
        unit_directory.mkdir(parents=True, exist_ok=True)
        with (unit_directory / (".cairn-campaign-launch-" + name + ".lock")).open("a") as lock:
            fcntl.flock(lock, fcntl.LOCK_EX)
            return activate(binary, temp_path, directory / (name + ".json"), unit_directory, name, activate_unit)
    finally:
        temp_path.unlink(missing_ok=True)


def activate(binary: Path, temp_path: Path, destination: Path, unit_directory: Path, name: str, activate_unit: bool):
    unit = "cairn-campaign-launch-" + name + ".service"
    unit_path = unit_directory / unit
    if activate_unit and unit_path.exists():
        subprocess.run(["systemctl", "--user", "stop", unit], check=False)
    temp_path.replace(destination)
    unit_path.write_text(render_unit(binary, destination, name))
    if activate_unit:
        subprocess.run(["systemctl", "--user", "daemon-reload"], check=True)
        subprocess.run(["systemctl", "--user", "enable", "--now", unit], check=True)
        subprocess.run(["systemctl", "--user", "is-active", unit], check=True)
    print(destination)
    print(unit_path)
    return destination, unit_path


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", type=Path, default=Path.home() / ".local/bin/cairn-campaign-launch")
    parser.add_argument("--config", type=Path, required=True)
    parser.add_argument("--home", type=Path, default=Path.home() / ".local/share/cairn")
    parser.add_argument("--unit-directory", type=Path, default=Path.home() / ".config/systemd/user")
    parser.add_argument("--no-activate", action="store_true", help="write config and unit without enabling via systemctl")
    args = parser.parse_args()
    install(
        args.binary.resolve(strict=True),
        args.config.resolve(strict=True),
        args.home.resolve(),
        args.unit_directory.resolve(),
        activate_unit=not args.no_activate,
    )
