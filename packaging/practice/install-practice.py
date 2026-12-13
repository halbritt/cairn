#!/usr/bin/env python3
"""Verify and select a local Cairn practice archive. Uses only Python stdlib."""

import argparse
from contextlib import contextmanager
import fcntl
import hashlib
import json
import os
from pathlib import Path
import platform
import re
import shutil
import stat
import sys
import tarfile
import tempfile


FILES = {"LICENSE": 0o644, **{f"bin/{name}": 0o755 for name in (
    "cairn", "cairn-lifecycle", "cairn-stage-lifecycle", "cairn-codex-launch",
    "cairn-campaign-launch", "cairn-practice")}}
PACKAGE_SCHEMA = "cairn.practice-package/1"
INSTALL_SCHEMA = "cairn.practice-install/1"
MAX_ARCHIVE = 512 * 1024 * 1024
SHA = re.compile(r"[0-9a-f]{64}")
LAUNCHER = """#!/usr/bin/env python3
import hashlib, json, os, re, stat, sys
from pathlib import Path

prefix = Path(__file__).absolute().parent.parent
if prefix.resolve() != prefix:
    sys.exit("Cairn practice installation path was redirected")
with os.fdopen(os.open(prefix / "selection.json", os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)) as state:
    info = os.fstat(state.fileno())
    if not stat.S_ISREG(info.st_mode) or info.st_uid != os.getuid() or info.st_mode & 0o077:
        sys.exit("Untrusted Cairn practice installation selection")
    selected = json.loads(state.read(65536))["active"]
if not isinstance(selected, str) or not re.fullmatch(r"[0-9a-f]{64}", selected):
    sys.exit("Invalid Cairn practice installation selection")
release = prefix / "releases" / selected
script = release / "bin" / "cairn-practice"
manifest = release / "manifest.json"
if any(path.resolve() != path or not path.is_file() for path in (script, manifest)):
    sys.exit("Selected Cairn practice executable is missing or redirected")
with manifest.open() as selected_manifest, script.open("rb") as executable:
    spec = json.loads(selected_manifest.read(65536))["files"]["bin/cairn-practice"]
    if hashlib.file_digest(executable, "sha256").hexdigest() != spec["sha256"]:
        sys.exit("Selected Cairn practice executable differs from its manifest")
os.execv(sys.executable, [sys.executable, str(script), *sys.argv[1:]])
"""


def require(condition, message):
    if not condition:
        raise ValueError(message)


def native_platform():
    arch = {"x86_64": "amd64", "aarch64": "arm64"}.get(platform.machine())
    require(sys.platform == "linux" and arch, "a native Linux amd64 or arm64 build is required")
    return "linux", arch


def strict_object(pairs):
    obj = {}
    for key, value in pairs:
        require(key not in obj, f"duplicate JSON field {key}")
        obj[key] = value
    return obj


def parse_json(raw):
    return json.loads(raw, object_pairs_hook=strict_object)


def digest(stream):
    h = hashlib.sha256()
    for chunk in iter(lambda: stream.read(1024 * 1024), b""):
        h.update(chunk)
    return h.hexdigest()


def sync_dir(path):
    fd = os.open(path, os.O_DIRECTORY | os.O_RDONLY)
    try:
        os.fsync(fd)
    finally:
        os.close(fd)


def write_file(path, raw, mode=0o600):
    with path.open("xb") as stream:
        os.fchmod(stream.fileno(), mode)
        stream.write(raw)
        stream.flush()
        os.fsync(stream.fileno())


def atomic_json(path, value):
    fd, name = tempfile.mkstemp(prefix=".selection-", dir=path.parent)
    try:
        with os.fdopen(fd, "w", encoding="utf-8") as stream:
            json.dump(value, stream, sort_keys=True)
            stream.write("\n")
            stream.flush()
            os.fsync(stream.fileno())
        os.replace(name, path)
        sync_dir(path.parent)
    finally:
        Path(name).unlink(missing_ok=True)


def safe_absolute(value):
    require(os.path.isabs(value) and os.path.normpath(value) == value and value != "/",
            "use an absolute normalized path below /")
    require(not any(ord(c) < 32 or ord(c) == 127 for c in value), "path contains a control character")
    return Path(value)


def trusted_parents(path, *, create=False):
    for parent in reversed(path.parents):
        if create and not parent.exists():
            parent.mkdir(mode=0o700)
        info = parent.lstat()
        mode = info.st_mode
        require(stat.S_ISDIR(mode) and info.st_uid in (0, os.getuid())
                and (not mode & 0o022 or (info.st_uid == 0 and mode & stat.S_ISVTX)),
                f"unsafe parent directory {parent}")


def owned(path, *, directory=False, private=False):
    info = path.lstat()
    kind = stat.S_ISDIR if directory else stat.S_ISREG
    require(kind(info.st_mode) and info.st_uid == os.getuid() and not info.st_mode & (0o077 if private else 0o022)
            and (directory or info.st_nlink == 1), f"unsafe installed path {path}")
    return info


def manifest(raw):
    data = parse_json(raw)
    require(isinstance(data, dict), "package manifest must be an object")
    system, arch = native_platform()
    require(data.get("schema") == PACKAGE_SCHEMA and (data.get("os"), data.get("arch")) == (system, arch),
            f"archive does not target {system}/{arch}")
    require(isinstance(data.get("source_sha"), str) and re.fullmatch(r"[0-9a-f]{40}", data["source_sha"]),
            "archive has no full source SHA")
    require(isinstance(data.get("cairn_version"), dict)
            and data["cairn_version"].get("vcs_revision") == data["source_sha"]
            and data["cairn_version"].get("vcs_modified") is False, "archive build identity differs from its clean source")
    require(isinstance(data.get("files"), dict) and set(data["files"]) == FILES.keys(), "unexpected package files")
    for name, mode in FILES.items():
        entry = data["files"][name]
        require(isinstance(entry, dict) and set(entry) == {"mode", "size", "sha256"}
                and entry["mode"] == mode and type(entry["size"]) is int and 0 < entry["size"] <= MAX_ARCHIVE
                and isinstance(entry["sha256"], str) and SHA.fullmatch(entry["sha256"]),
                f"invalid manifest file entry {name}")
    require(sum(item["size"] for item in data["files"].values()) <= MAX_ARCHIVE, "archive expands past the size limit")
    return data


def inspect_bundle(bundle):
    entries = {}
    expanded = 0
    # Tar iteration stops at the first unknown entry. Never extract tar metadata.
    for item in bundle:
        require(item.name in {"manifest.json", *FILES} and item.name not in entries and item.isreg()
                and not item.issparse() and not item.linkname and not item.pax_headers
                and 0 < item.size <= MAX_ARCHIVE, f"unexpected archive member {item.name!r}")
        expanded += item.size
        require(expanded <= MAX_ARCHIVE, "archive expands past the size limit")
        entries[item.name] = item
    require(set(entries) == {"manifest.json", *FILES} and entries["manifest.json"].size <= 65536,
            "archive is missing a required file or its manifest exceeds the size limit")
    raw = bundle.extractfile(entries["manifest.json"]).read()
    data = manifest(raw)
    for name, mode in FILES.items():
        item = entries[name]
        require(item.size == data["files"][name]["size"] and item.mode == mode, f"archive metadata differs for {name}")
    return raw, data, entries


def populate_release(bundle, stage, raw, data, entries):
    (stage / "bin").mkdir(mode=0o700)
    for name, mode in FILES.items():
        with bundle.extractfile(entries[name]) as source, (stage / name).open("xb") as out:
            os.fchmod(out.fileno(), mode)
            h = hashlib.sha256()
            for chunk in iter(lambda: source.read(1024 * 1024), b""):
                h.update(chunk)
                out.write(chunk)
            require(h.hexdigest() == data["files"][name]["sha256"], f"archive contents differ for {name}")
            out.flush()
            os.fsync(out.fileno())
    write_file(stage / "manifest.json", raw)
    sync_dir(stage / "bin")
    sync_dir(stage)


def verified_release(release, *, expected=None):
    owned(release, directory=True, private=True)
    owned(release / "bin", directory=True, private=True)
    require({p.name for p in release.iterdir()} == {"bin", "LICENSE", "manifest.json"}
            and {p.name for p in (release / "bin").iterdir()} == {Path(n).name for n in FILES if n.startswith("bin/")},
            f"unexpected files in {release}")
    info = owned(release / "manifest.json", private=True)
    require(info.st_size <= 65536, "installed manifest exceeds the size limit")
    raw = (release / "manifest.json").read_bytes()
    require(expected is None or expected == raw, "installed manifest differs from the verified archive")
    data = manifest(raw)
    for name, mode in FILES.items():
        info = owned(release / name)
        require(info.st_size == data["files"][name]["size"] and stat.S_IMODE(info.st_mode) == mode,
                f"installed metadata differs for {name}")
        with (release / name).open("rb") as stream:
            require(digest(stream) == data["files"][name]["sha256"], f"installed contents differ for {name}")


@contextmanager
def installation(prefix, *, create=False):
    trusted_parents(prefix, create=create)
    created = False
    if create:
        try:
            prefix.mkdir(mode=0o700)
            created = True
        except FileExistsError:
            pass
    info = owned(prefix, directory=True, private=True)
    marker = {"schema": INSTALL_SCHEMA, "prefix": str(prefix), "dev": info.st_dev, "inode": info.st_ino}
    if created:
        write_file(prefix / "ownership.json", json.dumps(marker).encode())
    owned(prefix / "ownership.json", private=True)
    require(parse_json((prefix / "ownership.json").read_bytes()) == marker, "install ownership marker differs")
    fd = os.open(prefix / "lock", os.O_CREAT | os.O_NOFOLLOW | os.O_RDWR | os.O_CLOEXEC, 0o600)
    with os.fdopen(fd, "rb") as lock:
        owned(prefix / "lock", private=True)
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        for directory in (prefix / "bin", prefix / "releases"):
            if create:
                directory.mkdir(mode=0o700, exist_ok=True)
            owned(directory, directory=True, private=True)
        launcher = prefix / "bin/cairn-practice"
        if create and not os.path.lexists(launcher):
            write_file(launcher, LAUNCHER.encode(), 0o755)
        owned(launcher)
        require(launcher.read_bytes() == LAUNCHER.encode(), "stable launcher differs from this installer")
        state = prefix / "selection.json"
        selected = {"active": None, "previous": None}
        if os.path.lexists(state):
            owned(state, private=True)
            selected = parse_json(state.read_bytes())
            require(set(selected) == {"active", "previous"} and all(
                item is None or isinstance(item, str) and SHA.fullmatch(item) for item in selected.values()),
                "invalid install selection")
        yield selected


def install(args, prefix):
    archive = safe_absolute(os.path.abspath(args.archive))
    trusted_parents(archive)
    require(SHA.fullmatch(args.sha256), "provide the separately verified archive SHA-256")
    fd = os.open(archive, os.O_RDONLY | os.O_NOFOLLOW | os.O_CLOEXEC | os.O_NONBLOCK)
    with os.fdopen(fd, "rb") as stream:
        info = os.fstat(stream.fileno())
        require(stat.S_ISREG(info.st_mode) and 0 < info.st_size <= MAX_ARCHIVE, "invalid archive file")
        require(digest(stream) == args.sha256, "archive SHA-256 mismatch")
        stream.seek(0)
        with tarfile.open(fileobj=stream, mode="r:gz") as bundle:
            raw, data, entries = inspect_bundle(bundle)
            with installation(prefix, create=True) as selection:
                releases = prefix / "releases"
                target = releases / args.sha256
                if os.path.lexists(target):
                    verified_release(target, expected=raw)
                else:
                    with tempfile.TemporaryDirectory(prefix=".install-", dir=releases) as stage:
                        stage = Path(stage)
                        populate_release(bundle, stage, raw, data, entries)
                        os.rename(stage, target)
                        sync_dir(releases)
                changed = selection["active"] != args.sha256
                if changed:
                    if selection["active"]:
                        verified_release(releases / selection["active"])
                    atomic_json(prefix / "selection.json", {"active": args.sha256, "previous": selection["active"]})
    return {"active": args.sha256, "changed": changed, "command": str(prefix / "bin/cairn-practice")}


def select_or_remove(command, prefix):
    if command == "uninstall" and not os.path.lexists(prefix):
        trusted_parents(prefix)
        return {"removed": False}
    with installation(prefix) as selected:
        releases = prefix / "releases"
        if command == "rollback":
            previous = selected["previous"]
            require(previous is not None, "there is no previous verified installation")
            for release in (selected["active"], previous):
                verified_release(releases / release)
            atomic_json(prefix / "selection.json", {"active": previous, "previous": selected["active"]})
            return {"active": previous, "command": str(prefix / "bin/cairn-practice")}
        require({p.name for p in prefix.iterdir()} <= {"ownership.json", "lock", "bin", "releases", "selection.json"}
                and {p.name for p in (prefix / "bin").iterdir()} == {"cairn-practice"},
                "unexpected install contents. Preserve them before uninstalling")
        for release in releases.iterdir():
            require(SHA.fullmatch(release.name), "unexpected or incomplete installation directory")
            verified_release(release)
        shutil.rmtree(prefix)
        sync_dir(prefix.parent)
        return {"removed": True}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest="operation", required=True)
    for command in ("install", "rollback", "uninstall"):
        options = sub.add_parser(command)
        options.add_argument("--prefix", default=str(Path.home() / ".local/opt/cairn-practice"))
        if command == "install":
            options.add_argument("archive")
            options.add_argument("--sha256", required=True)
    args = parser.parse_args()
    require(sys.version_info >= (3, 11) and os.geteuid() != 0, "run as a regular user with Python 3.11 or newer")
    os.umask(0o077)
    prefix = safe_absolute(args.prefix)
    output = install(args, prefix) if args.operation == "install" else select_or_remove(args.operation, prefix)
    print(json.dumps(output, sort_keys=True))


if __name__ == "__main__":
    try:
        main()
    except (OSError, tarfile.TarError, ValueError, KeyError, TypeError) as error:
        sys.exit(f"cairn practice install: {error}")
