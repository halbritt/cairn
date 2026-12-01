"""Run the repository's unittest files in separate Python processes."""
import argparse
import ctypes
import os
from pathlib import Path
import selectors
import signal
import subprocess
import sys
import time


SCRIPTS = Path(__file__).resolve().parent
SERIAL = {
    "test_r06_retained_hook_census.py",  # Its 15-second live process census timed out with other tests running.
}
# Whole-suite discovery allows helper modules with zero cases. Use unittest's
# result, so an empty module succeeds but a crashed interpreter still fails.
DISCOVER = """import unittest
result = unittest.main(module=None, exit=False).result
raise SystemExit(not result.wasSuccessful())
"""


def stop_workers(active):
    # On Linux, adopt grandchildren orphaned during shutdown so we can reap
    # them as well as the unittest processes. Only wait on our worker groups.
    if sys.platform == "linux":
        libc = ctypes.CDLL(None, use_errno=True)
        if libc.prctl(36, 1, 0, 0, 0) != 0:  # PR_SET_CHILD_SUBREAPER
            print(f"Cannot adopt worker descendants: {os.strerror(ctypes.get_errno())}", file=sys.stderr)
    for sig in (signal.SIGTERM, signal.SIGKILL):
        for process in active:
            try:
                os.killpg(process.pid, sig)
            except ProcessLookupError:
                pass
        if sig == signal.SIGTERM:
            time.sleep(0.5)
    for process in active:
        process.stdout.close()
        process.wait()
        try:
            while True:
                os.waitpid(-process.pid, 0)
        except ChildProcessError:
            pass


def run_batch(paths, limit, cancelled):
    active = {}
    with selectors.DefaultSelector() as pipes:
        try:
            while not cancelled():
                while len(active) < limit and not cancelled():
                    path = next(paths, None)
                    if path is None:
                        break
                    started = time.monotonic()
                    process = subprocess.Popen(
                        [sys.executable, "-B", "-c", DISCOVER, "discover", "-s", "scripts", "-p", path.name],
                        cwd=SCRIPTS.parent, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                        start_new_session=True,
                    )
                    active[process] = path, started, bytearray()
                    pipes.register(process.stdout, selectors.EVENT_READ, process)
                if not active:
                    break
                for key, _ in pipes.select(timeout=0.05):
                    chunk = os.read(key.fd, 65536)
                    if chunk:
                        active[key.data][2].extend(chunk)
                    else:
                        pipes.unregister(key.fd)
                        key.fileobj.close()
                for process, (path, started, output) in list(active.items()):
                    if cancelled():
                        return
                    if process.stdout.closed and process.poll() is not None:
                        del active[process]
                        yield path.name, process.returncode, time.monotonic() - started, output if process.returncode else b""
        finally:
            if active:
                stop_workers(active)


def results(files, jobs, cancelled=lambda: False):
    for serial in (False, True):
        paths = (path for path in files if (path.name in SERIAL) == serial)
        yield from run_batch(paths, 1 if serial else jobs, cancelled)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--jobs", type=int, default=6, help="concurrent files (1 to run serially)")
    args = parser.parse_args()
    if args.jobs < 1:
        parser.error("--jobs must be positive")
    files = sorted(SCRIPTS.glob("test_*.py"))
    if not files:
        parser.error("no Python test files found")
    interrupted = 0

    def cancel(signum, frame):
        # Do not raise between launching a worker and registering its group.
        nonlocal interrupted
        interrupted = signum

    signal.signal(signal.SIGINT, cancel)
    signal.signal(signal.SIGTERM, cancel)
    failed = False
    for name, code, elapsed, output in results(files, args.jobs, lambda: interrupted):
        print(f"{name} {'FAIL' if code else 'PASS'} {elapsed:.1f}s", flush=True)
        if code:
            failed = True
            sys.stdout.buffer.write(output)
            sys.stdout.buffer.flush()
    return 128 + interrupted if interrupted else int(failed)


if __name__ == "__main__":
    sys.exit(main())
