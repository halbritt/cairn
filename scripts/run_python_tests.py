"""Run the repository's unittest files in separate Python processes."""
import argparse
from concurrent.futures import ThreadPoolExecutor, as_completed
from pathlib import Path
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


def run_file(path):
    started = time.monotonic()
    result = subprocess.run(
        [sys.executable, "-B", "-c", DISCOVER, "discover", "-s", "scripts", "-p", path.name],
        cwd=SCRIPTS.parent, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
    )
    return path.name, result.returncode, time.monotonic() - started, result.stdout if result.returncode else b""


def results(files, jobs):
    with ThreadPoolExecutor(max_workers=jobs) as pool:
        futures = [pool.submit(run_file, path) for path in files if path.name not in SERIAL]
        for future in as_completed(futures):
            yield future.result()
    for path in files:
        if path.name in SERIAL:
            yield run_file(path)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--jobs", type=int, default=6, help="concurrent files (1 to run serially)")
    args = parser.parse_args()
    if args.jobs < 1:
        parser.error("--jobs must be positive")
    files = sorted(SCRIPTS.glob("test_*.py"))
    if not files:
        parser.error("no Python test files found")
    failed = False
    for name, code, elapsed, output in results(files, args.jobs):
        print(f"{name} {'FAIL' if code else 'PASS'} {elapsed:.1f}s", flush=True)
        if code:
            failed = True
            sys.stdout.buffer.write(output)
            sys.stdout.buffer.flush()
    return int(failed)


if __name__ == "__main__":
    sys.exit(main())
