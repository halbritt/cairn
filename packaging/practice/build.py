#!/usr/bin/env python3
"""Build a clean-revision native archive and separate checksum evidence."""

import argparse
import gzip
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tarfile
import tempfile


sys.dont_write_bytecode = True
HERE = Path(__file__).resolve().parent
SOURCE = HERE.parent.parent
spec = importlib.util.spec_from_file_location("practice_installer", HERE / "install-practice.py")
installer = importlib.util.module_from_spec(spec)
spec.loader.exec_module(installer)


def run(*args, env=None, cwd=SOURCE):
    return subprocess.check_output(args, cwd=cwd, env=env, text=True, timeout=900).strip()


def git(*args):
    return run("git", "-C", str(SOURCE), *args)


def snapshot(stage, revision):
    # Go's VCS detector expects a .git directory. A linked worktree only has
    # a .git file, so stamp an off-tree source archive using the assigned
    # checkout's Git metadata as a read-only view.
    archive = stage / "source.tar"
    git("archive", "--format=tar", "--output", str(archive), revision)
    workspace = stage / "source"
    workspace.mkdir()
    with tarfile.open(archive) as bundle:
        bundle.extractall(workspace, filter="data")
    archive.unlink()
    (workspace / ".git").mkdir()
    metadata = dict(GIT_DIR=git("rev-parse", "--absolute-git-dir"),
                    GIT_WORK_TREE=str(workspace), GIT_OPTIONAL_LOCKS="0")
    return workspace, metadata


def clean_revision():
    installer.require(not git("status", "--porcelain", "--untracked-files=all"), "build requires a clean checkout")
    return git("rev-parse", "HEAD")


def build():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--output", type=Path, required=True)
    parser.add_argument("--evidence", type=Path, required=True)
    args = parser.parse_args()
    os.umask(0o077)
    output, evidence = (Path(os.path.abspath(value)) for value in (args.output, args.evidence))
    installer.require(output.resolve() == output and evidence.resolve() == evidence,
                      "build output and evidence may not traverse symlinks")
    installer.require(output != evidence and not output.is_relative_to(SOURCE) and not evidence.is_relative_to(SOURCE),
                      "choose separate, off-tree output and evidence directories")
    revision = clean_revision()
    system, arch = installer.native_platform()
    env = dict(os.environ, GOOS=system, GOARCH=arch, CGO_ENABLED="0", GOPROXY="off",
               GOAMD64="v1", GOARM64="v8.0")
    package_name = f"cairn-practice-{system}-{arch}-{revision}.tar.gz"
    output.mkdir(mode=0o700, parents=True, exist_ok=True)
    evidence.mkdir(mode=0o700, parents=True, exist_ok=True)
    paths = output / package_name, output / "install-practice.py", evidence / (package_name + ".json")
    installer.require(not any(os.path.lexists(path) for path in paths), "archive, installer or evidence already exists")

    with tempfile.TemporaryDirectory(prefix=".cairn-practice-build-", dir=output) as stage:
        stage = Path(stage)
        (stage / "bin").mkdir()
        packages = [f"./cmd/{Path(name).name}" for name in installer.FILES
                    if name.startswith("bin/") and name != "bin/cairn-practice"]
        workspace, metadata = snapshot(stage, revision)
        run("go", "build", "-buildvcs=true", "-trimpath", "-o", str(stage / "bin") + "/", *packages,
            env=dict(env, **metadata), cwd=workspace)
        shutil.copyfile(HERE / "cairn-practice", stage / "bin/cairn-practice")
        shutil.copyfile(SOURCE / "LICENSE", stage / "LICENSE")
        built = json.loads(run(str(stage / "bin/cairn"), "version"))["data"]
        toolchain = run("go", "version", env=env)
        installer.require(clean_revision() == revision and built.get("vcs_revision") == revision
                          and built.get("vcs_modified") is False, "binary does not identify the clean build revision")
        entries = {}
        for name, mode in installer.FILES.items():
            path = stage / name
            path.chmod(mode)
            with path.open("rb") as stream:
                entries[name] = {"mode": mode, "size": path.stat().st_size, "sha256": installer.digest(stream)}
        data = {"schema": installer.PACKAGE_SCHEMA, "source_sha": revision, "os": system, "arch": arch,
                "cairn_version": built, "toolchain": toolchain, "license": "Apache-2.0",
                "dependencies": ["Python 3.11+", "Linux 5.10+ with pidfd and /proc",
                                 "PostgreSQL 16+ with matching pgvector"],
                "files": entries}
        raw = (json.dumps(data, indent=2, sort_keys=True) + "\n").encode()
        installer.manifest(raw)
        installer.write_file(stage / "manifest.json", raw, 0o644)
        temp_archive = stage / package_name
        with temp_archive.open("wb") as compressed:
            with gzip.GzipFile(fileobj=compressed, filename="", mode="wb", mtime=0) as stream:
                with tarfile.open(fileobj=stream, mode="w", format=tarfile.USTAR_FORMAT) as bundle:
                    for name in ("manifest.json", *installer.FILES):
                        item = bundle.gettarinfo(str(stage / name), arcname=name)
                        item.uid = item.gid = item.mtime = 0
                        item.uname = item.gname = ""
                        with (stage / name).open("rb") as content:
                            bundle.addfile(item, content)
        with temp_archive.open("rb") as stream:
            archive_sha = installer.digest(stream)
        installer_raw = (HERE / "install-practice.py").read_bytes()
        os.link(temp_archive, paths[0])
        installer.write_file(paths[1], installer_raw, 0o755)
        receipt = {"archive": str(paths[0]), "sha256": archive_sha, "installer": str(paths[1]),
                   "installer_sha256": hashlib.sha256(installer_raw).hexdigest(), "manifest": data}
        installer.write_file(paths[2], (json.dumps(receipt, indent=2, sort_keys=True) + "\n").encode())
        print(json.dumps({"archive": str(paths[0]), "evidence": str(paths[2]), "sha256": archive_sha}, sort_keys=True))


if __name__ == "__main__":
    try:
        build()
    except (OSError, ValueError, KeyError, subprocess.SubprocessError) as error:
        sys.exit(f"cairn practice build: {error}")
