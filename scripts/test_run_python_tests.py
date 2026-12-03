"""Direct signals to the suite runner must also stop its disposable workers."""
import os
from pathlib import Path
import shutil
import signal
import subprocess
import sys
import tempfile
import time
import unittest


RUNNER = Path(__file__).with_name("run_python_tests.py")
TAIL = "test_serial_worker"
# Publish readiness from the child after it has installed its signal handler.
CHILD = """import os, signal, sys
from pathlib import Path
signal.signal(signal.SIGTERM, signal.SIG_IGN)
marker = Path(sys.argv[1])
ready = marker.with_suffix(".tmp")
ready.write_text(f"{os.getppid()} {os.getpid()}")
ready.replace(marker)
signal.pause()
"""
BLOCKING = f"""import subprocess, sys
from pathlib import Path
here = Path(__file__)
subprocess.run([sys.executable, '-c', {CHILD!r}, str(here.with_suffix('.child'))], check=True)
"""
MARKER = "from pathlib import Path\nPath(__file__).with_suffix('.started').touch()\n"


class RunnerCancellationTests(unittest.TestCase):
    def check_cancel(self, sig, in_tail):
        with tempfile.TemporaryDirectory() as directory:
            scripts = Path(directory) / "scripts"
            scripts.mkdir()
            runner = scripts / RUNNER.name
            shutil.copyfile(RUNNER, runner)
            active = [TAIL] if in_tail else ["test_a", "test_b"]
            queued = [] if in_tail else ["test_c", TAIL]
            for name in active:
                (scripts / (name + ".py")).write_text(BLOCKING)
            for name in queued:
                (scripts / (name + ".py")).write_text(MARKER)
            if in_tail:
                (scripts / "test_before.py").write_text(MARKER)

            # Exercise cancellation in both phases even when production has no serial tests.
            launch = ("import run_python_tests as runner\n"
                      f"runner.SERIAL.add('{TAIL}.py')\n"
                      "raise SystemExit(runner.main())")
            proc = subprocess.Popen([sys.executable, "-B", "-c", launch, "--jobs", "2"], cwd=scripts,
                                    stdout=subprocess.PIPE, stderr=subprocess.STDOUT, start_new_session=True)
            finished = False
            try:
                deadline = time.monotonic() + 15
                while not all((scripts / (name + ".child")).exists() for name in active):
                    if proc.poll() is not None or time.monotonic() >= deadline:
                        self.fail("fixture worker did not become ready")
                    time.sleep(0.02)

                proc.send_signal(sig)
                output, _ = proc.communicate(timeout=8)
                self.assertEqual(proc.returncode, 128 + sig, output)
                for name in queued:
                    self.assertFalse((scripts / (name + ".started")).exists(), name)
                if in_tail:
                    self.assertTrue((scripts / "test_before.started").exists())
                for name in active:
                    for pid in map(int, (scripts / (name + ".child")).read_text().split()):
                        with self.assertRaises(ProcessLookupError, msg=f"{name}: pid {pid} survived"):
                            os.kill(pid, 0)
                finished = True
            finally:
                # Also clean up a broken runner that exits but leaves its children alive.
                if not finished:
                    for marker in scripts.glob("*.child"):
                        for pid in map(int, marker.read_text().split()):
                            try:
                                os.kill(pid, signal.SIGKILL)
                            except ProcessLookupError:
                                pass
                proc.kill()
                proc.wait()
                proc.stdout.close()

    def test_normal_results(self):
        with tempfile.TemporaryDirectory() as directory:
            scripts = Path(directory) / "scripts"
            scripts.mkdir()
            runner = scripts / RUNNER.name
            shutil.copyfile(RUNNER, runner)
            (scripts / "test_pass.py").write_text('print("quiet success")')
            (scripts / "test_fail.py").write_text(
                'import unittest\nclass Check(unittest.TestCase):\n'
                '    def test_output(self):\n        print("x" * 100000)\n        self.fail("expected failure")\n'
            )
            result = subprocess.run([sys.executable, "-B", str(runner)], capture_output=True, timeout=15)
            self.assertEqual(result.returncode, 1)
            self.assertIn(b"test_pass.py PASS ", result.stdout)
            self.assertIn(b"test_fail.py FAIL ", result.stdout)
            self.assertIn(b"x" * 100000, result.stdout)
            self.assertIn(b"AssertionError: expected failure", result.stdout)
            self.assertNotIn(b"quiet success", result.stdout)

    def test_cancel(self):
        for sig in (signal.SIGTERM, signal.SIGINT):
            for in_tail in (False, True):
                with self.subTest(signal=sig, in_tail=in_tail):
                    self.check_cancel(sig, in_tail)
