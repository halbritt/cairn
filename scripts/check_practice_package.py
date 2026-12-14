#!/usr/bin/env python3
"""Offline local package and managed practice checks. Run through mise host:exec."""

import argparse
from contextlib import contextmanager
import hashlib
import io
import json
import os
from pathlib import Path
import select
import shutil
import signal
import socket
import struct
import subprocess
import sys
import tarfile
import tempfile
import time
import uuid


def require(ok, message):
    if not ok:
        raise AssertionError(message)


def run(*args, cwd, env=None, body=None, refused=None, timeout=150):
    done = subprocess.run(args, cwd=cwd, env=env, text=True, capture_output=True,
                          input=None if body is None else json.dumps(body),
                          stdin=subprocess.DEVNULL if body is None else None, timeout=timeout)
    if refused is not None:
        require(done.returncode != 0 and refused in done.stdout + done.stderr, (args, done))
        return done
    require(done.returncode == 0, (args, done.stderr, done.stdout))
    return json.loads(done.stdout)


def file_sha(path):
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def bad_member(path, name, *, symlink=False):
    with tarfile.open(path, "w:gz") as archive:
        member = tarfile.TarInfo(name)
        if symlink:
            member.type = tarfile.SYMTYPE
            member.linkname = "/etc/passwd"
            archive.addfile(member)
        else:
            member.size = 1
            archive.addfile(member, io.BytesIO(b"x"))


def repack(source, target, *, wrong_platform=False):
    with tarfile.open(source, "r:gz") as old, tarfile.open(target, "w:gz", format=tarfile.USTAR_FORMAT) as new:
        for entry in old:
            if entry.name == "manifest.json" and wrong_platform:
                manifest = json.load(old.extractfile(entry))
                manifest["arch"] = "invalid"
                content = json.dumps(manifest).encode()
                entry.size = len(content)
                new.addfile(entry, io.BytesIO(content))
            else:
                # Distinct archive bytes with the same installed file digests.
                entry.mtime += 1
                new.addfile(entry, old.extractfile(entry))


@contextmanager
def workspace(cache):
    scratch = Path(tempfile.mkdtemp(prefix="c16-check-", dir=cache))
    try:
        yield scratch
    except BaseException:
        sys.stderr.write(f"Retained fixture evidence at {scratch}\n")
        raise
    else:
        shutil.rmtree(scratch)


def process_exit(pidfd, timeout_ms=5000):
    poll = select.poll()
    poll.register(pidfd, select.POLLIN)
    return bool(poll.poll(timeout_ms))


def verified_postmaster(root):
    data = root / "home/data"
    owner = json.loads((root / "owner.json").read_text())
    pidfile = (data / "postmaster.pid").read_text().splitlines()
    pid = int(pidfile[0])
    proc = Path("/proc") / str(pid)
    require(owner["root"] == str(root) and pid > 1 and pidfile[1] == str(data) and proc.stat().st_uid == os.getuid()
            and (proc / "cwd").samefile(data) and (proc / "exe").samefile(Path(owner["pg_bin"]) / "postgres"),
            "refused to signal a process outside the disposable practice")
    with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as client:
        client.settimeout(2)
        client.connect(str(root / "home/socket/.s.PGSQL.5432"))
        peer, uid, _ = struct.unpack("3i", client.getsockopt(socket.SOL_SOCKET, socket.SO_PEERCRED, 12))
    require((peer, uid) == (pid, os.getuid()), "fixture postmaster does not own its private socket")
    return pid


def kill_verified_postmaster(root):
    pid = verified_postmaster(root)
    with os.fdopen(os.pidfd_open(pid), "rb") as pidfd:
        require(verified_postmaster(root) == pid, "practice postmaster identity changed")
        signal.pidfd_send_signal(pidfd.fileno(), signal.SIGKILL)
        require(process_exit(pidfd.fileno()), "fixture postmaster did not exit")
    pg_socket = root / "home/socket/.s.PGSQL.5432"
    until = time.monotonic() + 10
    while time.monotonic() < until:
        with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as client:
            client.settimeout(0.1)
            try:
                client.connect(str(pg_socket))
            except ConnectionRefusedError:
                return
            except TimeoutError:
                pass
        time.sleep(0.05)
    raise AssertionError("fixture socket still has a listener after its postmaster died")


def signal_during_start(launcher, scratch, root, env, signum, pg_bin):
    barrier = scratch / ("barrier-" + signum.name)
    barrier.mkdir(mode=0o700)
    shim = barrier / "bin"
    shim.mkdir(mode=0o700)
    for name in ("initdb", "postgres", "pg_config"):
        (shim / name).symlink_to(pg_bin / name)
    wrapper = shim / "pg_ctl"
    reached = barrier / "reached"
    release = barrier / "release"
    wrapper.write_text(f"""#!/usr/bin/python3
import os, subprocess, sys, time
from pathlib import Path

real = {str(pg_bin / "pg_ctl")!r}
args = sys.argv[1:]
if args[:2] != ["-D", "data"] or args[-1:] != ["start"]:
    os.execv(real, [real, *args])
result = subprocess.run([real, *args], timeout=40)
if result.returncode:
    sys.exit(result.returncode)
Path({str(reached)!r}).write_text(str(os.getpid()))
deadline = time.monotonic() + 25
while not Path({str(release)!r}).exists():
    if time.monotonic() > deadline:
        sys.exit("fixture release deadline expired")
    time.sleep(0.03)
""")
    wrapper.chmod(0o700)
    with subprocess.Popen([launcher, "start", "--root", root, "--pg-bin", shim], cwd=scratch,
                          env=env, text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                          stdin=subprocess.DEVNULL) as parent:
        try:
            until = time.monotonic() + 40
            while not (reached.exists() and reached.stat().st_size):
                if parent.poll() is not None:
                    stdout, stderr = parent.communicate()
                    raise AssertionError(("startup exited before the PostgreSQL wait barrier", stdout, stderr))
                if time.monotonic() >= until:
                    raise AssertionError("startup did not reach its PostgreSQL wait barrier")
                time.sleep(0.03)
            pg_pid = verified_postmaster(root)
            wrapper_pid = int(reached.read_text())
            with os.fdopen(os.pidfd_open(parent.pid), "rb") as parent_fd, \
                 os.fdopen(os.pidfd_open(pg_pid), "rb") as pg_fd, \
                 os.fdopen(os.pidfd_open(wrapper_pid), "rb") as wrapper_fd:
                signal.pidfd_send_signal(parent_fd.fileno(), signum)
                release.touch()
                stdout, stderr = parent.communicate(timeout=45)
                require(parent.returncode != 0 and f"interrupted by {signum.name}" in stderr,
                        (signum.name, parent.returncode, stdout, stderr))
                require(process_exit(pg_fd.fileno()) and process_exit(wrapper_fd.fileno())
                        and not (root / "home/data/postmaster.pid").exists()
                        and not (root / "home/socket/.s.PGSQL.5432").exists()
                        and not (root / "home/api.sock").exists(),
                        "interrupted startup left a PostgreSQL or API process unaccounted for")
        finally:
            release.touch(exist_ok=True)
            if parent.poll() is None:
                parent.communicate(timeout=55)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--archive", type=Path, required=True)
    parser.add_argument("--evidence", type=Path, required=True)
    args = parser.parse_args()
    os.umask(0o077)
    archive = args.archive.resolve()
    evidence = json.loads(args.evidence.read_text())
    sha = evidence["sha256"]
    installer = Path(evidence["installer"])
    require(file_sha(archive) == sha and file_sha(installer) == evidence["installer_sha256"], "off-tree evidence differs")
    cache = Path.home() / ".cache"
    with workspace(cache) as scratch:
        env = {key: os.environ[key] for key in ("PATH", "LANG", "LC_ALL") if key in os.environ}
        prefix = scratch / "install"
        python = sys.executable
        roots = []

        def install(candidate=archive, expected=sha, **check):
            return run(python, installer, "install", candidate, "--sha256", expected, "--prefix", prefix,
                       cwd=scratch, env=env, **check)

        def practice(command, root, **check):
            return run(launcher, command, "--root", root, "--json", cwd=scratch,
                       env=check.pop("env", env), **check)

        def agent(manifest, role, operation, body, **check):
            return run(manifest["binary"], "agent", "--socket", manifest["socket"], "--token-file",
                       manifest["profiles"][role]["token_file"], operation,
                       cwd=scratch, env=env, body=body, **check)

        install(expected="0" * 64, refused="SHA-256 mismatch")
        for name, member, symlink in (("traversal", "../escaped", False), ("symlink", "bin/cairn", True)):
            bad = scratch / (name + ".tar.gz")
            bad_member(bad, member, symlink=symlink)
            install(bad, file_sha(bad), refused="unexpected archive member")
        wrong = scratch / "wrong.tar.gz"
        repack(archive, wrong, wrong_platform=True)
        install(wrong, file_sha(wrong), refused="does not target")
        require(not prefix.exists() and not (scratch / "escaped").exists(), "bad archive left installation or traversal state")
        prefix.mkdir(mode=0o700)
        (prefix / "foreign").write_text("keep")
        install(refused="ownership.json")
        require((prefix / "foreign").read_text() == "keep", "foreign install path changed")
        shutil.rmtree(prefix)
        planted = scratch / "elsewhere"
        planted.mkdir()
        prefix.symlink_to(planted, target_is_directory=True)
        install(refused="unsafe installed path")
        require(not list(planted.iterdir()), "symlink target was modified")
        prefix.unlink()

        installed = install()
        launcher = Path(installed["command"])
        require(installed["changed"] and launcher.parent.parent == prefix, "stable launcher missing")
        selection = prefix / "selection.json"
        before = selection.stat().st_mtime_ns, selection.read_bytes(), launcher.stat().st_ino
        require(not install()["changed"] and
                before == (selection.stat().st_mtime_ns, selection.read_bytes(), launcher.stat().st_ino),
                "identical install changed bytes, mtime or launcher")
        installed_license = prefix / "releases" / sha / "LICENSE"
        original_license = installed_license.read_bytes()
        installed_license.write_bytes(b"tampered")
        install(refused="installed metadata differs")
        installed_license.write_bytes(original_license)

        try:
            demo = scratch / "demo"
            roots.append(demo)
            result = practice("demo", demo)
            require(result["exact_pull"] and result["verified_reply"] and result["scripted"] and result["removed"]
                    and not demo.exists(), "scripted demo did not verify and clean up")

            root = scratch / "practice"
            other = scratch / "other"
            roots.extend((root, other))
            overridden = dict(env, CAIRN_DATABASE_URL="postgresql://127.0.0.1:1/forbidden")
            practice("start", root, env=overridden, refused="inherited target")
            require(not root.exists(), "inherited target refusal created a practice")
            require(practice("start", root)["ready"] and practice("start", other)["ready"], "retained practice not ready")
            manifest_path = root / "practice.json"
            raw = manifest_path.read_bytes()
            manifest = json.loads(raw)
            require(manifest["schema"] == "cairn.practice/1" and manifest_path.stat().st_mode & 0o077 == 0
                    and manifest["collection"] == "practice/" + manifest["practice_id"]
                    and manifest["cairn_home"] == str(root / "home")
                    and manifest["socket"] == str(root / "home/api.sock")
                    and manifest["api_build"] == evidence["manifest"]["source_sha"]
                    and file_sha(Path(manifest["binary"])) == manifest["binary_sha256"]
                    and file_sha(Path(manifest["marker"])) == manifest["marker_sha256"], "practice manifest differs")
            require(set(manifest["profiles"]) == {"seed", "recall", "decoy"}, "practice profiles differ")
            for role, binding in manifest["profiles"].items():
                path = Path(binding["token_file"])
                require(binding["name"] == role and path == root / f"home/event-profiles/{role}.token"
                        and path.stat().st_mode & 0o077 == 0, "profile layout differs")

            decision = "Retained practice fixture verifies the UTC policy."
            saved = agent(manifest, "seed", "create", {
                "request_id": str(uuid.uuid4()), "draft": {"body": decision, "kind": "decision", "claim_type": "self",
                "sensitivity": "shareable", "scope": {"repo": manifest["collection"], "task_id": "*", "run_id": "*"}},
            })["data"]
            history = {"repo": manifest["collection"], "record_id": saved["record_id"], "version": saved["version"]}
            agent(manifest, "decoy", "history", history, refused="AUTHORITY_DENIED")

            upgraded = scratch / "upgrade.tar.gz"
            repack(archive, upgraded)
            upgrade_sha = file_sha(upgraded)
            newer = install(upgraded, upgrade_sha)
            require(newer["active"] == upgrade_sha and newer["command"] == str(launcher)
                    and launcher.stat().st_ino == before[2] and practice("status", root)["ready"],
                    "upgrade changed the stable launcher or disconnected practice")
            rollback = run(python, installer, "rollback", "--prefix", prefix, cwd=scratch, env=env)
            require(rollback["active"] == sha and launcher.stat().st_ino == before[2], "rollback did not reselect old release")

            plan = root / "connect"
            plan.mkdir(mode=0o700)
            (plan / "receipt.json").write_text('{"synthetic":true}')
            practice("cleanup", root, refused="cairn connect undo")
            require(practice("status", root)["ready"], "cleanup shut down a practice with unresolved client state")
            practice("stop", root)
            require(manifest_path.read_bytes() == raw and plan.is_dir() and not practice("status", root)["ready"],
                    "stop changed retained settings")
            api_socket = Path(manifest["socket"])
            with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as occupied:
                occupied.bind(str(api_socket))
                occupied.listen()
                practice("reconnect", root, refused="unverified stale API socket")
                require(practice("status", root)["store"] == "stopped",
                        "socket collision restarted the private PostgreSQL store")
            api_socket.unlink()
            seal = root / "store.json"
            preserved_seal = scratch / "preserved-store.json"
            seal.rename(preserved_seal)
            practice("reconnect", root, refused="partial PostgreSQL initialization has no seal")
            require(not (root / "home/data/postmaster.pid").exists(), "uncertain store initialization attempted a start")
            preserved_seal.rename(seal)
            identities = root / "home/identities.json"
            identity_bytes = identities.read_bytes()
            synthetic_entries = json.loads(identity_bytes)
            identities.write_text(json.dumps([*synthetic_entries,
                                               dict(synthetic_entries[0], principal="agent/unexpected")]))
            practice("reconnect", root, refused="foreign or privileged identity")
            identities.write_bytes(identity_bytes)
            require(practice("reconnect", root)["ready"] and manifest_path.read_bytes() == raw,
                    "reconnect changed stable paths")
            retained = agent(manifest, "recall", "history", history)["data"]["versions"][0]
            require(retained["body"] == decision and retained["version"] == saved["version"],
                    "stop and reconnect did not retain the exact decision")
            plan.rename(scratch / "resolved-client-journal")

            marker = Path(manifest["marker"])
            owner = marker.read_bytes()
            marker.write_bytes(owner + b" ")
            practice("cleanup", root, refused="manifest differs")
            marker.write_bytes(owner)
            manifest_path.write_text(json.dumps(dict(manifest, cairn_home=str(other / "home"))))
            practice("stop", root, refused="manifest differs")
            manifest_path.write_bytes(raw)
            link = root / "home" / "foreign-link"
            link.symlink_to(other / "home", target_is_directory=True)
            practice("cleanup", root, refused="foreign, linked or writable")
            link.unlink()
            require(practice("status", other)["ready"], "other practice was affected by a refused command")

            receipt_path = root / "api.json"
            receipt = json.loads(receipt_path.read_text())
            api_pid = receipt["pid"]
            require(Path(f"/proc/{api_pid}/exe").samefile(manifest["binary"]), "unexpected synthetic API PID")
            with os.fdopen(os.pidfd_open(api_pid), "rb") as pidfd:
                signal.pidfd_send_signal(pidfd.fileno(), signal.SIGKILL)
                exited = select.poll()
                exited.register(pidfd, select.POLLIN)
                require(exited.poll(5000), "synthetic API did not exit after signal")
            require(not practice("status", root)["ready"], "killed API remained ready")
            require(practice("reconnect", root)["ready"], "stale API socket could not be recovered")
            practice("stop", root)

            # Real PostgreSQL crash, affecting only the verified fixture above.
            require(practice("reconnect", root)["ready"], "crash test requires a ready practice")
            other_pid = verified_postmaster(other)
            verified_api = json.loads(receipt_path.read_text())["pid"]
            require(Path(f"/proc/{verified_api}/exe").samefile(manifest["binary"]), "unexpected practice API before crash")
            pg_pidfile = root / "home/data/postmaster.pid"
            pg_lock = root / "home/socket/.s.PGSQL.5432.lock"
            pid_bytes, lock_bytes = pg_pidfile.read_bytes(), pg_lock.read_bytes()
            with os.fdopen(os.pidfd_open(verified_api), "rb") as api_fd:
                kill_verified_postmaster(root)
                require(practice("status", root)["store"] == "crashed", "dead sealed postmaster was not classified as crashed")
                require(not process_exit(api_fd.fileno(), 0), "status unexpectedly stopped the verified API")
                try:
                    pg_lock.write_bytes(lock_bytes + b"foreign line\n")
                    practice("reconnect", root, refused="stale PostgreSQL socket lock differs")
                finally:
                    pg_lock.write_bytes(lock_bytes)
                pg_socket = root / "home/socket/.s.PGSQL.5432"
                stale_socket = pg_socket.with_name(".fixture-stale-postgres-socket")
                pg_socket.rename(stale_socket)
                try:
                    with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as unrelated_listener:
                        unrelated_listener.bind(str(pg_socket))
                        unrelated_listener.listen()
                        practice("reconnect", root, refused="unverified or live PostgreSQL socket")
                finally:
                    pg_socket.unlink(missing_ok=True)
                    stale_socket.rename(pg_socket)
                require(practice("stop", root)["store"] == "crashed" and process_exit(api_fd.fileno()),
                        "stop did not terminate the independently verified API")
            practice("cleanup", root, refused="before deleting the practice")
            require(pg_pidfile.read_bytes() == pid_bytes and pg_lock.read_bytes() == lock_bytes,
                    "crash handling removed or rewrote PostgreSQL lock artifacts")
            require(practice("reconnect", root)["ready"] and manifest_path.read_bytes() == raw,
                    "PostgreSQL crash recovery changed the retained practice")
            resumed = agent(manifest, "recall", "history", history)["data"]["versions"][0]
            require(resumed["body"] == decision and resumed["version"] == saved["version"],
                    "the exact retained decision did not survive PostgreSQL recovery")
            require(verified_postmaster(other) == other_pid and practice("status", other)["ready"],
                    "crash or recovery touched the unrelated PostgreSQL store")
            practice("stop", root)
            other_pidfile = (other / "home/data/postmaster.pid").read_text().splitlines()
            other_pidfile[1] = str(root / "home/data")
            pg_pidfile.write_text("\n".join(other_pidfile) + "\n")
            try:
                practice("stop", root, refused="PostgreSQL PID identity is foreign or reused")
                require(verified_postmaster(other) == other_pid, "foreign postmaster was signalled")
            finally:
                pg_pidfile.unlink()

            pg_bin = Path(json.loads(marker.read_text())["pg_bin"])
            for signum in (signal.SIGINT, signal.SIGTERM):
                interrupted_root = scratch / signum.name.lower()
                roots.append(interrupted_root)
                signal_during_start(launcher, scratch, interrupted_root, env, signum, pg_bin)
                require(practice("status", interrupted_root)["store"] == "stopped",
                        "interrupt did not retain independently verifiable stopped state")
                require(practice("reconnect", interrupted_root)["ready"], "interrupted practice could not reconnect")
                require(practice("cleanup", interrupted_root)["removed"], "interrupted practice could not be removed")

            with subprocess.Popen(["sleep", "60"], env=env) as foreign:
                try:
                    foreign_stat = Path(f"/proc/{foreign.pid}/stat").read_text()
                    ticks = int(foreign_stat[foreign_stat.rfind(")") + 2:].split()[19])
                    stale = receipt_path.read_bytes()
                    receipt["pid"], receipt["start_ticks"], receipt["socket"] = foreign.pid, ticks, None
                    receipt_path.write_text(json.dumps(receipt))
                    practice("cleanup", root, refused="foreign process")
                    require(foreign.poll() is None, "foreign process was signalled")
                    receipt_path.write_bytes(stale)
                    pg_pidfile = root / "home/data/postmaster.pid"
                    pg_pidfile.write_text(f"{foreign.pid}\n{root / 'home/data'}\n{int(time.time())}\n5432\n../socket\n")
                    practice("stop", root, refused="PostgreSQL PID identity is foreign or reused")
                    require(foreign.poll() is None, "foreign PostgreSQL PID was signalled")
                    pg_pidfile.unlink()
                finally:
                    foreign.terminate()
                    foreign.wait(timeout=5)

            require(practice("reset", root)["ready"], "retained practice reset failed")
            reset = json.loads(manifest_path.read_text())
            require(reset["practice_id"] != manifest["practice_id"] and reset["socket"] == manifest["socket"],
                    "reset did not replace logical state at stable paths")
            agent(reset, "recall", "history", dict(history, repo=reset["collection"]), refused="NOT_FOUND")
            require(practice("cleanup", root)["removed"] and not practice("cleanup", root)["removed"]
                    and not root.exists() and practice("status", other)["ready"], "cleanup crossed practice ownership")
            require(practice("cleanup", other)["removed"], "second synthetic practice not removed")
            uninstall = run(python, installer, "uninstall", "--prefix", prefix, cwd=scratch, env=env)
            require(uninstall["removed"] and not prefix.exists(), "uninstall left files")
            print("PASS offline install, integrity controls, unchanged reinstall, upgrade, rollback and uninstall")
            print("PASS scripted exact pull/reply, retained reconnect/reset, target isolation, signal recovery and guarded cleanup")
            print("PASS sealed postmaster crash/reconnect with exact records and parent-only SIGINT/SIGTERM during startup")
        finally:
            # If a test fails after owning a practice, try the public cleanup
            # while its launcher exists. Keep uncertain evidence outside the tree.
            for root in roots:
                if root.exists() and launcher.exists():
                    try:
                        practice("cleanup", root)
                    except (AssertionError, subprocess.SubprocessError) as error:
                        sys.stderr.write(f"Practice cleanup refused at {root}: {error}\n")


if __name__ == "__main__":
    main()
