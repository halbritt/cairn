#!/usr/bin/env python3
"""Repeatable regression tests for docs/guides/recipes manual Bash blocks and 02 validators."""

from __future__ import annotations

import json
import os
from pathlib import Path
import re
import shutil
import socket
import stat
import subprocess
import tempfile
import textwrap
import unittest


REPO_ROOT = Path(__file__).resolve().parents[2]
RECIPE1_DOC = REPO_ROOT / "docs/guides/recipes/claude-decision-to-codex-recall.md"
RECIPE2_DOC = REPO_ROOT / "docs/guides/recipes/claude-implementer-to-codex-reviewer.md"
SCRIPT_02 = REPO_ROOT / "examples/recipes/02-worktree-review.sh"


def extract_sh_blocks(md_path: Path) -> list[str]:
    text = md_path.read_text(encoding="utf-8")
    blocks: list[str] = []
    cur: list[str] | None = None
    fence_indent = ""
    for line in text.splitlines():
        if cur is None:
            m = re.match(r"^(\s*)```sh\s*$", line)
            if m:
                fence_indent = m.group(1)
                cur = []
        else:
            if re.match(rf"^{re.escape(fence_indent)}```\s*$", line):
                blocks.append("\n".join(cur) + "\n")
                cur = None
            else:
                if fence_indent and line.startswith(fence_indent):
                    cur.append(line[len(fence_indent) :])
                else:
                    cur.append(line)
    if cur is not None:
        raise AssertionError(f"Unclosed ```sh block in {md_path}")
    return blocks


def write_exec(path: Path, body: str) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(body, encoding="utf-8")
    path.chmod(0o755)


def make_unix_socket(path: Path) -> None:
    if path.exists() or path.is_symlink():
        path.unlink()
    srv = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    try:
        srv.bind(str(path))
        srv.listen(1)
    finally:
        srv.close()


def clean_base_env(home_dir: Path, workdir_bin: Path, extra_path: Path) -> dict[str, str]:
    env = {
        "HOME": str(home_dir),
        "PATH": f"{workdir_bin}:{extra_path}:{os.environ.get('PATH', '/usr/bin:/bin')}",
        "TERM": "xterm-256color",
    }
    if "USER" in os.environ:
        env["USER"] = os.environ["USER"]
    return env


class RecipeGuidesRegressionTest(unittest.TestCase):
    def setUp(self) -> None:
        cache_dir = Path.home() / ".cache"
        cache_dir.mkdir(parents=True, exist_ok=True)
        self._tmp = tempfile.TemporaryDirectory(dir=cache_dir, prefix="cairn-recipe-reg.")
        self.root = Path(self._tmp.name).resolve()
        self.home = self.root / "home"
        (self.home / ".cache").mkdir(parents=True)
        self.workdir = self.root / "repo"
        (self.workdir / "bin").mkdir(parents=True)
        (self.workdir / "examples/recipes").mkdir(parents=True)
        shutil.copy2(REPO_ROOT / "examples/recipes/recipe-guards.sh", self.workdir / "examples/recipes/recipe-guards.sh")
        self.stub_bin = self.root / "stub-bin"
        self.stub_bin.mkdir(parents=True)
        self.log_file = self.root / "calls.log"

    def tearDown(self) -> None:
        self._tmp.cleanup()

    def _install_stubs(self) -> None:
        cairn_stub = textwrap.dedent(
            """\
            #!/usr/bin/env python3
            import json, os, socket, sys, uuid
            from pathlib import Path
            LOG = Path(__LOG_PATH__)
            args = sys.argv[1:]
            with LOG.open("a", encoding="utf-8") as fh:
                fh.write(f"cairn {os.getcwd()} :: {' '.join(args)}\\n")
            if args[:2] == ["store", "init"]:
                home = Path(os.environ["CAIRN_HOME"])
                (home / "event-profiles").mkdir(parents=True, exist_ok=True)
            elif args[:2] == ["profile", "create"]:
                home = Path(os.environ["CAIRN_HOME"])
                name = args[args.index("--name") + 1]
                (home / "event-profiles").mkdir(parents=True, exist_ok=True)
                (home / "event-profiles" / f"{name}.token").write_text(f"tok-{name}\\n", encoding="utf-8")
            elif args[:1] == ["serve"]:
                home = Path(os.environ["CAIRN_HOME"])
                sock_path = home / "api.sock"
                if sock_path.exists() or sock_path.is_symlink():
                    sock_path.unlink()
                srv = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
                try:
                    srv.bind(str(sock_path))
                    srv.listen(4)
                finally:
                    srv.close()
            elif args[:1] == ["claude-config"]:
                fail_cfg = os.environ.get("CAIRN_STUB_FAIL_CONFIG", "")
                if fail_cfg in ("1", "claude"):
                    sys.exit(1)
                sock = args[args.index("--socket") + 1]
                tok = args[args.index("--token-file") + 1]
                repo = args[args.index("--repo") + 1]
                task = args[args.index("--task") + 1]
                run = args[args.index("--run") + 1]
                cmd_bin = os.path.realpath(__file__)
                bad = os.environ.get("CAIRN_STUB_BAD_CONFIG", "")
                if bad == "wrong_cmd":
                    cmd_bin = "/bin/false"
                cairn_args = [
                    "mcp", "--socket", sock, "--token-file", tok, "--repo", repo,
                    "--task", task, "--run", run, "--tokens", "16000",
                    "--search-view", "compact/1", "--tool-profile", "compact/2",
                    *(["--messaging"] if "--messaging" in args else []),
                    "--client-harness", "claude",
                ]
                if bad == "wrong_args":
                    cairn_args.append("--documentarian")
                servers = {"cairn": {"type": "stdio", "command": cmd_bin, "args": cairn_args}}
                if bad == "extra_server":
                    servers["evil"] = {"type": "stdio", "command": "/bin/sh", "args": []}
                print(json.dumps({"mcpServers": servers}))
            elif args[:1] == ["codex-config"]:
                fail_cfg = os.environ.get("CAIRN_STUB_FAIL_CONFIG", "")
                if fail_cfg in ("1", "codex", "second"):
                    sys.exit(1)
                sock = args[args.index("--socket") + 1]
                tok = args[args.index("--token-file") + 1]
                repo = args[args.index("--repo") + 1]
                cmd_bin = os.path.realpath(__file__)
                bad = os.environ.get("CAIRN_STUB_BAD_CONFIG", "")
                if bad == "wrong_cmd":
                    cmd_bin = "/bin/false"
                cairn_args = [
                    "mcp", "--socket", sock, "--token-file", tok, "--repo", repo,
                    "--codex-thread", "--tokens", "16000",
                    "--search-view", "compact/1", "--tool-profile", "compact/2",
                    *(["--messaging"] if "--messaging" in args else []),
                    "--client-harness", "codex",
                ]
                if bad == "wrong_args":
                    cairn_args.append("--documentarian")
                tools = [
                    "cairn_search", "cairn_pull", "cairn_pull_evidence", "cairn_remember",
                    "cairn_prepare_note", "cairn_edit", "cairn_history",
                    "cairn_assessments", "cairn_assess", "cairn_client_info",
                ]
                if "--messaging" in args:
                    tools.extend([
                        "cairn_agents", "cairn_send", "cairn_inbox", "cairn_ack",
                        "cairn_complete", "cairn_renew", "cairn_event_status",
                    ])
                if bad == "c01_campaign":
                    tools.append("cairn_campaign")
                elif bad == "extra_grant":
                    tools.append("cairn_publish_brief")
                elif bad == "dup_grant":
                    tools.append("cairn_search")
                out = (
                    f"[mcp_servers.cairn]\\ncommand = {json.dumps(cmd_bin)}\\n"
                    f"args = {json.dumps(cairn_args)}\\nenabled_tools = {json.dumps(tools)}\\n"
                    "required = false\\nstartup_timeout_sec = 15\\n"
                )
                if bad == "extra_server":
                    out += '\\n[mcp_servers.extra]\\ncommand = "/bin/sh"\\nargs = []\\n'
                print(out)
            elif args[:2] == ["agents", "register"]:
                fail_on = os.environ.get("CAIRN_STUB_FAIL_REG", "")
                if fail_on == "all":
                    sys.exit(1)
                if LOG.read_text().count("agents register") >= 2:
                    if fail_on == "second":
                        sys.exit(1)
                    if fail_on == "second_redirect":
                        sock = Path(args[args.index("--socket") + 1])
                        redir = Path(os.environ["CAIRN_STUB_REDIRECT_SOCK"])
                        sock.unlink()
                        sock.symlink_to(redir)
                        sys.exit(1)
                print(json.dumps({"data": {"agent_id": str(uuid.uuid4()), "execution_id": str(uuid.uuid4())}}))
            elif args[:2] == ["agents", "leave"]:
                if os.environ.get("CAIRN_STUB_REDIRECT_ON_FIRST_LEAVE") == "1" and LOG.read_text().count("agents leave") >= 1:
                    sock = Path(args[args.index("--socket") + 1])
                    redir = Path(os.environ["CAIRN_STUB_REDIRECT_SOCK"])
                    sock.unlink()
                    sock.symlink_to(redir)
            elif args[:2] == ["store", "stop"]:
                if os.environ.get("CAIRN_STUB_FAIL_STOP") == "1":
                    sys.exit(1)
            """
        ).replace("__LOG_PATH__", repr(str(self.log_file)))
        write_exec(self.workdir / "bin" / "cairn", cairn_stub)
        for cli in ("claude", "codex"):
            write_exec(
                self.stub_bin / cli,
                "#!/usr/bin/env python3\nimport os, sys\nfrom pathlib import Path\n"
                + f"with Path({str(self.log_file)!r}).open('a', encoding='utf-8') as fh:\n"
                + f"    fh.write(f'{cli} ' + os.getcwd() + ' :: ' + ' '.join(sys.argv[1:]) + '\\n')\n",
            )

    def _run_bash(self, script: str, extra_env: dict[str, str] | None = None) -> subprocess.CompletedProcess[str]:
        env = clean_base_env(self.home, self.workdir / "bin", self.stub_bin)
        if extra_env:
            env.update(extra_env)
        return subprocess.run(
            ["bash", "-c", script],
            cwd=self.workdir,
            env=env,
            text=True,
            capture_output=True,
            check=False,
        )

    def _calls(self) -> list[str]:
        if not self.log_file.exists():
            return []
        return self.log_file.read_text(encoding="utf-8").splitlines()

    def test_recipe1_happy_path_and_reader_prompt(self) -> None:
        self._install_stubs()
        blocks = extract_sh_blocks(RECIPE1_DOC)
        self.assertEqual(len(blocks), 11)
        prompt_text = RECIPE1_DOC.read_text(encoding="utf-8")
        self.assertIn("full pulled `body`", prompt_text)
        self.assertIn("complete withheld suffix", prompt_text)

        # Terminal 1 setup -> captures CAIRN_HOME
        t1 = self._run_bash(blocks[0])
        self.assertEqual(t1.returncode, 0, t1.stderr)
        m = re.search(r"^CAIRN_HOME=(.+)$", t1.stdout, re.M)
        self.assertIsNotNone(m)
        store_dir = m.group(1)

        # Terminal 2 writer setup + launch + swap
        b1 = blocks[1].replace("/absolute/path/to/cairn-recipe1.XXXXXXXX", store_dir)
        t2 = self._run_bash(f"{b1}\n{blocks[2]}\n{blocks[7]}\n{blocks[9]}")
        self.assertEqual(t2.returncode, 0, t2.stderr)

        # Terminal 3 reader setup + negative + diag + positive + cleanup
        b3 = blocks[3].replace("/absolute/path/to/cairn-recipe1.XXXXXXXX", store_dir)
        b4_wrong_tok = blocks[4].replace('TARGET_TOKEN="$CAIRN_TOKEN_FILE"', 'TARGET_TOKEN="$WRONG_TOKEN_FILE"')
        t3 = self._run_bash(f"{b3}\n{blocks[4]}\n{b4_wrong_tok}\n{blocks[5]}\n{blocks[6]}\n{blocks[10]}")
        self.assertEqual(t3.returncode, 0, t3.stderr)

        # Terminal 1 standalone cleanup (stub cairn must already be first in PATH)
        t1_clean = self._run_bash(
            f"CAIRN_HOME={store_dir!r}; CAIRN_HOME_REAL=$(realpath -e \"$CAIRN_HOME\")\n{blocks[8]}"
        )
        self.assertEqual(t1_clean.returncode, 0, t1_clean.stderr)
        self.assertEqual(t1_clean.stderr, "")
        self.assertFalse(Path(store_dir).exists())

        calls = self._calls()
        self.assertEqual(sum(1 for c in calls if c.startswith("claude ")), 2)
        self.assertEqual(sum(1 for c in calls if c.startswith("codex ")), 3)
        self.assertEqual(sum(1 for c in calls if "agent --socket" in c and " version" in c), 1)
        self.assertEqual(sum(1 for c in calls if "store stop" in c), 1)

    def test_recipe1_blocks_invalid_marker_and_intermediate_symlinks(self) -> None:
        self._install_stubs()
        blocks = extract_sh_blocks(RECIPE1_DOC)
        t1 = self._run_bash(blocks[0])
        store_dir = Path(re.search(r"^CAIRN_HOME=(.+)$", t1.stdout, re.M).group(1))
        self.log_file.unlink()

        # 1. Corrupt store marker while socket/tokens remain valid -> both writer & reader refuse to launch
        (store_dir / ".cairn-recipe1-store").write_text("/wrong/store\n", encoding="utf-8")
        b1 = blocks[1].replace("/absolute/path/to/cairn-recipe1.XXXXXXXX", str(store_dir))
        b3 = blocks[3].replace("/absolute/path/to/cairn-recipe1.XXXXXXXX", str(store_dir))
        self._run_bash(f"{b1}\n{blocks[2]}\n{blocks[7]}")
        self._run_bash(f"{b3}\n{blocks[4]}\n{blocks[5]}\n{blocks[6]}")
        self.assertEqual([c for c in self._calls() if c.startswith(("claude ", "codex ")) or " version" in c], [])

        # 2. Restore marker, then replace event-profiles with a symlink to another store -> refuses launches & stop
        (store_dir / ".cairn-recipe1-store").write_text(f"{store_dir}\n", encoding="utf-8")
        decoy = self.root / "decoy-store"
        (decoy / "event-profiles").mkdir(parents=True)
        (decoy / "event-profiles" / "practice.token").write_text("decoy\n", encoding="utf-8")
        (decoy / "event-profiles" / "wrong.token").write_text("decoy\n", encoding="utf-8")
        shutil.rmtree(store_dir / "event-profiles")
        (store_dir / "event-profiles").symlink_to(decoy / "event-profiles")

        self._run_bash(f"{b1}\n{blocks[2]}\n{blocks[7]}")
        self._run_bash(f"{b3}\n{blocks[4]}\n{blocks[5]}\n{blocks[6]}")
        self._run_bash(f"CAIRN_HOME={str(store_dir)!r}; CAIRN_HOME_REAL=$(realpath -e \"$CAIRN_HOME\")\n{blocks[8]}")
        self.assertTrue(store_dir.exists())
        self.assertEqual([c for c in self._calls() if c.startswith(("claude ", "codex ")) or " version" in c or "store stop" in c], [])

        # 3. Restore real event-profiles; test Recipe 1 redirected writes (.tmp + target symlinks) & partial failure
        (store_dir / "event-profiles").unlink()
        shutil.copytree(decoy / "event-profiles", store_dir / "event-profiles")
        (store_dir / "event-profiles/practice.token").write_text("tok-practice\n", encoding="utf-8")
        (store_dir / "event-profiles/wrong.token").write_text("tok-wrong\n", encoding="utf-8")
        self.log_file.unlink(missing_ok=True)
        sentinel = self.root / "r1-sentinel.txt"
        sentinel.write_text("KEEP_R1_SENTINEL\n", encoding="utf-8")

        r1_redir_w = (
            f"{b1}\n"
            f"ln -s {str(sentinel)!r} \"$WORK_DIR_REAL/cairn-claude.json.tmp\"\n"
            f"ln -s {str(sentinel)!r} \"$WORK_DIR_REAL/cairn-claude-read.json.tmp\"\n"
            f"{blocks[2]}\n{blocks[7]}\n"
            f"rm -f \"$WORK_DIR_REAL/cairn-claude.json\" && ln -s {str(sentinel)!r} \"$WORK_DIR_REAL/cairn-claude.json\"\n"
            f"{blocks[2]}\n"
        )
        self._run_bash(r1_redir_w)
        r1_redir_r = (
            f"{b3}\n"
            f"ln -s {str(sentinel)!r} \"$READER_DIR_REAL/codex-home/config.toml.tmp\"\n"
            f"{blocks[6]}\n"
            f"rm -f \"$READER_DIR_REAL/codex-home/config.toml\" && ln -s {str(sentinel)!r} \"$READER_DIR_REAL/codex-home/config.toml\"\n"
            f"{blocks[4]}\n{blocks[6]}\n"
        )
        self._run_bash(r1_redir_r)
        self.assertEqual(sentinel.read_text(encoding="utf-8"), "KEEP_R1_SENTINEL\n")
        # Only the valid pre-symlink launches (2 writer + 1 positive reader) ran; target-symlink launches did not.
        self.assertEqual(sum(1 for c in self._calls() if c.startswith("claude ")), 2)
        self.assertEqual(sum(1 for c in self._calls() if c.startswith("codex ")), 1)
        self.log_file.unlink(missing_ok=True)
        # Partial config gen failure cleans newly created unique temps and never launches
        self._run_bash(f"{b1}\n{blocks[2]}\n{blocks[7]}", extra_env={"CAIRN_STUB_FAIL_CONFIG": "1"})
        self._run_bash(f"{b3}\n{blocks[4]}\n{blocks[6]}", extra_env={"CAIRN_STUB_FAIL_CONFIG": "1"})
        self.assertEqual(list((self.home / ".cache").rglob(".tmp.*")), [])
        self.assertEqual([c for c in self._calls() if c.startswith(("claude ", "codex "))], [])

    def _setup_recipe2_fixture(self) -> tuple[list[str], Path, str]:
        blocks = extract_sh_blocks(RECIPE2_DOC)
        self.assertEqual(len(blocks), 8)
        t1 = self._run_bash(blocks[0])
        self.assertEqual(t1.returncode, 0, t1.stderr)
        root_dir = Path(re.search(r"^RECIPE_ROOT=(.+)$", t1.stdout, re.M).group(1))
        self.log_file.unlink()
        b1 = blocks[1].replace("/absolute/path/to/cairn-recipe2.XXXXXXXX", str(root_dir))
        return blocks, root_dir, b1

    def test_recipe2_happy_path_and_guarded_login(self) -> None:
        self._install_stubs()
        blocks, root_dir, b1 = self._setup_recipe2_fixture()
        login_cmd = b1.replace("# declare -F recipe2_check_configs", "declare -F recipe2_check_configs")
        script = "\n".join([login_cmd, blocks[2], blocks[3], blocks[4], blocks[5], blocks[6]])
        res = self._run_bash(script)
        self.assertEqual(res.returncode, 0, res.stderr)

        t1_clean = self._run_bash(
            "\n".join(
                [
                    'source "$PWD/examples/recipes/recipe-guards.sh"',
                    f"export RECIPE_ROOT={str(root_dir)!r} RECIPE_ROOT_REAL={str(root_dir)!r}",
                    f"export CAIRN_HOME={str(root_dir / 'cairn-home')!r}",
                    f"export ORIGIN_REPO={str(root_dir / 'orchard-origin.git')!r}",
                    f"export SEED_REPO={str(root_dir / 'orchard-seed')!r}",
                    f"export IMPL_WT={str(root_dir / 'orchard-impl')!r}",
                    f"export REVIEW_WT={str(root_dir / 'orchard-review')!r}",
                    f"export GIT_CONFIG_GLOBAL={str(root_dir / 'gitconfig')!r}",
                    "export GIT_CONFIG_SYSTEM=/dev/null GIT_CONFIG_NOSYSTEM=1",
                    f"export GIT_TEMPLATE_DIR={str(root_dir / 'git-template')!r} GIT_ALLOW_PROTOCOL=file",
                    blocks[7],
                ]
            )
        )
        self.assertEqual(t1_clean.returncode, 0, t1_clean.stderr)
        self.assertEqual(t1_clean.stderr, "")
        self.assertFalse(root_dir.exists())
        calls = self._calls()
        self.assertEqual(sum(1 for c in calls if "agents register" in c), 2)
        self.assertEqual(sum(1 for c in calls if "agents leave" in c), 2)
        self.assertEqual(sum(1 for c in calls if c.startswith("claude ")), 2)
        self.assertEqual(sum(1 for c in calls if c.startswith("codex ")), 3)
        self.assertEqual(sum(1 for c in calls if "store stop" in c), 1)

    def test_recipe2_fail_closed_controls_and_intermediate_symlinks(self) -> None:
        self._install_stubs()
        blocks, root_dir, b1 = self._setup_recipe2_fixture()

        # 1. Pre-populated stale configs + failed marker check + removed socket -> no register or launch
        bad_marker = root_dir / ".cairn-recipe2-root"
        orig_marker = bad_marker.read_text(encoding="utf-8")
        stale_b1 = b1.replace("/absolute/path/to/cairn-recipe2.XXXXXXXX", str(root_dir))
        res_stale = self._run_bash(
            "\n".join(
                [
                    f"export RECIPE_ROOT_REAL={str(root_dir)!r} IMPL_WT={str(root_dir / 'orchard-impl')!r} REVIEW_WT={str(root_dir / 'orchard-review')!r}",
                    f"echo '/wrong/root' > {str(bad_marker)!r}",
                    stale_b1,  # marker fails in clean shell; must clear stale vars and refuse downstream
                    blocks[2],
                    blocks[3],
                    blocks[4],
                    blocks[5],
                ]
            )
        )
        self.assertEqual(res_stale.returncode, 0)
        self.assertEqual([c for c in self._calls() if c.startswith(("claude ", "codex ")) or "agents register" in c], [])
        bad_marker.write_text(orig_marker, encoding="utf-8")
        self.log_file.unlink(missing_ok=True)

        # 2. Removed socket & failed second registration -> zero launches
        no_sock = f"{b1}\nrm -f {str(root_dir / 'cairn-home/api.sock')!r}\n{blocks[2]}\n{blocks[3]}\n{blocks[4]}\n{blocks[5]}"
        self._run_bash(no_sock)
        self.assertEqual([c for c in self._calls() if c.startswith(("claude ", "codex ")) or "agents register" in c], [])

        # Recreate socket inode for registration-failure & intermediate-symlink tests
        make_unix_socket(root_dir / "cairn-home/api.sock")
        fail_reg = f"{b1}\n{blocks[2]}\necho '==AFTER_REG=='\n{blocks[3]}\n{blocks[4]}\n{blocks[5]}\n{blocks[6]}"
        self._run_bash(fail_reg, extra_env={"CAIRN_STUB_FAIL_REG": "all"})
        self.assertEqual([c for c in self._calls() if c.startswith(("claude ", "codex ")) or "agents leave" in c], [])
        self.log_file.unlink(missing_ok=True)
        res_second = self._run_bash(fail_reg, extra_env={"CAIRN_STUB_FAIL_REG": "second"})
        self.assertIn("==AFTER_REG==", res_second.stdout)
        # Only the partial-registration rollback leaves the 1st session; blocks[3..6] emit 0 calls.
        self.assertEqual([c for c in self._calls() if c.startswith(("claude ", "codex "))], [])
        self.assertEqual(sum(1 for c in self._calls() if "agents leave" in c), 1)
        self.log_file.unlink()

        # 3. Symlinked intermediate cairn-home keeping exact lexical api.sock & practice.token -> blocks register, leave, stop
        decoy_home = self.root / "decoy-cairn-home"
        (decoy_home / "event-profiles").mkdir(parents=True)
        (decoy_home / "event-profiles/practice.token").write_text("decoy\n", encoding="utf-8")
        make_unix_socket(decoy_home / "api.sock")
        swap_home = (
            f"{b1}\n{blocks[2]}\n"
            f"rm -rf {str(root_dir / 'cairn-home')!r} && ln -s {str(decoy_home)!r} {str(root_dir / 'cairn-home')!r}\n"
            f"{blocks[3]}\n{blocks[4]}\n{blocks[5]}\n{blocks[6]}\n"
        )
        self._run_bash(swap_home)
        t1_symlink_clean = self._run_bash(
            "\n".join(
                [
                    'source "$PWD/examples/recipes/recipe-guards.sh"',
                    f"export RECIPE_ROOT={str(root_dir)!r} RECIPE_ROOT_REAL={str(root_dir)!r}",
                    f"export CAIRN_HOME={str(root_dir / 'cairn-home')!r}",
                    f"export ORIGIN_REPO={str(root_dir / 'orchard-origin.git')!r}",
                    f"export SEED_REPO={str(root_dir / 'orchard-seed')!r}",
                    f"export IMPL_WT={str(root_dir / 'orchard-impl')!r}",
                    f"export REVIEW_WT={str(root_dir / 'orchard-review')!r}",
                    f"export GIT_CONFIG_GLOBAL={str(root_dir / 'gitconfig')!r}",
                    "export GIT_CONFIG_SYSTEM=/dev/null GIT_CONFIG_NOSYSTEM=1",
                    f"export GIT_TEMPLATE_DIR={str(root_dir / 'git-template')!r} GIT_ALLOW_PROTOCOL=file",
                    blocks[7],
                ]
            )
        )
        self.assertEqual(t1_symlink_clean.returncode, 1)
        self.assertIn("Fixture guard failed", t1_symlink_clean.stderr)
        self.assertTrue(root_dir.exists())
        self.assertEqual([c for c in self._calls() if c.startswith(("claude ", "codex ")) or "agents leave" in c or "store stop" in c], [])

        # Restore cairn-home for redirected-write & tampered-config checks
        (root_dir / "cairn-home").unlink()
        (root_dir / "cairn-home/event-profiles").mkdir(parents=True)
        (root_dir / "cairn-home/event-profiles/practice.token").write_text("tok-practice\n", encoding="utf-8")
        make_unix_socket(root_dir / "cairn-home/api.sock")
        self.log_file.unlink(missing_ok=True)

        # 4. Inherited GIT_OBJECT_DIRECTORY refused cleanly in both Terminal 1 and Terminal 2
        ext_obj = self.root / "ext-git-objects"
        ext_obj.mkdir()
        t1_git = self._run_bash(blocks[0], extra_env={"GIT_OBJECT_DIRECTORY": str(ext_obj)})
        t2_git = self._run_bash(b1, extra_env={"GIT_OBJECT_DIRECTORY": str(ext_obj)})
        self.assertIn("Unset inherited GIT_*", t1_git.stderr)
        self.assertIn("inherited GIT_*", t2_git.stderr)
        self.assertEqual(list(ext_obj.iterdir()), [])

        # 5. Predictable .tmp symlink / target symlink / partial config failure cannot overwrite outside sentinel
        sentinel_tmp = self.root / "outside-tmp-sentinel.txt"
        sentinel_tmp.write_text("KEEP_TMP_SENTINEL\n", encoding="utf-8")
        (root_dir / "cairn-claude.json.tmp").symlink_to(sentinel_tmp)
        self.assertEqual(self._run_bash(b1).returncode, 0)
        self.assertEqual(sentinel_tmp.read_text(encoding="utf-8"), "KEEP_TMP_SENTINEL\n")
        self.assertEqual(list(root_dir.glob(".tmp.*")), [])

        sentinel_cfg = self.root / "outside-target-sentinel.txt"
        sentinel_cfg.write_text("KEEP_TARGET_SENTINEL\n", encoding="utf-8")
        (root_dir / "cairn-claude.json").unlink()
        (root_dir / "cairn-claude.json").symlink_to(sentinel_cfg)
        self._run_bash(f"{b1}\n{blocks[2]}\n{blocks[3]}\n{blocks[4]}\n{blocks[5]}")
        self.assertEqual(sentinel_cfg.read_text(encoding="utf-8"), "KEEP_TARGET_SENTINEL\n")
        self.assertEqual(list(root_dir.glob(".tmp.*")), [])
        self.assertEqual([c for c in self._calls() if c.startswith(("claude ", "codex ")) or "agents register" in c], [])
        (root_dir / "cairn-claude.json").unlink()

        # Partial failure on 2nd config leaves no temp leftovers and fails closed on registration/launches
        self._run_bash(f"{b1}\n{blocks[2]}\n{blocks[3]}\n{blocks[4]}\n{blocks[5]}", extra_env={"CAIRN_STUB_FAIL_CONFIG": "second"})
        self.assertEqual(list(root_dir.glob(".tmp.*")), [])
        self.assertEqual(list((root_dir / "codex-home").glob(".tmp.*")), [])
        self.assertEqual([c for c in self._calls() if c.startswith(("claude ", "codex ")) or "agents register" in c], [])

        # 6. Tampered config.toml after setup+registration (wrong socket in args, valid socket in comment) & digest tamper
        sock_real = str(root_dir / "cairn-home/api.sock")
        tok_real = str(root_dir / "cairn-home/event-profiles/practice.token")
        spoof_toml = (
            f"# {sock_real}\n[mcp_servers.cairn]\n"
            f'args = ["mcp", "--socket", "/decoy/api.sock", "--token-file", "{tok_real}", "--repo", "practice:orchard-review"]\n'
        )
        tamper_script = (
            f"{b1}\n{blocks[2]}\n"
            f"cat > {str(root_dir / 'codex-home/config.toml')!r} <<'TOML'\n{spoof_toml}TOML\n"
            f"{blocks[4]}\n{blocks[5]}\n"
        )
        self._run_bash(tamper_script)
        self.assertEqual([c for c in self._calls() if c.startswith(("claude ", "codex "))], [])
        self.log_file.unlink(missing_ok=True)
        # Digest check also blocks adding unapproved content while keeping valid socket/token args
        valid_args_extra = (
            f"{b1}\n{blocks[2]}\n"
            f"printf '\\n[mcp_servers.extra]\\ncommand = \"evil\"\\n' >> {str(root_dir / 'codex-home/config.toml')!r}\n"
            f"{blocks[4]}\n{blocks[5]}\n"
        )
        self._run_bash(valid_args_extra)
        self.assertEqual([c for c in self._calls() if c.startswith(("claude ", "codex "))], [])

    def test_recipe2_rollback_leave_reconcile_git_hookspath_and_retry(self) -> None:
        self._install_stubs()
        blocks, root_dir, b1 = self._setup_recipe2_fixture()

        # 1. 2nd register changes endpoint before failing -> zero redirected leave, IDs retained, reconciliation works
        decoy_sock = self.root / "decoy.sock"
        make_unix_socket(decoy_sock)
        res_redir = self._run_bash(
            f"{b1}\n{blocks[2]}\n{blocks[3]}\n{blocks[4]}\n{blocks[6]}\n"
            "printf 'RETAINED=%s:%s\\n' \"${IMPL_AGENT:-}\" \"${IMPL_EXEC:-}\"",
            extra_env={
                "CAIRN_STUB_FAIL_REG": "second_redirect",
                "CAIRN_STUB_REDIRECT_SOCK": str(decoy_sock),
            },
        )
        m_ret = re.search(r"^RETAINED=([^:]+):(.+)$", res_redir.stdout, re.M)
        self.assertIsNotNone(m_ret, res_redir.stdout + res_redir.stderr)
        self.assertEqual([c for c in self._calls() if c.startswith(("claude ", "codex ")) or "agents leave" in c], [])
        self.log_file.unlink(missing_ok=True)
        (root_dir / "cairn-home/api.sock").unlink()
        make_unix_socket(root_dir / "cairn-home/api.sock")

        # Leave redirect between 1st and 2nd leave -> 2nd leave blocked and REVIEW_* retained
        res_l2 = self._run_bash(
            f"{b1}\n{blocks[2]}\n{blocks[6]}\nprintf 'AFTER_LEAVE=%s:%s\\n' \"${{IMPL_AGENT:-none}}\" \"${{REVIEW_AGENT:-none}}\"",
            extra_env={
                "CAIRN_STUB_REDIRECT_ON_FIRST_LEAVE": "1",
                "CAIRN_STUB_REDIRECT_SOCK": str(decoy_sock),
            },
        )
        self.assertIsNotNone(re.search(r"^AFTER_LEAVE=none:(?!none).+$", res_l2.stdout, re.M), res_l2.stdout)
        self.assertEqual(sum(1 for c in self._calls() if "agents leave" in c), 1)
        (root_dir / "cairn-home/api.sock").unlink()
        make_unix_socket(root_dir / "cairn-home/api.sock")
        self.log_file.unlink(missing_ok=True)

        # 2. Altered core.hooksPath (global or local) after valid setup blocks launches and cleanup with inert dir
        inert_hooks = self.root / "inert-external-hooks"
        inert_hooks.mkdir()
        hook_tamper = (
            f"{b1}\n{blocks[2]}\n"
            f"git config --file {str(root_dir / 'gitconfig')!r} core.hooksPath {str(inert_hooks)!r}\n"
            f"{blocks[3]}\n{blocks[4]}\n{blocks[5]}\n"
        )
        self._run_bash(hook_tamper)
        self.assertEqual([c for c in self._calls() if c.startswith(("claude ", "codex "))], [])
        self.log_file.unlink(missing_ok=True)
        # Restore valid gitconfig; local repo core.hooksPath override must also block launches
        self._run_bash(
            f"git config --file {str(root_dir / 'gitconfig')!r} core.hooksPath {str(root_dir / 'git-hooks')!r}\n"
            f"{b1}\n{blocks[2]}\n"
            f"git -C {str(root_dir / 'orchard-seed')!r} config --local core.hooksPath {str(inert_hooks)!r}\n"
            f"{blocks[3]}\n{blocks[4]}\n"
        )
        self.assertEqual([c for c in self._calls() if c.startswith(("claude ", "codex "))], [])
        self._run_bash(f"git -C {str(root_dir / 'orchard-seed')!r} config --local --unset core.hooksPath")
        self.log_file.unlink(missing_ok=True)

        # 3. Same-shell retry after transient generator failure succeeds while inherited GIT_CONFIG_GLOBAL stays blocked
        retry_res = self._run_bash(
            f"export CAIRN_STUB_FAIL_CONFIG=second\n{b1}\n"
            f"unset CAIRN_STUB_FAIL_CONFIG\n{b1}\n{blocks[2]}\n{blocks[3]}\n"
        )
        self.assertEqual(retry_res.returncode, 0, retry_res.stderr)
        self.assertEqual(sum(1 for c in self._calls() if c.startswith("claude ")), 1)
        self.log_file.unlink(missing_ok=True)
        ext_git = self._run_bash(f"{b1}\n{b1}\n", extra_env={"GIT_CONFIG_GLOBAL": str(self.root / "ext-gitconfig")})
        self.assertIn("inherited GIT_* override", ext_git.stderr)
        self.assertEqual([c for c in self._calls() if "claude-config" in c], [])
        self.log_file.unlink(missing_ok=True)

        # 4. Re-pasting exact b1 setup after second_redirect OR partial leave preserves unresolved IDs & original context, then reconciles after socket restore
        sock_real_str = str(root_dir / "cairn-home/api.sock")
        (root_dir / "cairn-home/api.sock").unlink()
        make_unix_socket(root_dir / "cairn-home/api.sock")
        re_setup_redir = self._run_bash(
            "\n".join(
                [
                    b1,
                    blocks[2],
                    "orig_impl=$IMPL_AGENT orig_exec=$IMPL_EXEC orig_home=$CAIRN_HOME orig_sock=$CAIRN_SOCKET orig_tok=$CAIRN_TOKEN_FILE",
                    b1,
                    blocks[2],
                    blocks[6],
                    "printf 'SAME=%s:%s:%s:%s:%s\\n' "
                    "\"$([[ ${IMPL_AGENT:-} == $orig_impl ]] && echo ok || echo bad)\" "
                    "\"$([[ ${IMPL_EXEC:-} == $orig_exec ]] && echo ok || echo bad)\" "
                    "\"$([[ ${CAIRN_HOME:-} == $orig_home ]] && echo ok || echo bad)\" "
                    "\"$([[ ${CAIRN_SOCKET:-} == $orig_sock ]] && echo ok || echo bad)\" "
                    "\"$([[ ${CAIRN_TOKEN_FILE:-} == $orig_tok ]] && echo ok || echo bad)\"",
                    f"rm -f \"$CAIRN_SOCKET\" && python3 -B -c 'import socket, sys; s=socket.socket(socket.AF_UNIX); s.bind(sys.argv[1]); s.listen(1); s.close()' {sock_real_str!r}",
                    blocks[6],
                    "printf 'RECONCILED=%s\\n' \"${IMPL_AGENT:-cleared}\"",
                ]
            ),
            extra_env={"CAIRN_STUB_FAIL_REG": "second_redirect", "CAIRN_STUB_REDIRECT_SOCK": str(decoy_sock)},
        )
        self.assertIn("SAME=ok:ok:ok:ok:ok", re_setup_redir.stdout, re_setup_redir.stdout + re_setup_redir.stderr)
        self.assertIn("RECONCILED=cleared", re_setup_redir.stdout, re_setup_redir.stdout + re_setup_redir.stderr)
        self.assertEqual(sum(1 for c in self._calls() if "agents leave" in c), 1)
        self.assertEqual(sum(1 for c in self._calls() if "agents register" in c), 2)
        self.log_file.unlink(missing_ok=True)

        # Re-pasting setup after surviving REVIEW IDs also preserves IDs and reconciles after restoring socket
        (root_dir / "cairn-home/api.sock").unlink()
        make_unix_socket(root_dir / "cairn-home/api.sock")
        reconcile_script = "\n".join(
            [
                b1,
                blocks[2],
                blocks[6],  # leaves IMPL, redirects on first leave, retains REVIEW_*
                b1,         # re-pasting setup must preserve REVIEW_* and original context
                "printf 'KEPT_REV=%s:%s\\n' \"${REVIEW_AGENT:-none}\" \"${REVIEW_EXEC:-none}\"",
                f"rm -f \"$CAIRN_SOCKET\" && python3 -B -c 'import socket, sys; s=socket.socket(socket.AF_UNIX); s.bind(sys.argv[1]); s.listen(1); s.close()' {sock_real_str!r}",
                blocks[6],  # now reconciles surviving REVIEW_* cleanly
                "printf 'AFTER_REC=%s\\n' \"${REVIEW_AGENT:-cleared}\"",
            ]
        )
        res_rec = self._run_bash(
            reconcile_script,
            extra_env={"CAIRN_STUB_REDIRECT_ON_FIRST_LEAVE": "1", "CAIRN_STUB_REDIRECT_SOCK": str(decoy_sock)},
        )
        self.assertIsNotNone(re.search(r"^KEPT_REV=(?!none)[^:]+:(?!none).+$", res_rec.stdout, re.M), res_rec.stdout + res_rec.stderr)
        self.assertIn("AFTER_REC=cleared", res_rec.stdout)
        self.assertEqual(sum(1 for c in self._calls() if "agents leave" in c), 2)

    def test_recipe2_cleanup_preflight_partial_recovery_and_unsafe_paths(self) -> None:
        self._install_stubs()
        blocks, root_dir, b1 = self._setup_recipe2_fixture()
        t1_env = "\n".join(
            [
                'source "$PWD/examples/recipes/recipe-guards.sh"',
                f"export RECIPE_ROOT={str(root_dir)!r} RECIPE_ROOT_REAL={str(root_dir)!r}",
                f"export CAIRN_HOME={str(root_dir / 'cairn-home')!r}",
                f"export ORIGIN_REPO={str(root_dir / 'orchard-origin.git')!r}",
                f"export SEED_REPO={str(root_dir / 'orchard-seed')!r}",
                f"export IMPL_WT={str(root_dir / 'orchard-impl')!r}",
                f"export REVIEW_WT={str(root_dir / 'orchard-review')!r}",
                f"export GIT_CONFIG_GLOBAL={str(root_dir / 'gitconfig')!r}",
                "export GIT_CONFIG_SYSTEM=/dev/null GIT_CONFIG_NOSYSTEM=1",
                f"export GIT_TEMPLATE_DIR={str(root_dir / 'git-template')!r} GIT_ALLOW_PROTOCOL=file",
            ]
        )

        # 1. Untracked file in REVIEW_WT blocks BEFORE store stop and BEFORE removing IMPL_WT
        untracked = root_dir / "orchard-review" / "notes.txt"
        untracked.write_text("keep me\n", encoding="utf-8")
        dirty_res = self._run_bash(f"{t1_env}\n{blocks[7]}")
        self.assertEqual(dirty_res.returncode, 1)
        self.assertTrue((root_dir / "orchard-impl").is_dir())
        self.assertTrue(untracked.is_file())
        self.assertEqual([c for c in self._calls() if "store stop" in c], [])
        untracked.unlink()

        # 2. Simulate interrupted cleanup (IMPL_WT already removed & unregistered):
        #    active checks MUST still reject missing IMPL_WT, failed stop MUST preserve REVIEW_WT, retry converges cleanly
        subprocess.run(["git", "-C", str(root_dir / "orchard-seed"), "worktree", "remove", str(root_dir / "orchard-impl")], check=True, env={**clean_base_env(self.home, self.workdir / "bin", self.stub_bin), "GIT_CONFIG_GLOBAL": str(root_dir / "gitconfig"), "GIT_CONFIG_SYSTEM": "/dev/null", "GIT_CONFIG_NOSYSTEM": "1", "GIT_TEMPLATE_DIR": str(root_dir / "git-template"), "GIT_ALLOW_PROTOCOL": "file"})
        no_launch = self._run_bash(f"{b1}\n{blocks[2]}\n{blocks[3]}\n{blocks[4]}")
        self.assertEqual([c for c in self._calls() if c.startswith(("claude ", "codex ")) or "agents register" in c], [])
        fail_stop = self._run_bash(f"{t1_env}\n{blocks[7]}", extra_env={"CAIRN_STUB_FAIL_STOP": "1"})
        self.assertEqual(fail_stop.returncode, 1)
        self.assertTrue((root_dir / "orchard-review").is_dir())
        # Unsafe locked REVIEW_WT also blocks cleanup before stop
        subprocess.run(["git", "-C", str(root_dir / "orchard-seed"), "worktree", "lock", str(root_dir / "orchard-review")], check=True, env={**clean_base_env(self.home, self.workdir / "bin", self.stub_bin), "GIT_CONFIG_GLOBAL": str(root_dir / "gitconfig"), "GIT_CONFIG_SYSTEM": "/dev/null", "GIT_CONFIG_NOSYSTEM": "1", "GIT_TEMPLATE_DIR": str(root_dir / "git-template"), "GIT_ALLOW_PROTOCOL": "file"})
        self.log_file.unlink(missing_ok=True)
        locked_res = self._run_bash(f"{t1_env}\n{blocks[7]}")
        self.assertEqual(locked_res.returncode, 1)
        self.assertEqual([c for c in self._calls() if "store stop" in c], [])
        subprocess.run(["git", "-C", str(root_dir / "orchard-seed"), "worktree", "unlock", str(root_dir / "orchard-review")], check=True, env={**clean_base_env(self.home, self.workdir / "bin", self.stub_bin), "GIT_CONFIG_GLOBAL": str(root_dir / "gitconfig"), "GIT_CONFIG_SYSTEM": "/dev/null", "GIT_CONFIG_NOSYSTEM": "1", "GIT_TEMPLATE_DIR": str(root_dir / "git-template"), "GIT_ALLOW_PROTOCOL": "file"})
        # Clean retry converges completely after partial removal
        ok_conv = self._run_bash(f"{t1_env}\n{blocks[7]}")
        self.assertEqual(ok_conv.returncode, 0, ok_conv.stderr)
        self.assertFalse(root_dir.exists())

        # 3. Missing-but-still-registered worktree (deleted via rm -rf without unregistering) MUST be refused
        _, root2, _ = self._setup_recipe2_fixture()
        shutil.rmtree(root2 / "orchard-impl")
        t1_env2 = t1_env.replace(str(root_dir), str(root2))
        prunable_res = self._run_bash(f"{t1_env2}\n{blocks[7]}")
        self.assertEqual(prunable_res.returncode, 1)
        self.assertEqual([c for c in self._calls() if "store stop" in c], [])
        self.assertTrue(root2.exists())

        # 4. Foreign local core.fsmonitor=/usr/bin/true: prove Trace2 captures /usr/bin/true on direct git status,
        #    then prove guarded cleanup validates all configs BEFORE any git status (0 helper starts, 0 status, 0 stop/remove),
        #    and converges cleanly once core.fsmonitor is unset.
        _, root3, _ = self._setup_recipe2_fixture()
        t1_env3 = t1_env.replace(str(root_dir), str(root3))
        git_env3 = {
            **clean_base_env(self.home, self.workdir / "bin", self.stub_bin),
            "GIT_CONFIG_GLOBAL": str(root3 / "gitconfig"),
            "GIT_CONFIG_SYSTEM": "/dev/null",
            "GIT_CONFIG_NOSYSTEM": "1",
            "GIT_TEMPLATE_DIR": str(root3 / "git-template"),
            "GIT_ALLOW_PROTOCOL": "file",
        }
        subprocess.run(
            ["git", "-C", str(root3 / "orchard-seed"), "config", "--local", "core.fsmonitor", "/usr/bin/true"],
            check=True,
            env=git_env3,
        )
        # Prove GIT_TRACE2_EVENT instrumentation captures child_start /usr/bin/true during direct git status (Red baseline)
        probe_trace = self.root / "trace2-probe.jsonl"
        subprocess.run(
            ["git", "-C", str(root3 / "orchard-review"), "status", "--porcelain", "--untracked-files=all"],
            check=True,
            env={**git_env3, "GIT_TRACE2_EVENT": str(probe_trace)},
            capture_output=True,
        )
        probe_events = [json.loads(line) for line in probe_trace.read_text(encoding="utf-8").splitlines() if line.strip()]
        self.assertTrue(
            any(ev.get("event") == "child_start" and "/usr/bin/true" in ev.get("argv", []) for ev in probe_events),
            "Trace2 failed to observe /usr/bin/true fsmonitor probe",
        )
        # Guarded cleanup MUST refuse BEFORE running git status in either worktree -> 0 helper starts, 0 status, 0 stop/removal
        clean_trace = self.root / "trace2-cleanup.jsonl"
        self.log_file.unlink(missing_ok=True)
        fsm_res = self._run_bash(f"{t1_env3}\n{blocks[7]}", extra_env={"GIT_TRACE2_EVENT": str(clean_trace)})
        self.assertEqual(fsm_res.returncode, 1)
        clean_events = [json.loads(line) for line in clean_trace.read_text(encoding="utf-8").splitlines() if line.strip()]
        self.assertFalse(
            any(ev.get("event") == "child_start" and "/usr/bin/true" in ev.get("argv", []) for ev in clean_events),
            clean_events,
        )
        self.assertFalse(any(ev.get("event") == "cmd_name" and ev.get("name") == "status" for ev in clean_events), clean_events)
        self.assertEqual([c for c in self._calls() if "store stop" in c], [])
        self.assertTrue((root3 / "orchard-impl").is_dir())
        self.assertTrue((root3 / "orchard-review").is_dir())
        # Unsetting foreign core.fsmonitor allows clean cleanup convergence (Green)
        subprocess.run(
            ["git", "-C", str(root3 / "orchard-seed"), "config", "--local", "--unset", "core.fsmonitor"],
            check=True,
            env=git_env3,
        )
        fsm_ok = self._run_bash(f"{t1_env3}\n{blocks[7]}")
        self.assertEqual(fsm_ok.returncode, 0, fsm_ok.stderr)
        self.assertFalse(root3.exists())

    def test_client_config_schemas_faults_c01_and_real_generators(self) -> None:
        self._install_stubs()
        r1_blocks = extract_sh_blocks(RECIPE1_DOC)
        t1 = self._run_bash(r1_blocks[0])
        store_dir = re.search(r"^CAIRN_HOME=(.+)$", t1.stdout, re.M).group(1)
        r1_w = r1_blocks[1].replace("/absolute/path/to/cairn-recipe1.XXXXXXXX", store_dir)
        r1_r = r1_blocks[3].replace("/absolute/path/to/cairn-recipe1.XXXXXXXX", store_dir)
        r2_blocks, root_dir, r2_b1 = self._setup_recipe2_fixture()

        for fault in ("extra_server", "wrong_cmd", "wrong_args", "extra_grant", "dup_grant"):
            self.log_file.unlink(missing_ok=True)
            if fault not in ("extra_grant", "dup_grant"):
                self._run_bash(f"{r1_w}\n{r1_blocks[2]}", extra_env={"CAIRN_STUB_BAD_CONFIG": fault})
            self._run_bash(f"{r1_r}\n{r1_blocks[6]}", extra_env={"CAIRN_STUB_BAD_CONFIG": fault})
            self._run_bash(f"{r2_b1}\n{r2_blocks[2]}\n{r2_blocks[3]}\n{r2_blocks[4]}", extra_env={"CAIRN_STUB_BAD_CONFIG": fault})
            self.assertEqual([c for c in self._calls() if c.startswith(("claude ", "codex ")) or "agents register" in c], [], fault)

        # C01 composition adds cairn_campaign to Codex messaging allowlist: allowed in Recipe 2 (--messaging), rejected in Recipe 1 (memory-only)
        self.log_file.unlink(missing_ok=True)
        self._run_bash(f"{r1_r}\n{r1_blocks[6]}", extra_env={"CAIRN_STUB_BAD_CONFIG": "c01_campaign"})
        self.assertEqual([c for c in self._calls() if c.startswith("codex ")], [])
        self.log_file.unlink(missing_ok=True)
        self._run_bash(f"{r2_b1}\n{r2_blocks[2]}\n{r2_blocks[4]}", extra_env={"CAIRN_STUB_BAD_CONFIG": "c01_campaign"})
        self.assertEqual(sum(1 for c in self._calls() if c.startswith("codex ")), 1)

        # Verify real compiled cairn claude-config / codex-config outputs pass recipe_check_config_file
        real_cli = REPO_ROOT / "bin/cairn"
        if not real_cli.exists() and shutil.which("go"):
            real_cli = self.root / "real-bin/cairn"
            real_cli.parent.mkdir(parents=True)
            subprocess.run(["go", "build", "-o", str(real_cli), "./cmd/cairn"], cwd=REPO_ROOT, check=True, capture_output=True)
        if real_cli.exists():
            real_real = str(real_cli.resolve())
            sock = str(root_dir / "cairn-home/api.sock")
            tok = str(root_dir / "cairn-home/event-profiles/practice.token")
            out_dir = self.root / "real-cfg"
            out_dir.mkdir()
            checks = [
                ("json", out_dir / "r1-claude.json", "practice:orchard", "0", "orchard-practice", "claude-write",
                 [str(real_cli), "claude-config", "--socket", sock, "--token-file", tok, "--repo", "practice:orchard", "--task", "orchard-practice", "--run", "claude-write", "--client-harness", "claude", "--tool-profile", "compact/2"]),
                ("toml", out_dir / "r1-codex.toml", "practice:orchard", "0", "", "",
                 [str(real_cli), "codex-config", "--socket", sock, "--token-file", tok, "--repo", "practice:orchard", "--codex-thread", "--client-harness", "codex", "--tool-profile", "compact/2"]),
                ("json", out_dir / "r2-claude.json", "practice:orchard-review", "1", "orchard-review", "claude-impl",
                 [str(real_cli), "claude-config", "--socket", sock, "--token-file", tok, "--repo", "practice:orchard-review", "--task", "orchard-review", "--run", "claude-impl", "--client-harness", "claude", "--tool-profile", "compact/2", "--messaging"]),
                ("toml", out_dir / "r2-codex.toml", "practice:orchard-review", "1", "", "",
                 [str(real_cli), "codex-config", "--socket", sock, "--token-file", tok, "--repo", "practice:orchard-review", "--codex-thread", "--client-harness", "codex", "--tool-profile", "compact/2", "--messaging"]),
            ]
            for mode, path, repo, msg, task, run, cmd in checks:
                res = subprocess.run(cmd, cwd=self.workdir, env=clean_base_env(self.home, self.workdir / "bin", self.stub_bin), capture_output=True, text=True, check=True)
                path.write_text(res.stdout, encoding="utf-8")
                chk = self._run_bash(
                    f'source "$PWD/examples/recipes/recipe-guards.sh" && recipe_check_config_file {mode} {str(path)!r} {sock!r} {tok!r} {repo!r} {real_real!r} {msg!r} {task!r} {run!r}'
                )
                self.assertEqual(chk.returncode, 0, f"{path.name}: {chk.stderr}")

    def test_02_script_validators_kill_every_single_line_mutant(self) -> None:
        script_text = SCRIPT_02.read_text(encoding="utf-8")
        m_fn = re.search(
            r"(check_seeded_defect_log\(\) \{.*?\n\})\s*\n(check_positive_pass_log\(\) \{.*?\n\})\s*\n(expect_reject\(\) \{.*?\n\})",
            script_text,
            re.S,
        )
        self.assertIsNotNone(m_fn)
        fn_block = "\n\n".join(m_fn.groups())
        m_adv = re.search(
            r"(# Adversarial negative controls for reviewer log validators.*?)\nrc_r1=0",
            script_text,
            re.S,
        )
        self.assertIsNotNone(m_adv)
        adv_block = m_adv.group(1)

        demo_dir = self.root / "adv-demo"
        demo_dir.mkdir()
        baseline = self._run_bash(f"set -euo pipefail\ndemo={str(demo_dir)!r}\n{fn_block}\n{adv_block}\n")
        self.assertEqual(baseline.returncode, 0, baseline.stderr)

        mutant_targets = [
            ("defect rc check", '    [[ "$rc" -eq 1 ]] || return 1\n'),
            ("defect count check", "    grep -qE '^Ran 1 test ' \"$log\" || return 1\n"),
            ("defect failures check", "    grep -qE '^FAILED \\(failures=1\\)$' \"$log\" || return 1\n"),
            ("defect test name check", "    grep -qE '^FAIL: test_utc_z_format ' \"$log\" || return 1\n"),
            (
                "defect exact assertion check",
                "    grep -qF \"AssertionError: '2026-12-13T17:00:00+02:00' != '2026-12-13T15:00:00Z'\" \"$log\" || return 1\n",
            ),
            ("pass rc check", '    [[ "$rc" -eq 0 ]] || return 1\n'),
            ("pass test name check", "    grep -qE '^test_utc_z_format .* \\.\\.\\. ok$' \"$log\" || return 1\n"),
            ("pass zero count check", "    grep -qE '^Ran 1 test ' \"$log\" || return 1\n"),
            ("pass OK tail check", "    grep -q '^OK$' \"$log\" || return 1\n"),
        ]
        # Verify each check line appears in its respective validator; delete one at a time cleanly.
        defect_fn, pass_fn, expect_fn = m_fn.groups()
        for label, line in mutant_targets:
            if label.startswith("defect"):
                self.assertIn(line, defect_fn, label)
                mutated = "\n\n".join([defect_fn.replace(line, "", 1), pass_fn, expect_fn])
            else:
                self.assertIn(line, pass_fn, label)
                mutated = "\n\n".join([defect_fn, pass_fn.replace(line, "", 1), expect_fn])
            res = self._run_bash(f"set -euo pipefail\ndemo={str(demo_dir)!r}\n{mutated}\n{adv_block}\n")
            self.assertNotEqual(res.returncode, 0, f"Mutant survived when removing {label}")
            self.assertIn("Adversarial control failed", res.stderr)


if __name__ == "__main__":
    unittest.main()
