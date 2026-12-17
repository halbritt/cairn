"""Tests for scripts/build-release.sh and the shipped cairn-term-launch binary."""
import hashlib
import os
from pathlib import Path
import pty
import select
import shutil
import subprocess
import tarfile
import tempfile
import unittest

REPO = Path(__file__).resolve().parents[1]

STUB_GO = """#!/bin/sh
set -eu
case "$1" in
    build)
        out=
        pkg=
        shift
        while [ "$#" -gt 0 ]; do
            case "$1" in
                -o) out=$2; shift 2 ;;
                -*) shift ;;
                *) pkg=$1; shift ;;
            esac
        done
        printf '#!/bin/sh\\necho %s\\n' "$pkg" > "$out"
        chmod +x "$out"
        ;;
    version)
        printf '\\tmod\\tgithub.com/halbritt/cairn\\t%s\\n' "$TEST_RELEASE_TAG"
        printf '\\tbuild\\tvcs.revision=%s\\n' "$TEST_RELEASE_REV"
        printf '\\tbuild\\tvcs.modified=false\\n'
        ;;
    test)
        [ -z "${TEST_STRAY_FILE:-}" ] ;;
    *)
        exit 1 ;;
esac
"""

STUB_SEMANTIC = """import sys
from pathlib import Path
out = Path(sys.argv[1])
out.mkdir(parents=True, exist_ok=True)
(out / "provenance.json").write_text("{}\\n", encoding="utf-8")
"""


class ReleaseBuildTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory(prefix="cairn-release-build-")
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.repo = self.root / "repo"
        self.bin = self.root / "bin"
        self.out = self.root / "out"
        self.repo.mkdir()
        self.bin.mkdir()
        self.tag = "v0.9.9-test"

        for name in ("LICENSE", "install.sh"):
            shutil.copy2(REPO / name, self.repo / name)
        (self.repo / "scripts").mkdir()
        shutil.copy2(REPO / "scripts/build-release.sh", self.repo / "scripts/build-release.sh")
        (self.repo / "scripts/build-curl-semantic.py").write_text(STUB_SEMANTIC, encoding="utf-8")

        stub_go = self.bin / "go"
        stub_go.write_text(STUB_GO, encoding="utf-8")
        stub_go.chmod(0o755)

        subprocess.run(["git", "init", "-q"], cwd=self.repo, check=True)
        subprocess.run(["git", "config", "user.email", "test@example.invalid"], cwd=self.repo, check=True)
        subprocess.run(["git", "config", "user.name", "Test"], cwd=self.repo, check=True)
        subprocess.run(["git", "add", "."], cwd=self.repo, check=True)
        subprocess.run(["git", "commit", "-q", "-m", "fixture"], cwd=self.repo, check=True)
        subprocess.run(["git", "tag", self.tag], cwd=self.repo, check=True)
        self.rev = subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=self.repo, text=True).strip()

    def run_release(self, **extra):
        env = dict(
            os.environ,
            **extra,
            PATH=f"{self.bin}:{os.environ['PATH']}",
            TEST_RELEASE_TAG=self.tag,
            TEST_RELEASE_REV=self.rev,
        )
        return subprocess.run(
            ["sh", "scripts/build-release.sh", str(self.out), self.tag],
            cwd=self.repo,
            env=env,
            capture_output=True,
            text=True,
        )

    def test_release_ships_launcher(self):
        result = self.run_release()
        self.assertEqual(result.returncode, 0, result.stderr)

        checksums = {}
        for line in (self.out / "SHA256SUMS").read_text(encoding="utf-8").splitlines():
            digest, name = line.split()
            checksums[name] = digest
        self.assertEqual(
            set(checksums),
            {"cairn-linux-amd64.tar.gz", "cairn-linux-arm64.tar.gz", "install.sh"},
        )
        for name, expected in checksums.items():
            actual = hashlib.sha256((self.out / name).read_bytes()).hexdigest()
            self.assertEqual(actual, expected)

        for arch in ("amd64", "arm64"):
            with tarfile.open(self.out / f"cairn-linux-{arch}.tar.gz", "r:gz") as tf:
                names = set(tf.getnames())
            for member in (
                "LICENSE",
                "cairn",
                "cairn-lifecycle",
                "cairn-stage-lifecycle",
                "cairn-codex-launch",
                "cairn-campaign-launch",
                "cairn-term-launch",
            ):
                self.assertIn(member, names, f"{arch} archive missing {member}")
            self.assertFalse(any(n.startswith("share") for n in names))
            if arch == "amd64":
                self.assertIn("semantic/provenance.json", names)
            else:
                self.assertFalse(any(n.startswith("semantic") for n in names))

    def test_release_stops_when_the_built_in_files_are_wrong(self):
        result = self.run_release(TEST_STRAY_FILE="1")
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(list(self.out.iterdir()) if self.out.exists() else [], [])

    def test_cairn_term_launch_builds_static_and_starts_in_clean_env(self):
        binary = self.root / "cairn-term-launch"
        env = dict(os.environ, CGO_ENABLED="0", GOOS="linux")
        subprocess.run(
            ["go", "build", "-trimpath", "-o", str(binary), "./cmd/cairn-term-launch"],
            cwd=REPO,
            env=env,
            check=True,
        )
        clean_home = self.root / "clean-home"
        clean_home.mkdir()
        clean_env = {"HOME": str(clean_home), "PATH": "/usr/bin:/bin", "TERM": "xterm-256color"}

        # Non-TTY invocation execs the wrapped command directly.
        direct = subprocess.run(
            [str(binary), "--", "/bin/sh", "-c", "printf ready"],
            env=clean_env,
            capture_output=True,
            text=True,
            check=True,
        )
        self.assertEqual(direct.stdout, "ready")

        # TTY invocation allocates a PTY and exports CAIRN_TERMINAL_WAKE_SOCKET.
        master, slave = pty.openpty()
        try:
            proc = subprocess.Popen(
                [str(binary), "--", "/bin/sh", "-c", 'test -S "$CAIRN_TERMINAL_WAKE_SOCKET"'],
                stdin=slave,
                stdout=slave,
                stderr=slave,
                env=clean_env,
                start_new_session=True,
            )
            os.close(slave)
            slave = -1
            output = bytearray()
            while proc.poll() is None:
                if select.select([master], [], [], 0.05)[0]:
                    try:
                        chunk = os.read(master, 4096)
                    except OSError:
                        break
                    if not chunk:
                        break
                    output.extend(chunk)
            rc = proc.wait(timeout=5)
            self.assertEqual(rc, 0, output.decode("utf-8", errors="replace"))
        finally:
            if slave >= 0:
                os.close(slave)
            os.close(master)


if __name__ == "__main__":
    unittest.main()
