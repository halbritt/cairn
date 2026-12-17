"""Pure configuration, state-file, and session-options helpers for Go coordination installers and fixtures."""
from contextlib import contextmanager
import errno
import fcntl
import hashlib
import json
import math
import os
from pathlib import Path
import re
import stat
import tempfile
import time

SESSION_INBOX_OPTIONS_SCHEMA = "cairn.session-inbox-options/1"
COMPACT_INBOX_HARNESSES = ("codex", "claude", "agy", "opencode", "hermes")
NATIVE_ID_BYTES = 256
HOOK_LOCK_WAIT_SECONDS = 5.0
WAKE_CLOSING = ("Do not register again, claim another session's inbox, "
                "or launch a replacement conversation.")


class CoordinationError(RuntimeError):
    def __init__(self, code, message):
        self.code = code
        self.message = message
        super().__init__(f"{code}: {message}")


def valid_native_session_id(value):
    return (isinstance(value, str) and bool(value.strip())
            and not any(ord(char) < 32 or 0xD800 <= ord(char) <= 0xDFFF for char in value)
            and len(value.encode("utf-8")) <= NATIVE_ID_BYTES)


def process_reference(pid, proc="/proc"):
    raw = Path(f"{proc}/{pid}/stat").read_text()
    fields = raw.rsplit(")", 1)[1].split()
    resolved_pid = int(pid) if isinstance(pid, int) or (isinstance(pid, str) and pid.isdigit()) else pid
    return dict(pid=resolved_pid, start=int(fields[19]), state=fields[0],
                parent=int(fields[1]), boot=Path(f"{proc}/sys/kernel/random/boot_id").read_text().strip())


def wake_message(wake, closing=WAKE_CLOSING):
    return ("This is a new live turn from the configured Cairn automatic inbox wakeup. "
            "A previous /exit in resumed conversation history does not close this running turn. "
            f"Current agent {wake['session']['agent_id']}, "
            f"execution {wake['session']['execution_id']}. "
            f"Wake delivery {wake['delivery_id']}. "
            "Within the owner's existing authorization, handle the native inbox context supplied for this conversation, "
            "explicitly complete/acknowledge it, and send any requested response using that context. "
            "If no matching native context was supplied, report that and stop. "
            "If this notice arrives inside an already-active owner task, continue that task and "
            "ignore this notice; a fresh copy will arrive once the conversation is idle. "
            + closing)


def write_state(path, state):
    path = Path(path)
    path.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
    with tempfile.NamedTemporaryFile(mode="w", encoding="utf-8", dir=path.parent, delete=False) as file:
        pending = Path(file.name)
        try:
            os.fchmod(file.fileno(), 0o600)
            json.dump(state, file, ensure_ascii=False)
            file.write("\n")
            file.flush()
            os.fsync(file.fileno())
            file.close()
            pending.replace(path)
            directory = os.open(path.parent, os.O_RDONLY | os.O_DIRECTORY)
            try:
                os.fsync(directory)
            finally:
                os.close(directory)
        finally:
            pending.unlink(missing_ok=True)


def state_path(config, native):
    key = hashlib.sha256((config["binding"] + "\0" + native).encode()).hexdigest()
    return Path(config["state_dir"]) / (key + ".json")


def session_options_path(config, native):
    key = hashlib.sha256((config["binding"] + "\0" + native).encode()).hexdigest()
    return Path(config["state_dir"]) / "session-options" / (key + ".json")


def intent_path(state_dir, attempt_id):
    return Path(state_dir) / "intents" / (attempt_id + ".json")


@contextmanager
def session_lock(path, *, wait_seconds=HOOK_LOCK_WAIT_SECONDS):
    path = Path(path)
    path.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
    lock_path = path.with_suffix(path.suffix + ".lock")
    fd = os.open(str(lock_path), os.O_CREAT | os.O_RDWR | os.O_NOFOLLOW, 0o600)
    deadline = time.monotonic() + wait_seconds
    try:
        while True:
            try:
                fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
                break
            except BlockingIOError as exc:
                if time.monotonic() >= deadline:
                    raise CoordinationError("LOCK_TIMEOUT", "session state lock busy") from exc
                time.sleep(0.02)
        yield
    finally:
        try:
            fcntl.flock(fd, fcntl.LOCK_UN)
        finally:
            os.close(fd)


def _unique_json_object(pairs):
    out = {}
    for key, val in pairs:
        if key in out:
            raise ValueError("duplicate session inbox options key")
        out[key] = val
    return out


def _finite_timestamp(value):
    if type(value) not in (int, float):
        return False
    try:
        return math.isfinite(value)
    except OverflowError:
        return False


def read_session_inbox_options(config, native):
    if not valid_native_session_id(native):
        return None
    path = session_options_path(config, native)
    if path.parent.is_symlink():
        raise CoordinationError("INVALID_HOST", "session inbox options must be owner-only")
    try:
        fd = os.open(str(path), os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    except FileNotFoundError:
        return None
    except OSError as exc:
        if exc.errno == errno.ELOOP:
            raise CoordinationError("INVALID_HOST", "session inbox options must be owner-only") from exc
        raise
    with os.fdopen(fd, "rb") as handle:
        info = os.fstat(handle.fileno())
        if not stat.S_ISREG(info.st_mode) or info.st_uid != os.getuid() or info.st_mode & 0o077:
            raise CoordinationError("INVALID_HOST", "session inbox options must be owner-only")
        raw = handle.read(65537)
    if len(raw) > 65536:
        raise CoordinationError("INVALID_HOST", "session inbox options exceed limit")
    entry = json.loads(raw.decode("utf-8"), object_pairs_hook=_unique_json_object)
    allowed = {"schema", "binding", "native_session_id", "compact_inbox_version",
               "notice_batch_version", "notice_digest_version", "notice_digest_window_seconds",
               "notice_auto_settle_version", "updated_at"}
    if (not isinstance(entry, dict) or entry.get("schema") != SESSION_INBOX_OPTIONS_SCHEMA
            or entry.get("binding") != config.get("binding")
            or entry.get("native_session_id") != native or set(entry) - allowed):
        raise CoordinationError("INVALID_HOST", "session inbox options are malformed")
    if "updated_at" in entry and not _finite_timestamp(entry["updated_at"]):
        raise CoordinationError("INVALID_HOST", "session inbox options timestamp is invalid")
    capable = config.get("harness") in COMPACT_INBOX_HARNESSES and bool(config.get("native_delivery"))
    has_compact = "compact_inbox_version" in entry
    has_auto_settle = "notice_auto_settle_version" in entry
    if not has_compact and not has_auto_settle:
        if not capable:
            raise CoordinationError("INVALID_CONFIG", "compact_inbox_version 1 requires supported native delivery")
        raise CoordinationError("INVALID_HOST", "session inbox options are malformed")
    if has_compact and (not capable or type(entry["compact_inbox_version"]) is not int or entry["compact_inbox_version"] != 1):
        raise CoordinationError("INVALID_CONFIG", "compact_inbox_version 1 requires supported native delivery")
    if "notice_batch_version" in entry and (type(entry["notice_batch_version"]) is not int or entry["notice_batch_version"] != 1 or not has_compact):
        raise CoordinationError("INVALID_CONFIG", "notice_batch_version 1 requires compact native delivery")
    has_digest = "notice_digest_version" in entry
    if has_digest and (type(entry["notice_digest_version"]) is not int or entry["notice_digest_version"] != 1 or not has_compact):
        raise CoordinationError("INVALID_CONFIG", "notice_digest_version 1 requires compact native delivery")
    if "notice_batch_version" in entry and has_digest:
        raise CoordinationError("INVALID_CONFIG", "notice_batch_version and notice_digest_version are mutually exclusive")
    if "notice_digest_window_seconds" in entry and (not has_digest or type(entry["notice_digest_window_seconds"]) is not int or not (1 <= entry["notice_digest_window_seconds"] <= 3600)):
        raise CoordinationError("INVALID_CONFIG", "notice_digest_window_seconds requires integer 1..3600 with notice_digest_version 1")
    if has_auto_settle and (not bool(config.get("native_delivery")) or type(entry["notice_auto_settle_version"]) is not int or entry["notice_auto_settle_version"] != 1):
        raise CoordinationError("INVALID_CONFIG", "notice_auto_settle_version 1 requires native_delivery")
    return entry


def effective_session_inbox_options(config, native):
    capable = config.get("harness") in COMPACT_INBOX_HARNESSES and bool(config.get("native_delivery"))
    compact = capable and config.get("compact_inbox_version") == 1
    batch = compact and config.get("notice_batch_version") == 1
    override = read_session_inbox_options(config, native)
    if override is not None:
        compact = compact or (capable and type(override.get("compact_inbox_version")) is int and override["compact_inbox_version"] == 1)
        if compact:
            if type(override.get("notice_batch_version")) is int and override["notice_batch_version"] == 1:
                batch = True
            elif type(override.get("notice_digest_version")) is int and override["notice_digest_version"] == 1:
                batch = False
    return compact, batch


def auto_settle_action_none_enabled(config, native):
    if not bool(config.get("native_delivery")):
        return False
    enabled = type(config.get("notice_auto_settle_version")) is int and config["notice_auto_settle_version"] == 1
    if not isinstance(native, str):
        return enabled
    override = read_session_inbox_options(config, native)
    if override is not None and type(override.get("notice_auto_settle_version")) is int and override["notice_auto_settle_version"] == 1:
        enabled = True
    return enabled


def notice_digest_window_seconds(config, native):
    capable = config.get("harness") in COMPACT_INBOX_HARNESSES and bool(config.get("native_delivery"))
    if not capable:
        return 0
    compact = type(config.get("compact_inbox_version")) is int and config["compact_inbox_version"] == 1
    digest = compact and type(config.get("notice_digest_version")) is int and config["notice_digest_version"] == 1
    window = 300
    cfg_win = config.get("notice_digest_window_seconds")
    if digest and type(cfg_win) is int and 1 <= cfg_win <= 3600:
        window = cfg_win
    if isinstance(native, str):
        override = read_session_inbox_options(config, native)
        if override is not None:
            compact = compact or (type(override.get("compact_inbox_version")) is int and override["compact_inbox_version"] == 1)
            if compact and type(override.get("notice_digest_version")) is int and override["compact_digest_version" if False else "notice_digest_version"] == 1:
                digest = True
                ov_win = override.get("notice_digest_window_seconds")
                if type(ov_win) is int and 1 <= ov_win <= 3600:
                    window = ov_win
            elif compact and type(override.get("notice_batch_version")) is int and override["notice_batch_version"] == 1:
                digest = False
    return window if digest else 0


def resolve_session_target(config, native_session_id=None, agent_id=None):
    if native_session_id is not None:
        if not valid_native_session_id(native_session_id):
            raise CoordinationError("INVALID_REQUEST", "invalid native session ID")
        return native_session_id
    if not isinstance(agent_id, str) or not re.fullmatch("[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}", agent_id):
        raise CoordinationError("INVALID_REQUEST", "invalid Cairn agent ID")
    state_dir = Path(config["state_dir"])
    matches = []
    entries = sorted(entry.name for entry in os.scandir(state_dir) if entry.name.endswith(".json")) if state_dir.is_dir() else []
    for name in entries:
        candidate = state_dir / name
        if candidate.is_symlink():
            continue
        try:
            info = candidate.stat()
            if info.st_uid != os.getuid() or info.st_mode & 0o077:
                continue
            record = json.loads(candidate.read_text())
        except (OSError, ValueError):
            continue
        if not isinstance(record, dict) or record.get("retired") or record.get("ending"):
            continue
        agent = record.get("agent")
        if not isinstance(agent, dict) or agent.get("agent_id") != agent_id:
            continue
        native = agent.get("native_session_id")
        if valid_native_session_id(native) and state_path(config, native).resolve() == candidate.resolve():
            matches.append(native)
    if not matches:
        raise CoordinationError("NOT_FOUND", "no active native session found for agent_id on this binding")
    if len(matches) > 1:
        raise CoordinationError("CONFLICT", "multiple active native sessions match agent_id; pass --native-session-id")
    return matches[0]


def configure_session_inbox(config, *, native_session_id=None, agent_id=None,
                            compact_inbox=False, notice_batch=False,
                            notice_digest=False, digest_window_seconds=None,
                            auto_settle_action_none=False, clear=False):
    if compact_inbox and (config.get("harness") not in COMPACT_INBOX_HARNESSES or not config.get("native_delivery")):
        raise CoordinationError("INVALID_CONFIG", "compact_inbox_version 1 requires supported native delivery")
    if notice_batch and not compact_inbox:
        raise CoordinationError("INVALID_CONFIG", "notice_batch_version 1 requires compact native delivery")
    if notice_digest and not compact_inbox:
        raise CoordinationError("INVALID_CONFIG", "notice_digest_version 1 requires compact native delivery")
    if notice_batch and notice_digest:
        raise CoordinationError("INVALID_CONFIG", "notice_batch_version and notice_digest_version are mutually exclusive")
    if digest_window_seconds is not None and (not notice_digest or type(digest_window_seconds) is not int or not (1 <= digest_window_seconds <= 3600)):
        raise CoordinationError("INVALID_CONFIG", "notice_digest_window_seconds requires integer 1..3600 with notice_digest_version 1")
    if auto_settle_action_none and not config.get("native_delivery"):
        raise CoordinationError("INVALID_CONFIG", "notice_auto_settle_version 1 requires native_delivery")
    native = resolve_session_target(config, native_session_id=native_session_id, agent_id=agent_id)
    s_path = state_path(config, native)
    opt_path = session_options_path(config, native)
    with session_lock(s_path, wait_seconds=HOOK_LOCK_WAIT_SECONDS):
        if opt_path.parent.is_symlink() or opt_path.is_symlink():
            raise CoordinationError("INVALID_HOST", "session inbox options must be owner-only")
        if clear:
            opt_path.unlink(missing_ok=True)
            status = "cleared"
        else:
            record = dict(schema=SESSION_INBOX_OPTIONS_SCHEMA, binding=config["binding"],
                          native_session_id=native, updated_at=time.time())
            if compact_inbox:
                record["compact_inbox_version"] = 1
            if notice_batch:
                record["notice_batch_version"] = 1
            if notice_digest:
                record["notice_digest_version"] = 1
                if digest_window_seconds is not None:
                    record["notice_digest_window_seconds"] = digest_window_seconds
            if auto_settle_action_none:
                record["notice_auto_settle_version"] = 1
            write_state(opt_path, record)
            status = "configured"
        compact, batch = effective_session_inbox_options(config, native)
        digest_win = notice_digest_window_seconds(config, native)
        auto_settle = auto_settle_action_none_enabled(config, native)
    return dict(schema=SESSION_INBOX_OPTIONS_SCHEMA, status=status, binding=config["binding"],
                native_session_id=native, options_path=str(opt_path),
                compact_inbox_version=1 if compact else None,
                notice_batch_version=1 if batch else None,
                notice_digest_version=1 if digest_win > 0 else None,
                notice_digest_window_seconds=digest_win if digest_win > 0 else None,
                notice_auto_settle_version=1 if auto_settle else None)


def validate_config(config):
    for key in ("cairn", "socket", "token_file", "state_dir"):
        if not isinstance(config.get(key), str) or not Path(config[key]).is_absolute():
            raise CoordinationError("INVALID_CONFIG", f"absolute {key} required")
    if config.get("harness") not in ("codex", "claude", "agy", "opencode", "hermes") or not config.get("repo") or not config.get("binding"):
        raise CoordinationError("INVALID_CONFIG", "harness, collection and binding required")
    if "opencode_cancel_enabled" in config and (config["harness"] != "opencode" or type(config["opencode_cancel_enabled"]) is not bool):
        raise CoordinationError("INVALID_CONFIG", "opencode_cancel_enabled requires an OpenCode boolean")
    if "remind_unacknowledged_turn_end" in config and type(config["remind_unacknowledged_turn_end"]) is not bool:
        raise CoordinationError("INVALID_CONFIG", "remind_unacknowledged_turn_end requires a boolean")
    if "display_only_cues" in config and type(config["display_only_cues"]) is not bool:
        raise CoordinationError("INVALID_CONFIG", "display_only_cues requires a boolean")
    if "compact_inbox_version" in config and (type(config["compact_inbox_version"]) is not int or config["compact_inbox_version"] != 1 or config["harness"] not in COMPACT_INBOX_HARNESSES or not config.get("native_delivery")):
        raise CoordinationError("INVALID_CONFIG", "compact_inbox_version 1 requires supported native delivery")
    if "notice_batch_version" in config and (type(config["notice_batch_version"]) is not int or config["notice_batch_version"] != 1 or config.get("compact_inbox_version") != 1 or config["harness"] not in COMPACT_INBOX_HARNESSES or not config.get("native_delivery")):
        raise CoordinationError("INVALID_CONFIG", "notice_batch_version 1 requires compact native delivery")
    if "notice_digest_version" in config and (type(config["notice_digest_version"]) is not int or config["notice_digest_version"] != 1 or config.get("compact_inbox_version") != 1 or config["harness"] not in COMPACT_INBOX_HARNESSES or not config.get("native_delivery")):
        raise CoordinationError("INVALID_CONFIG", "notice_digest_version 1 requires compact native delivery")
    if config.get("notice_batch_version") == 1 and config.get("notice_digest_version") == 1:
        raise CoordinationError("INVALID_CONFIG", "notice_batch_version and notice_digest_version are mutually exclusive")
    if "notice_digest_window_seconds" in config and (config.get("notice_digest_version") != 1 or type(config["notice_digest_window_seconds"]) is not int or not (1 <= config["notice_digest_window_seconds"] <= 3600)):
        raise CoordinationError("INVALID_CONFIG", "notice_digest_window_seconds requires integer 1..3600 with notice_digest_version 1")
    if "notice_auto_settle_version" in config and (type(config["notice_auto_settle_version"]) is not int or config["notice_auto_settle_version"] != 1 or not config.get("native_delivery")):
        raise CoordinationError("INVALID_CONFIG", "notice_auto_settle_version 1 requires native_delivery")
    binding = config["binding"]
    if config.get("idle_wakeup") is not None:
        bridge_only = config["harness"] in ("opencode", "hermes") and config["idle_wakeup"] is True
        if not config.get("native_delivery") or not (bridge_only or (isinstance(config["idle_wakeup"], str) and Path(config["idle_wakeup"]).is_absolute())):
            raise CoordinationError("INVALID_CONFIG", "idle_wakeup requires an absolute Herdr executable and native_delivery (true selects the OpenCode or Hermes native bridge)")
    if "claude_channel_sessions" in config:
        sessions = config["claude_channel_sessions"]
        directory = config.get("claude_channel_dir")
        if not isinstance(directory, str) or not Path(directory).is_absolute():
            raise CoordinationError("INVALID_CONFIG", "claude_channel_sessions requires an absolute claude_channel_dir")
        if config["harness"] != "claude" or not isinstance(sessions, list) or any(not valid_native_session_id(native) for native in sessions):
            raise CoordinationError("INVALID_CONFIG", "claude_channel_sessions requires a Claude list of bounded native session IDs")
        if len(sessions) != len(set(sessions)):
            raise CoordinationError("INVALID_CONFIG", "claude_channel_sessions must not contain duplicate native session IDs")
    if "claude_channel_server" in config:
        server = config["claude_channel_server"]
        if config["harness"] != "claude" or not isinstance(server, str) or not server or len(server) > 128 or any(c in server for c in ",:") or any(ord(c) <= 32 for c in server):
            raise CoordinationError("INVALID_CONFIG", "claude_channel_server requires a bounded Claude MCP server name")
    if not isinstance(binding, str) or len(binding) > 128 or binding in (".", "..") or any(c not in "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_.-" for c in binding):
        raise CoordinationError("INVALID_CONFIG", "invalid binding name")
    return config


def load_config(path):
    return validate_config(json.loads(Path(path).read_text()))


def stage_bound_go_lifecycle(stager, lifecycle_binary, install_root, mem, coord):
    import importlib.util
    import uuid
    scripts_dir = Path(__file__).resolve().parent
    compat_spec = importlib.util.spec_from_file_location("stage_lifecycle_compatibility", scripts_dir / "stage_lifecycle_compatibility.py")
    compat = importlib.util.module_from_spec(compat_spec)
    compat_spec.loader.exec_module(compat)
    hooks_spec = importlib.util.spec_from_file_location("stage_lifecycle_hooks", scripts_dir / "stage_lifecycle_hooks.py")
    hooks = importlib.util.module_from_spec(hooks_spec)
    hooks_spec.loader.exec_module(hooks)

    install_root = Path(install_root).resolve()
    install_root.mkdir(parents=True, exist_ok=True, mode=0o700)
    os.chmod(install_root, 0o700)
    inputs_dir = install_root.parent / (install_root.name + "-inputs")
    inputs_dir.mkdir(parents=True, exist_ok=True, mode=0o700)
    os.chmod(inputs_dir, 0o700)

    def pinned(path):
        path = Path(path).resolve()
        return dict(path=str(path), sha256=hashlib.sha256(path.read_bytes()).hexdigest())

    gen_id = str(uuid.uuid4())
    binding_target = str(install_root / "generations" / ("selection-" + gen_id) / "binding.json")
    mem_cfg = dict(mem, inbox_recall_binding=binding_target)
    coord_cfg = dict(coord, inbox_recall_binding=binding_target)
    mem_in = inputs_dir / "memory.json"
    coord_in = inputs_dir / "coordination.json"
    bin_in = inputs_dir / "cairn-lifecycle"
    import shutil
    shutil.copyfile(lifecycle_binary, bin_in)
    os.chmod(bin_in, 0o700)
    write_state(mem_in, mem_cfg)
    write_state(coord_in, coord_cfg)
    plan = dict(
        id=gen_id, receipt_schema=compat.GO_ONLY_SCHEMA, enabled=True,
        source_revision="disposable-fixture", binary=pinned(bin_in),
        memory_config=pinned(mem_in), coordination_configs=[pinned(coord_in)], shell="/bin/sh",
    )
    staged = compat.stage(str(Path(stager).resolve()), install_root, plan)
    gen_path = Path(staged["path"]).parent
    selection = json.loads((gen_path / "selection.json").read_text())
    receipt = json.loads((gen_path / "receipt.json").read_text())
    image = receipt["binary"]["path"]
    return dict(
        coord_launcher=hooks.checked_go_launcher(str(Path(stager).resolve()), image, "coordination", selection["anchors"]["coordination:1:15"]["vector"])[0],
        memory_launcher=hooks.checked_go_launcher(str(Path(stager).resolve()), image, "memory", selection["anchors"]["memory:0:13"]["vector"])[0],
        capture_launcher=hooks.checked_go_launcher(str(Path(stager).resolve()), image, "memory", selection["anchors"]["memory:0:150"]["vector"])[0],
        coord_config=Path(receipt["coordination_configs"][0]["path"]),
        memory_config=Path(receipt["memory_config"]["path"]),
        coord=coord_cfg,
        memory=mem_cfg,
        selection=staged,
    )


def stage_unbound_go_memory(stager, lifecycle_binary, install_root, mem, coord=None, coordination_launchers=False):
    import importlib.util
    import shutil
    import uuid
    scripts_dir = Path(__file__).resolve().parent
    compat_spec = importlib.util.spec_from_file_location("stage_lifecycle_compatibility", scripts_dir / "stage_lifecycle_compatibility.py")
    compat = importlib.util.module_from_spec(compat_spec)
    compat_spec.loader.exec_module(compat)
    hooks_spec = importlib.util.spec_from_file_location("stage_lifecycle_hooks", scripts_dir / "stage_lifecycle_hooks.py")
    hooks = importlib.util.module_from_spec(hooks_spec)
    hooks_spec.loader.exec_module(hooks)

    install_root = Path(install_root).resolve()
    install_root.mkdir(parents=True, exist_ok=True, mode=0o700)
    os.chmod(install_root, 0o700)
    inputs_dir = install_root.parent / (install_root.name + "-inputs")
    inputs_dir.mkdir(parents=True, exist_ok=True, mode=0o700)
    os.chmod(inputs_dir, 0o700)

    def pinned(path):
        path = Path(path).resolve()
        return dict(path=str(path), sha256=hashlib.sha256(path.read_bytes()).hexdigest())

    mem_cfg = dict(mem)
    mem_cfg.pop("inbox_recall_binding", None)
    coord_cfg = dict(coord) if coord is not None else dict(
        cairn=mem_cfg["cairn"], socket=mem_cfg["socket"], token_file=mem_cfg["token_file"],
        repo=mem_cfg["repo"], harness=mem_cfg["harness"], binding=mem_cfg["harness"] + "-unbound",
        state_dir=str(inputs_dir / "coord-state"), native_delivery=False,
    )
    coord_cfg.pop("inbox_recall_binding", None)
    mem_in = inputs_dir / "memory.json"
    coord_in = inputs_dir / "coordination.json"
    bin_in = inputs_dir / "cairn-lifecycle"
    shutil.copyfile(lifecycle_binary, bin_in)
    os.chmod(bin_in, 0o700)
    write_state(mem_in, mem_cfg)
    write_state(coord_in, coord_cfg)
    gen_id = str(uuid.uuid4())
    plan = dict(
        id=gen_id, receipt_schema=compat.GO_ONLY_SCHEMA, enabled=False, profile_mode="unbound",
        source_revision="unbound-go-memory", binary=pinned(bin_in),
        memory_config=pinned(mem_in), coordination_configs=[pinned(coord_in)], shell="/bin/sh",
    )
    staged = compat.stage(str(Path(stager).resolve()), install_root, plan)
    gen_path = Path(staged["path"]).parent
    selection = json.loads((gen_path / "selection.json").read_text())
    receipt = json.loads((gen_path / "receipt.json").read_text())
    image = receipt["binary"]["path"]
    result = dict(
        selection=staged,
        memory_launcher=hooks.checked_go_launcher(str(Path(stager).resolve()), image, "memory", selection["anchors"]["memory:0:13"]["vector"])[0],
        capture_launcher=hooks.checked_go_launcher(str(Path(stager).resolve()), image, "memory-capture", selection["anchors"]["memory:0:150"]["vector"])[0],
        memory_config=Path(receipt["memory_config"]["path"]),
    )
    if coordination_launchers:
        result.update(
            coord_launchers={timeout: hooks.checked_go_launcher(str(Path(stager).resolve()), image, "coordination", selection["anchors"]["coordination:1:%d" % timeout]["vector"])[0]
                             for timeout in (2, 15)},
            coord_config=Path(receipt["coordination_configs"][0]["path"]),
        )
    return result


# Events each harness package declares to `cairn-lifecycle hook`, by role:
# coordination rows name the native event and its timeout, memory rows name
# the lifecycle event the adapter sends and its checked 13-second recall frame.
# No row saves notes: capture for these harnesses is not part of this change.
HARNESS_HOOK_ROWS = {
    "muse": dict(
        coordination={"SessionStart": 15, "UserPromptSubmit": 15, "Stop": 15, "SessionEnd": 2},
        memory={"SessionStart": 13, "UserPromptSubmit": 13}),
    "agy": dict(
        coordination={"PreInvocation": 15, "Stop": 15},
        memory={"SessionStart": 13, "UserPromptSubmit": 13}),
}


def stage_harness_hook_selection(stager, lifecycle_binary, install_root, mem, coord):
    """Stage one unbound checked generation and return the hook selection
    (cairn.harness-hook-selection/1) that `cairn-lifecycle hook` reads.

    Every row is a receipt-checked launcher: recall uses the memory entry and
    inbox handling the coordination entry, each verifying the pinned image,
    configuration and launcher."""
    harness = mem["harness"]
    if harness not in HARNESS_HOOK_ROWS or coord.get("harness") != harness:
        raise ValueError("unsupported harness hook selection")
    if mem.get("inbox_recall_binding") or coord.get("inbox_recall_binding"):
        raise ValueError("harness hook selections are unbound")
    staged = stage_unbound_go_memory(stager, lifecycle_binary, install_root, mem, coord, coordination_launchers=True)
    rows = []
    for event, timeout in HARNESS_HOOK_ROWS[harness]["coordination"].items():
        argv = [staged["coord_launchers"][timeout], "hook", "--config", str(staged["coord_config"])]
        if harness == "agy":
            argv += ["--event", event]
        rows.append(dict(role="coordination", event=event, argv=argv, timeout=timeout))
    for event, timeout in HARNESS_HOOK_ROWS[harness]["memory"].items():
        rows.append(dict(role="memory", event=event, argv=[staged["memory_launcher"]], timeout=timeout))
    return dict(schema="cairn.harness-hook-selection/1", harness=harness, hooks=rows)
