#!/usr/bin/env python3
"""Install or update one owner-configured Cairn continuing-role campaign launcher service."""
import argparse
import fcntl
import json
import hashlib
import re
import os
from pathlib import Path
import subprocess
import tempfile


def quoted(value):
    return '"' + str(value).replace("\\", "\\\\").replace('"', '\\"').replace("%", "%%").replace("$", "$$") + '"'


def write_atomic(path: Path, data: bytes, mode: int):
    path.parent.mkdir(parents=True, exist_ok=True)
    stream = tempfile.NamedTemporaryFile(mode="wb", dir=path.parent, prefix="." + path.name + "-", suffix=".tmp", delete=False)
    tmp = Path(stream.name)
    try:
        with stream:
            os.fchmod(stream.fileno(), mode)
            stream.write(data)
            stream.flush()
            os.fsync(stream.fileno())
        tmp.replace(path)
    finally:
        tmp.unlink(missing_ok=True)


def render_unit(binary: Path, destination: Path, name: str) -> str:
    return f"""[Unit]
Description=Cairn continuing-role campaign launcher for {name}
After=cairn-api.service
StartLimitIntervalSec=0

[Service]
Type=notify
NotifyAccess=main
TimeoutStartSec=120s
ExecStart={quoted(binary)} serve --config {quoted(destination)}
Restart=on-failure
RestartSec=5s
TimeoutStopSec=45s
KillMode=control-group
UMask=0077

[Install]
WantedBy=default.target
"""


def checked_name(name):
    if not isinstance(name, str) or not re.fullmatch(r"[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}", name):
        raise ValueError("invalid launcher name")
    return name


def service_running(unit):
    probe = subprocess.run(["systemctl", "--user", "is-active", unit], capture_output=True, text=True)
    if probe.returncode not in (0, 3, 4):
        raise RuntimeError(f"cannot determine service state for {unit}")
    return probe.stdout.strip() not in ("inactive", "failed", "unknown")


def guard_idle(destination, *, offline=False):
    config = json.loads(destination.read_bytes())
    state = Path(config["state_directory"])
    digest = hashlib.sha256((config["repo"] + "\0" + config["name"]).encode()).hexdigest()[:32]
    lock = state / ("cairn-campaign-launcher-" + digest + ".lock")
    if offline and lock.exists():
        with lock.open("rb") as stream:
            try:
                fcntl.flock(stream, fcntl.LOCK_EX | fcntl.LOCK_NB)
            except BlockingIOError as exc:
                raise ValueError("refusing to modify a live launcher with --no-activate") from exc
    attempts = state / "attempts"
    if attempts.exists() and any(p.suffix == ".json" for p in attempts.iterdir()):
        raise ValueError("finish or cancel campaign roles and wait for retirement first")


def default_binary():
    installed = Path.home() / ".local/bin/cairn-campaign-launch"
    if installed.is_file():
        return installed
    return Path(__file__).resolve().parents[1] / "bin/cairn-campaign-launch"


def install(
    binary: Path,
    source: Path,
    home: Path,
    unit_directory: Path,
    activate_unit: bool = True,
    allow_not_ready: bool = False,
    force: bool = False,
):
    directory = home / "campaign-launchers"
    directory.mkdir(mode=0o700, parents=True, exist_ok=True)
    frozen_bytes = source.read_bytes()
    stream = tempfile.NamedTemporaryFile(mode="wb", dir=directory, prefix=".install-", suffix=".tmp", delete=False)
    temp_path = Path(stream.name)
    try:
        with stream:
            os.fchmod(stream.fileno(), 0o600)
            stream.write(frozen_bytes)
            stream.flush()
            os.fsync(stream.fileno())
        proc = subprocess.run(
            [str(binary), "check", "--config", str(temp_path)],
            check=True,
            capture_output=True,
            text=True,
        )
        check_out = json.loads(proc.stdout)
        name = checked_name(check_out.get("name"))
        if not allow_not_ready and not check_out.get("route_ready", False):
            reason = check_out.get("route_reason") or "route_unavailable"
            raise ValueError(f"campaign launcher {name} route is not ready: {reason}")
        parsed = json.loads(frozen_bytes.decode())
        destination = directory / (name + ".json")
        unit_directory.mkdir(parents=True, exist_ok=True)
        with (unit_directory / (".cairn-campaign-launch-" + name + ".lock")).open("a") as lock:
            fcntl.flock(lock, fcntl.LOCK_EX)
            if destination.exists():
                existing = json.loads(destination.read_bytes())
                if existing != parsed and not force:
                    raise ValueError(f"refusing to change launcher {name} configuration without --force")
                if existing != parsed or not activate_unit:
                    guard_idle(destination, offline=not activate_unit)
            return activate(binary, temp_path, destination, unit_directory, name, activate_unit)
    finally:
        temp_path.unlink(missing_ok=True)


def activate(binary: Path, temp_path: Path, destination: Path, unit_directory: Path, name: str, activate_unit: bool):
    unit = "cairn-campaign-launch-" + name + ".service"
    unit_path = unit_directory / unit
    if unit_path.exists():
        if not activate_unit and unit_directory == Path.home() / ".config/systemd/user" and service_running(unit):
            raise ValueError("refusing to rewrite a running service with --no-activate")
        if activate_unit:
            subprocess.run(["systemctl", "--user", "stop", unit], check=True)
    os.chmod(temp_path, 0o600)
    temp_path.replace(destination)
    write_atomic(unit_path, render_unit(binary, destination, name).encode(), 0o644)
    if activate_unit:
        subprocess.run(["systemctl", "--user", "daemon-reload"], check=True)
        subprocess.run(["systemctl", "--user", "enable", "--now", unit], check=True)
        subprocess.run(["systemctl", "--user", "is-active", unit], check=True)
    print(destination)
    print(unit_path)
    return destination, unit_path


def uninstall(name: str, home: Path, unit_directory: Path, deactivate_unit: bool = True, binary=None):
    checked_name(name)
    unit = "cairn-campaign-launch-" + name + ".service"
    unit_path = unit_directory / unit
    destination = home / "campaign-launchers" / (name + ".json")
    unit_directory.mkdir(parents=True, exist_ok=True)
    with (unit_directory / (".cairn-campaign-launch-" + name + ".lock")).open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        if destination.exists():
            guard_idle(destination, offline=not deactivate_unit)
        if not deactivate_unit and unit_directory == Path.home() / ".config/systemd/user" and service_running(unit):
            raise ValueError("refusing to remove a running service with --no-activate")
        if deactivate_unit:
            running = unit_path.exists() and service_running(unit)
            if running:
                subprocess.run(["systemctl", "--user", "stop", unit], check=True)
            try:
                if destination.exists():
                    subprocess.run([str(binary or default_binary()), "withdraw", "--config", str(destination)], check=True)
            except Exception:
                if running:
                    subprocess.run(["systemctl", "--user", "start", unit], check=True)
                raise
            if unit_path.exists():
                subprocess.run(["systemctl", "--user", "disable", unit], check=True)
        unit_path.unlink(missing_ok=True)
        destination.unlink(missing_ok=True)
        if deactivate_unit:
            subprocess.run(["systemctl", "--user", "daemon-reload"], check=False)
    print(destination)
    print(unit_path)
    return destination, unit_path


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", type=Path, default=default_binary())
    parser.add_argument("--config", type=Path)
    parser.add_argument("--home", type=Path, default=Path.home() / ".local/share/cairn")
    parser.add_argument("--unit-directory", type=Path, default=Path.home() / ".config/systemd/user")
    parser.add_argument("--no-activate", action="store_true", help="write config and unit without enabling via systemctl")
    parser.add_argument("--allow-not-ready", action="store_true", help="install even when check reports route_ready=false")
    parser.add_argument("--force", action="store_true", help="allow replacing an existing launcher's configuration")
    parser.add_argument("--uninstall", action="store_true", help="stop, disable, and remove the named launcher unit and config")
    parser.add_argument("--name", help="launcher name (required with --uninstall)")
    args = parser.parse_args()
    if args.uninstall:
        if not args.name:
            parser.error("--name is required with --uninstall")
        uninstall(args.name, args.home.resolve(), args.unit_directory.resolve(), deactivate_unit=not args.no_activate, binary=args.binary.resolve())
    else:
        if not args.config:
            parser.error("--config is required unless --uninstall is set")
        install(
            args.binary.resolve(strict=True),
            args.config.resolve(strict=True),
            args.home.resolve(),
            args.unit_directory.resolve(),
            activate_unit=not args.no_activate,
            allow_not_ready=args.allow_not_ready,
            force=args.force,
        )
