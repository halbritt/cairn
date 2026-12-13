#!/usr/bin/env bash
# Reusable fail-closed fixture, config, Git, and session guards sourced by
# docs/guides/recipes manual terminal blocks.

recipe_resolve_cairn_bin() {
  local cli="" cli_real=""
  cli="$(command -v cairn 2>/dev/null)" || return 1
  [[ -n "$cli" && -x "$cli" ]] || return 1
  cli_real="$(realpath -e "$cli" 2>/dev/null)" || return 1
  [[ -n "$cli_real" && -x "$cli_real" ]] || return 1
  printf '%s\n' "$cli_real"
}

recipe_check_config_file() {
  local mode="$1" cfg="$2" sock="$3" tok="$4" repo="$5" cli_real="$6"
  local messaging="$7" task="$8" run="$9"
  [[ -n "$cfg" && -f "$cfg" && ! -L "$cfg" ]] || return 1
  python3 -B - "$mode" "$cfg" "$sock" "$tok" "$repo" "$cli_real" "$messaging" "$task" "$run" <<'PY'
import json, os, sys, tomllib

mode, path, sock, tok, repo, cli_real, messaging_str, task, run = sys.argv[1:]
messaging = messaging_str == "1"
base_tools = [
    "cairn_search", "cairn_pull", "cairn_pull_evidence", "cairn_remember",
    "cairn_prepare_note", "cairn_edit", "cairn_history",
    "cairn_assessments", "cairn_assess", "cairn_client_info",
]
msg_tools = [
    "cairn_agents", "cairn_send", "cairn_inbox", "cairn_ack",
    "cairn_complete", "cairn_renew", "cairn_event_status",
]

with open(path, "rb") as fh:
    doc = json.load(fh) if mode == "json" else tomllib.load(fh)

if not isinstance(doc, dict):
    sys.exit(1)

if mode == "json":
    if set(doc.keys()) != {"mcpServers"} or not isinstance(doc["mcpServers"], dict):
        sys.exit(1)
    if set(doc["mcpServers"].keys()) != {"cairn"} or not isinstance(doc["mcpServers"]["cairn"], dict):
        sys.exit(1)
    srv = doc["mcpServers"]["cairn"]
    if set(srv.keys()) != {"type", "command", "args"} or srv.get("type") != "stdio":
        sys.exit(1)
else:
    if set(doc.keys()) != {"mcp_servers"} or not isinstance(doc["mcp_servers"], dict):
        sys.exit(1)
    if set(doc["mcp_servers"].keys()) != {"cairn"} or not isinstance(doc["mcp_servers"]["cairn"], dict):
        sys.exit(1)
    srv = doc["mcp_servers"]["cairn"]
    if set(srv.keys()) != {"command", "args", "enabled_tools", "required", "startup_timeout_sec"}:
        sys.exit(1)
    if srv.get("required") is not False:
        sys.exit(1)
    timeout = srv.get("startup_timeout_sec")
    if type(timeout) is not int or timeout != 15:
        sys.exit(1)
    tools = srv.get("enabled_tools")
    if not isinstance(tools, list) or len(tools) != len(set(tools)):
        sys.exit(1)
    if messaging:
        allowed_a = base_tools + msg_tools
        allowed_b = allowed_a + ["cairn_campaign"]
        if set(tools) not in (set(allowed_a), set(allowed_b)) or len(tools) != len(set(tools)):
            sys.exit(1)
    else:
        if tools != base_tools:
            sys.exit(1)

cmd = srv.get("command")
if not isinstance(cmd, str) or not os.path.isabs(cmd) or os.path.realpath(cmd) != cli_real:
    sys.exit(1)

expected_args = [
    "mcp", "--socket", sock, "--token-file", tok, "--repo", repo,
    *(["--codex-thread"] if mode == "toml" else ["--task", task, "--run", run]),
    "--tokens", "16000", "--search-view", "compact/1", "--tool-profile", "compact/2",
    *(["--messaging"] if messaging else []),
    "--client-harness", "claude" if mode == "json" else "codex",
]
if srv.get("args") != expected_args:
    sys.exit(1)
PY
}

recipe_write_config() {
  local dest_dir="$1" dest_name="$2" mode="$3" sock="$4" tok="$5" repo="$6"
  local messaging="$7" task="$8" run="$9" out_var="${10}"
  shift 10
  local dest="$dest_dir/$dest_name" tmp="" digest="" cli_real=""
  cli_real="$(recipe_resolve_cairn_bin)" || return 1
  [[ -n "$dest_dir" && -d "$dest_dir" && ! -L "$dest_dir" ]] || return 1
  [[ "$(realpath -e "$dest_dir")" == "$dest_dir" ]] || return 1
  [[ ! -e "$dest" || ( -f "$dest" && ! -L "$dest" ) ]] || return 1
  tmp="$(mktemp "$dest_dir/.tmp.${dest_name}.XXXXXXXX")" || return 1
  if "$@" > "$tmp" &&
     recipe_check_config_file "$mode" "$tmp" "$sock" "$tok" "$repo" "$cli_real" "$messaging" "$task" "$run" &&
     digest="$(sha256sum "$tmp" | awk '{print $1}')" &&
     [[ -n "$digest" && ! -L "$dest" && ! -d "$dest" ]] &&
     mv -T -f "$tmp" "$dest" &&
     [[ -f "$dest" && ! -L "$dest" && "$(realpath -e "$dest")" == "$dest" ]] &&
     [[ "$(sha256sum "$dest" | awk '{print $1}')" == "$digest" ]]; then
    printf -v "$out_var" '%s' "$digest"
    return 0
  fi
  rm -f -- "$tmp"
  unset "$out_var"
  return 1
}

recipe_check_saved_config() {
  local cfg="$1" mode="$2" sock="$3" tok="$4" repo="$5"
  local messaging="$6" task="$7" run="$8" digest="${9:-}"
  local cli_real=""
  cli_real="$(recipe_resolve_cairn_bin)" || return 1
  [[ -n "$digest" && -f "$cfg" && ! -L "$cfg" ]] || return 1
  [[ "$(realpath -e "$cfg")" == "$cfg" ]] || return 1
  [[ "$(sha256sum "$cfg" | awk '{print $1}')" == "$digest" ]] || return 1
  recipe_check_config_file "$mode" "$cfg" "$sock" "$tok" "$repo" "$cli_real" "$messaging" "$task" "$run"
}

recipe1_unset_writer_stale() {
  unset CAIRN_HOME_REAL CAIRN_SOCKET CAIRN_TOKEN_FILE WRONG_TOKEN_FILE \
    WORK_DIR WORK_DIR_REAL nonce RECIPE1_CLAUDE_SHA256 RECIPE1_CLAUDE_READ_SHA256
}

recipe1_unset_reader_stale() {
  unset CAIRN_HOME CAIRN_HOME_REAL CAIRN_SOCKET CAIRN_TOKEN_FILE WRONG_TOKEN_FILE \
    READER_DIR READER_DIR_REAL RECIPE1_CODEX_SHA256
}

recipe1_check_store() {
  local token_path="${1:-${CAIRN_TOKEN_FILE:-}}"
  [[ -z "${CAIRN_DATABASE_URL:-}" && -n "${CAIRN_HOME:-}" && -n "${CAIRN_HOME_REAL:-}" ]] &&
  [[ ! -L "$CAIRN_HOME" && -d "$CAIRN_HOME" && "$(realpath -e "$CAIRN_HOME")" == "$CAIRN_HOME_REAL" ]] &&
  [[ ! -L "$CAIRN_HOME_REAL" && -f "$CAIRN_HOME_REAL/.cairn-recipe1-store" && ! -L "$CAIRN_HOME_REAL/.cairn-recipe1-store" ]] &&
  [[ "$(realpath -e "$CAIRN_HOME_REAL/.cairn-recipe1-store")" == "$CAIRN_HOME_REAL/.cairn-recipe1-store" ]] &&
  [[ "$(cat "$CAIRN_HOME_REAL/.cairn-recipe1-store")" == "$CAIRN_HOME_REAL" ]] &&
  [[ -d "$CAIRN_HOME_REAL/event-profiles" && ! -L "$CAIRN_HOME_REAL/event-profiles" ]] &&
  [[ "$(realpath -e "$CAIRN_HOME_REAL/event-profiles")" == "$CAIRN_HOME_REAL/event-profiles" ]] &&
  [[ "${CAIRN_SOCKET:-}" == "$CAIRN_HOME_REAL/api.sock" && -S "$CAIRN_SOCKET" && ! -L "$CAIRN_SOCKET" ]] &&
  [[ "$(realpath -e "$CAIRN_SOCKET")" == "$CAIRN_HOME_REAL/api.sock" ]] &&
  [[ -n "$token_path" && -f "$token_path" && ! -L "$token_path" ]] &&
  [[ "$(realpath -e "$token_path")" == "$CAIRN_HOME_REAL/event-profiles/$(basename "$token_path")" ]] &&
  [[ "$token_path" == "$CAIRN_HOME_REAL/event-profiles/practice.token" || "$token_path" == "$CAIRN_HOME_REAL/event-profiles/wrong.token" ]]
}

recipe1_check_work() {
  [[ -n "${WORK_DIR:-}" && -n "${WORK_DIR_REAL:-}" && ! -L "$WORK_DIR" && -d "$WORK_DIR" ]] &&
  [[ "$(realpath -e "$WORK_DIR")" == "$WORK_DIR_REAL" ]] &&
  [[ -f "$WORK_DIR_REAL/.cairn-recipe1-work" && ! -L "$WORK_DIR_REAL/.cairn-recipe1-work" ]] &&
  [[ "$(cat "$WORK_DIR_REAL/.cairn-recipe1-work")" == "$WORK_DIR_REAL" ]] &&
  [[ -d "$WORK_DIR_REAL/claude-empty" && ! -L "$WORK_DIR_REAL/claude-empty" ]] &&
  [[ "$(realpath -e "$WORK_DIR_REAL/claude-empty")" == "$WORK_DIR_REAL/claude-empty" ]]
}

recipe1_check_reader() {
  [[ -n "${READER_DIR:-}" && -n "${READER_DIR_REAL:-}" && ! -L "$READER_DIR" && -d "$READER_DIR" ]] &&
  [[ "$(realpath -e "$READER_DIR")" == "$READER_DIR_REAL" ]] &&
  [[ -f "$READER_DIR_REAL/.cairn-recipe1-reader" && ! -L "$READER_DIR_REAL/.cairn-recipe1-reader" ]] &&
  [[ "$(cat "$READER_DIR_REAL/.cairn-recipe1-reader")" == "$READER_DIR_REAL" ]] &&
  [[ -d "$READER_DIR_REAL/codex-empty" && ! -L "$READER_DIR_REAL/codex-empty" ]] &&
  [[ "$(realpath -e "$READER_DIR_REAL/codex-empty")" == "$READER_DIR_REAL/codex-empty" ]] &&
  [[ -d "$READER_DIR_REAL/codex-home" && ! -L "$READER_DIR_REAL/codex-home" ]] &&
  [[ "$(realpath -e "$READER_DIR_REAL/codex-home")" == "$READER_DIR_REAL/codex-home" ]]
}

recipe2_unset_owned_setup() {
  if [[ -n "${IMPL_AGENT:-}${IMPL_EXEC:-}${REVIEW_AGENT:-}${REVIEW_EXEC:-}" ]]; then
    RECIPE2_SETUP_FAILED=1
    echo "Preserving unresolved session IDs and fixture context (IMPL=${IMPL_AGENT:-none}:${IMPL_EXEC:-none} REVIEW=${REVIEW_AGENT:-none}:${REVIEW_EXEC:-none}); reconcile via recipe2_leave_sessions." >&2
    return 1
  fi
  unset RECIPE_ROOT_REAL CAIRN_HOME CAIRN_SOCKET CAIRN_TOKEN_FILE \
    ORIGIN_REPO SEED_REPO IMPL_WT REVIEW_WT BASE_SHA \
    RECIPE2_CLAUDE_CONFIG_SHA256 RECIPE2_CODEX_CONFIG_SHA256
  if [[ "${RECIPE2_OWNED_GIT_ENV:-0}" == "1" ]]; then
    unset GIT_CONFIG_GLOBAL GIT_CONFIG_SYSTEM GIT_CONFIG_NOSYSTEM GIT_TEMPLATE_DIR GIT_ALLOW_PROTOCOL
    unset RECIPE2_OWNED_GIT_ENV
  fi
  RECIPE2_SETUP_FAILED=1
}

recipe2_check_clean_git_env() {
  [[ -z "${GIT_DIR:-}${GIT_WORK_TREE:-}${GIT_INDEX_FILE:-}${GIT_OBJECT_DIRECTORY:-}${GIT_ALTERNATE_OBJECT_DIRECTORIES:-}${GIT_COMMON_DIR:-}${GIT_CONFIG:-}${GIT_CONFIG_GLOBAL:-}${GIT_CONFIG_SYSTEM:-}${GIT_CONFIG_NOSYSTEM:-}${GIT_CONFIG_PARAMETERS:-}${GIT_CONFIG_COUNT:-}${GIT_TEMPLATE_DIR:-}${GIT_EXEC_PATH:-}${GIT_ALLOW_PROTOCOL:-}${GIT_SSH_COMMAND:-}" ]]
}

recipe2_check_git_env() {
  [[ -z "${GIT_DIR:-}${GIT_WORK_TREE:-}${GIT_INDEX_FILE:-}${GIT_OBJECT_DIRECTORY:-}${GIT_ALTERNATE_OBJECT_DIRECTORIES:-}${GIT_COMMON_DIR:-}${GIT_CONFIG:-}${GIT_CONFIG_PARAMETERS:-}${GIT_CONFIG_COUNT:-}${GIT_EXEC_PATH:-}${GIT_SSH_COMMAND:-}" ]] &&
  [[ "${GIT_CONFIG_GLOBAL:-}" == "${RECIPE_ROOT_REAL:-}/gitconfig" && ! -L "$GIT_CONFIG_GLOBAL" && -f "$GIT_CONFIG_GLOBAL" ]] &&
  [[ "$(realpath -e "$GIT_CONFIG_GLOBAL")" == "$GIT_CONFIG_GLOBAL" ]] &&
  [[ "${GIT_CONFIG_SYSTEM:-}" == "/dev/null" && "${GIT_CONFIG_NOSYSTEM:-}" == "1" ]] &&
  [[ "${GIT_TEMPLATE_DIR:-}" == "${RECIPE_ROOT_REAL:-}/git-template" && ! -L "$GIT_TEMPLATE_DIR" && -d "$GIT_TEMPLATE_DIR" ]] &&
  [[ "$(realpath -e "$GIT_TEMPLATE_DIR")" == "$GIT_TEMPLATE_DIR" ]] &&
  [[ "${GIT_ALLOW_PROTOCOL:-}" == "file" ]]
}

recipe2_check_git_fixture() {
  local mode="${1:-active}"
  local root_real="${RECIPE_ROOT_REAL:-}"
  recipe2_check_git_env || return 1
  [[ -d "$root_real/git-hooks" && ! -L "$root_real/git-hooks" && "$(realpath -e "$root_real/git-hooks")" == "$root_real/git-hooks" ]] || return 1
  [[ -d "$root_real/git-template" && ! -L "$root_real/git-template" && "$(realpath -e "$root_real/git-template")" == "$root_real/git-template" ]] || return 1
  if [[ -e "$SEED_REPO/.git/hooks" ]]; then
    [[ -d "$SEED_REPO/.git/hooks" && ! -L "$SEED_REPO/.git/hooks" && "$(realpath -e "$SEED_REPO/.git/hooks")" == "$SEED_REPO/.git/hooks" ]] || return 1
  fi
  python3 -B - "$mode" "$root_real" "$ORIGIN_REPO" "$SEED_REPO" "$IMPL_WT" "$REVIEW_WT" <<'PY'
import os, subprocess, sys
mode, root_real, origin_repo, seed_repo, impl_wt, review_wt = sys.argv[1:]
gitconfig = os.path.join(root_real, "gitconfig")
expected_global = {
    "user.name": ["Orchard Practice"],
    "user.email": ["practice@orchard.example"],
    "core.hookspath": [os.path.join(root_real, "git-hooks")],
    "init.templatedir": [os.path.join(root_real, "git-template")],
    "init.defaultbranch": ["main"],
    "protocol.allow": ["never"],
    "protocol.file.allow": ["always"],
    "commit.gpgsign": ["false"],
    "tag.gpgsign": ["false"],
}
raw = subprocess.check_output(["git", "config", "--file", gitconfig, "--list", "--null"])
seen_global = {}
for rec in raw.split(b"\0"):
    if not rec:
        continue
    k, _, v = rec.decode("utf-8", "strict").partition("\n")
    seen_global.setdefault(k, []).append(v)
if seen_global != expected_global:
    sys.exit(1)

benign_local = {
    "core.repositoryformatversion", "core.filemode", "core.bare",
    "core.logallrefupdates", "core.ignorecase", "core.precomposeunicode",
    "remote.origin.fetch", "branch.main.remote", "branch.main.merge",
}
allowed_local_prefixes = ("branch.",)
global_origin = f"file:{gitconfig}"
seed_git = os.path.join(seed_repo, ".git")

wt_raw = subprocess.check_output(["git", "-C", seed_repo, "worktree", "list", "--porcelain", "-z"])
wt_records = {}
wt_real_records = {}
cur = []
for tok in wt_raw.split(b"\0") + [b""]:
    if tok == b"":
        if cur:
            path = None
            info = {"locked": False, "prunable": False, "bare": False}
            for item in cur:
                s = item.decode("utf-8", "strict")
                if s.startswith("worktree "):
                    path = s[len("worktree "):]
                elif s == "locked" or s.startswith("locked "):
                    info["locked"] = True
                elif s == "prunable" or s.startswith("prunable "):
                    info["prunable"] = True
                elif s == "bare":
                    info["bare"] = True
            if path:
                wt_records[path] = info
                if os.path.lexists(path):
                    wt_real_records[os.path.realpath(path)] = path
            cur = []
    else:
        cur.append(tok)

active_targets = [seed_repo]
present_worktrees = []
for wt in (impl_wt, review_wt):
    exists = os.path.lexists(wt)
    if mode == "cleanup" and not exists:
        if wt in wt_records or wt in wt_real_records or os.path.dirname(wt) != root_real:
            sys.exit(1)
        continue
    if not exists or os.path.islink(wt) or not os.path.isdir(wt) or os.path.realpath(wt) != wt:
        sys.exit(1)
    rec = wt_records.get(wt)
    if rec is None or rec["bare"] or rec["prunable"]:
        sys.exit(1)
    if wt_real_records.get(wt) != wt:
        sys.exit(1)
    if mode == "cleanup" and rec["locked"]:
        sys.exit(1)
    present_worktrees.append(wt)
    active_targets.append(wt)

for wt in active_targets:
    gd, gcd = subprocess.check_output(
        ["git", "-C", wt, "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir"],
        text=True,
    ).splitlines()
    if os.path.realpath(gcd) != seed_git:
        sys.exit(1)
    if not (os.path.realpath(gd) == seed_git or os.path.realpath(gd).startswith(seed_git + "/worktrees/")):
        sys.exit(1)
    entries = subprocess.check_output(["git", "-C", wt, "config", "--list", "--null", "--show-origin"]).split(b"\0")
    if len(entries) < 2:
        sys.exit(1)
    eff = {}
    i = 0
    while i + 1 < len(entries):
        if entries[i] == b"":
            break
        origin = entries[i].decode("utf-8", "strict")
        kv = entries[i + 1].decode("utf-8", "strict")
        i += 2
        key, _, val = kv.partition("\n")
        if origin != global_origin:
            if not origin.startswith("file:"):
                sys.exit(1)
            orig_raw = origin[5:]
            orig_abs = orig_raw if os.path.isabs(orig_raw) else os.path.join(wt, orig_raw)
            if not os.path.realpath(orig_abs).startswith(seed_git + "/"):
                sys.exit(1)
            if key in expected_global or key.startswith(("url.", "http.", "protocol.", "alias.", "include.", "includeif.", "credential.", "filter.", "submodule.")) or key in ("core.fsmonitor", "core.sshcommand", "core.askpass", "diff.external", "remote.origin.pushurl", "remote.origin.uploadpack", "remote.origin.receivepack"):
                sys.exit(1)
            if key != "remote.origin.url" and key not in benign_local and not (key.startswith(allowed_local_prefixes) and (key.endswith(".remote") or key.endswith(".merge"))):
                sys.exit(1)
        eff.setdefault(key, []).append(val)
    for k, want in expected_global.items():
        if eff.get(k) != want:
            sys.exit(1)
    if eff.get("remote.origin.url") != [origin_repo]:
        sys.exit(1)
    if "remote.origin.pushurl" in eff:
        sys.exit(1)

if mode == "cleanup":
    for wt in present_worktrees:
        if subprocess.check_output(["git", "-C", wt, "status", "--porcelain", "--untracked-files=all"]):
            sys.exit(1)
PY
}

recipe2_check_endpoint() {
  [[ -z "${CAIRN_DATABASE_URL:-}" && -n "${RECIPE_ROOT:-}" && -n "${RECIPE_ROOT_REAL:-}" ]] &&
  [[ ! -L "$RECIPE_ROOT" && -d "$RECIPE_ROOT" && "$(realpath -e "$RECIPE_ROOT")" == "$RECIPE_ROOT_REAL" ]] &&
  [[ ! -L "$RECIPE_ROOT_REAL" && -f "$RECIPE_ROOT_REAL/.cairn-recipe2-root" && ! -L "$RECIPE_ROOT_REAL/.cairn-recipe2-root" ]] &&
  [[ "$(cat "$RECIPE_ROOT_REAL/.cairn-recipe2-root")" == "$RECIPE_ROOT_REAL" ]] &&
  [[ "${CAIRN_HOME:-}" == "$RECIPE_ROOT_REAL/cairn-home" && -d "$CAIRN_HOME" && ! -L "$CAIRN_HOME" && "$(realpath -e "$CAIRN_HOME")" == "$CAIRN_HOME" ]] &&
  [[ -d "$CAIRN_HOME/event-profiles" && ! -L "$CAIRN_HOME/event-profiles" && "$(realpath -e "$CAIRN_HOME/event-profiles")" == "$CAIRN_HOME/event-profiles" ]] &&
  [[ "${CAIRN_SOCKET:-}" == "$CAIRN_HOME/api.sock" && -S "$CAIRN_SOCKET" && ! -L "$CAIRN_SOCKET" && "$(realpath -e "$CAIRN_SOCKET")" == "$CAIRN_SOCKET" ]] &&
  [[ "${CAIRN_TOKEN_FILE:-}" == "$CAIRN_HOME/event-profiles/practice.token" && -f "$CAIRN_TOKEN_FILE" && ! -L "$CAIRN_TOKEN_FILE" && "$(realpath -e "$CAIRN_TOKEN_FILE")" == "$CAIRN_TOKEN_FILE" ]]
}

recipe2_check_fixture() {
  [[ "${RECIPE2_SETUP_FAILED:-0}" == "0" ]] &&
  recipe2_check_endpoint &&
  [[ "${ORIGIN_REPO:-}" == "$RECIPE_ROOT_REAL/orchard-origin.git" && -d "$ORIGIN_REPO" && ! -L "$ORIGIN_REPO" && "$(realpath -e "$ORIGIN_REPO")" == "$ORIGIN_REPO" ]] &&
  [[ "${SEED_REPO:-}" == "$RECIPE_ROOT_REAL/orchard-seed" && -d "$SEED_REPO" && ! -L "$SEED_REPO" && "$(realpath -e "$SEED_REPO")" == "$SEED_REPO" ]] &&
  [[ "${IMPL_WT:-}" == "$RECIPE_ROOT_REAL/orchard-impl" && -d "$IMPL_WT" && ! -L "$IMPL_WT" && "$(realpath -e "$IMPL_WT")" == "$IMPL_WT" ]] &&
  [[ "${REVIEW_WT:-}" == "$RECIPE_ROOT_REAL/orchard-review" && -d "$REVIEW_WT" && ! -L "$REVIEW_WT" && "$(realpath -e "$REVIEW_WT")" == "$REVIEW_WT" ]] &&
  recipe2_check_git_fixture &&
  [[ "$(git -C "$IMPL_WT" remote get-url --push origin 2>/dev/null)" == "$ORIGIN_REPO" ]] &&
  [[ "$(git -C "$REVIEW_WT" remote get-url origin 2>/dev/null)" == "$ORIGIN_REPO" ]]
}

recipe2_check_configs() {
  recipe2_check_fixture &&
  [[ -d "$RECIPE_ROOT_REAL/codex-home" && ! -L "$RECIPE_ROOT_REAL/codex-home" ]] &&
  [[ "$(realpath -e "$RECIPE_ROOT_REAL/codex-home")" == "$RECIPE_ROOT_REAL/codex-home" ]] &&
  recipe_check_saved_config "$RECIPE_ROOT_REAL/cairn-claude.json" json \
    "$CAIRN_SOCKET" "$CAIRN_TOKEN_FILE" "$COLLECTION" 1 "orchard-review" "claude-impl" \
    "${RECIPE2_CLAUDE_CONFIG_SHA256:-}" &&
  recipe_check_saved_config "$RECIPE_ROOT_REAL/codex-home/config.toml" toml \
    "$CAIRN_SOCKET" "$CAIRN_TOKEN_FILE" "$COLLECTION" 1 "" "" \
    "${RECIPE2_CODEX_CONFIG_SHA256:-}"
}

recipe2_register_sessions() {
  local reg_impl="" reg_rev=""
  RECIPE2_MANUAL_SESSIONS_FAILED=1
  if [[ -n "${IMPL_AGENT:-}${IMPL_EXEC:-}${REVIEW_AGENT:-}${REVIEW_EXEC:-}" ]]; then
    echo "Existing session IDs retained (IMPL=${IMPL_AGENT:-none}:${IMPL_EXEC:-none} REVIEW=${REVIEW_AGENT:-none}:${REVIEW_EXEC:-none}); reconcile with recipe2_leave_sessions first." >&2
    return 1
  fi
  if ! recipe2_check_configs || ! recipe2_check_endpoint; then
    echo "Practice endpoint, marker, configs, Git fixture, or worktrees invalid." >&2
    return 1
  fi
  if ! reg_impl=$(cairn agents register --socket "$CAIRN_SOCKET" --token-file "$CAIRN_TOKEN_FILE" --repo "$COLLECTION" \
         --request-id "$(cat /proc/sys/kernel/random/uuid)" --binding practice-claude \
         --native-session "$(cat /proc/sys/kernel/random/uuid)" --harness claude \
         --project orchard --workspace "$IMPL_WT" --task "Implement UTC export" \
         --state busy --delivery-mode existing-session) ||
     ! IMPL_AGENT="$(jq -er .data.agent_id <<<"$reg_impl")" ||
     ! IMPL_EXEC="$(jq -er .data.execution_id <<<"$reg_impl")" ||
     [[ -z "$IMPL_AGENT" || -z "$IMPL_EXEC" ]]; then
    unset IMPL_AGENT IMPL_EXEC REVIEW_AGENT REVIEW_EXEC
    echo "Implementer session registration failed." >&2
    return 1
  fi
  export IMPL_AGENT IMPL_EXEC

  if recipe2_check_configs && recipe2_check_endpoint &&
     reg_rev=$(cairn agents register --socket "$CAIRN_SOCKET" --token-file "$CAIRN_TOKEN_FILE" --repo "$COLLECTION" \
       --request-id "$(cat /proc/sys/kernel/random/uuid)" --binding practice-codex \
       --native-session "$(cat /proc/sys/kernel/random/uuid)" --harness codex \
       --project orchard --workspace "$REVIEW_WT" --task "Independent review" \
       --state idle --delivery-mode existing-session) &&
     REVIEW_AGENT="$(jq -er .data.agent_id <<<"$reg_rev")" &&
     REVIEW_EXEC="$(jq -er .data.execution_id <<<"$reg_rev")" &&
     [[ -n "$REVIEW_AGENT" && -n "$REVIEW_EXEC" ]]; then
    RECIPE2_MANUAL_SESSIONS_FAILED=0
    export REVIEW_AGENT REVIEW_EXEC
    printf 'IMPL=%s:%s\nREVIEW=%s:%s\n' "$IMPL_AGENT" "$IMPL_EXEC" "$REVIEW_AGENT" "$REVIEW_EXEC"
    return 0
  fi

  unset REVIEW_AGENT REVIEW_EXEC
  if recipe2_check_endpoint; then
    if cairn agents leave --socket "$CAIRN_SOCKET" --token-file "$CAIRN_TOKEN_FILE" --agent-id "$IMPL_AGENT" --execution-id "$IMPL_EXEC" >/dev/null 2>&1; then
      unset IMPL_AGENT IMPL_EXEC
      echo "Reviewer registration failed; rolled back implementer session." >&2
      return 1
    fi
  fi
  echo "Reviewer registration failed; endpoint guard blocked or rollback leave failed. Retained IMPL_AGENT=$IMPL_AGENT IMPL_EXEC=$IMPL_EXEC for reconciliation via recipe2_leave_sessions." >&2
  return 1
}

recipe2_heartbeat_reviewer() {
  if ! recipe2_check_fixture || ! recipe2_check_endpoint ||
     [[ -z "${REVIEW_AGENT:-}" || -z "${REVIEW_EXEC:-}" ]]; then
    echo "Reviewer heartbeat guard failed; skipping." >&2
    return 1
  fi
  cairn agents heartbeat --socket "$CAIRN_SOCKET" --token-file "$CAIRN_TOKEN_FILE" --agent-id "$REVIEW_AGENT" --execution-id "$REVIEW_EXEC"
}

recipe2_leave_sessions() {
  local rc=0
  if [[ -z "${IMPL_AGENT:-}${IMPL_EXEC:-}${REVIEW_AGENT:-}${REVIEW_EXEC:-}" ]]; then
    echo "No active or retained manual session IDs to leave." >&2
    return 1
  fi
  if [[ -n "${IMPL_AGENT:-}" && -n "${IMPL_EXEC:-}" ]]; then
    if recipe2_check_endpoint &&
       cairn agents leave --socket "$CAIRN_SOCKET" --token-file "$CAIRN_TOKEN_FILE" --agent-id "$IMPL_AGENT" --execution-id "$IMPL_EXEC"; then
      unset IMPL_AGENT IMPL_EXEC
    else
      echo "Implementer leave guard/call failed; retained IMPL_AGENT=$IMPL_AGENT IMPL_EXEC=$IMPL_EXEC for reconciliation." >&2
      rc=1
    fi
  fi
  if [[ -n "${REVIEW_AGENT:-}" && -n "${REVIEW_EXEC:-}" ]]; then
    if recipe2_check_endpoint &&
       cairn agents leave --socket "$CAIRN_SOCKET" --token-file "$CAIRN_TOKEN_FILE" --agent-id "$REVIEW_AGENT" --execution-id "$REVIEW_EXEC"; then
      unset REVIEW_AGENT REVIEW_EXEC
    else
      echo "Reviewer leave guard/call failed; retained REVIEW_AGENT=$REVIEW_AGENT REVIEW_EXEC=$REVIEW_EXEC for reconciliation." >&2
      rc=1
    fi
  fi
  if [[ "$rc" -eq 0 && -z "${IMPL_AGENT:-}${REVIEW_AGENT:-}" ]]; then
    unset RECIPE2_MANUAL_SESSIONS_FAILED
  else
    RECIPE2_MANUAL_SESSIONS_FAILED=1
  fi
  return "$rc"
}

recipe1_stop_store() {
  if [[ -z "${CAIRN_DATABASE_URL:-}" && -n "${CAIRN_HOME:-}" && -n "${CAIRN_HOME_REAL:-}" ]] &&
     [[ ! -L "$CAIRN_HOME" && -d "$CAIRN_HOME" && -f "$CAIRN_HOME/.cairn-recipe1-store" && ! -L "$CAIRN_HOME/.cairn-recipe1-store" ]] &&
     [[ "$(realpath -e "$CAIRN_HOME")" == "$CAIRN_HOME_REAL" && "$(cat "$CAIRN_HOME/.cairn-recipe1-store")" == "$CAIRN_HOME_REAL" ]] &&
     [[ ! -e "$CAIRN_HOME/event-profiles" || ( -d "$CAIRN_HOME/event-profiles" && ! -L "$CAIRN_HOME/event-profiles" && "$(realpath -e "$CAIRN_HOME/event-profiles")" == "$CAIRN_HOME_REAL/event-profiles" ) ]]; then
    if CAIRN_HOME="$CAIRN_HOME_REAL" cairn store stop; then
      rm -rf -- "$CAIRN_HOME_REAL"
    else
      echo "cairn store stop failed; preserving $CAIRN_HOME_REAL" >&2
      return 1
    fi
  else
    echo "Store guard failed; skipping stop and delete." >&2
    return 1
  fi
}

recipe1_cleanup_dir() {
  local dir="${1:-}" dir_real="${2:-}" marker="${3:-}"
  if [[ -n "$dir" && -n "$dir_real" && -n "$marker" && ! -L "$dir" && -d "$dir" ]] &&
     [[ -f "$dir/$marker" && ! -L "$dir/$marker" ]] &&
     [[ "$(realpath -e "$dir")" == "$dir_real" && "$(cat "$dir/$marker")" == "$dir_real" ]]; then
    rm -rf -- "$dir_real"
  else
    echo "${marker} guard failed; skipping delete." >&2
    return 1
  fi
}

recipe2_cleanup_terminal1() {
  if [[ -z "${CAIRN_DATABASE_URL:-}" && -n "${RECIPE_ROOT:-}" && -n "${RECIPE_ROOT_REAL:-}" && -n "${CAIRN_HOME:-}" && -n "${ORIGIN_REPO:-}" && -n "${SEED_REPO:-}" && -n "${IMPL_WT:-}" && -n "${REVIEW_WT:-}" ]] &&
     [[ ! -L "$RECIPE_ROOT" && ! -L "$CAIRN_HOME" && ! -L "$ORIGIN_REPO" && ! -L "$SEED_REPO" && ! -L "$IMPL_WT" && ! -L "$REVIEW_WT" ]] &&
     [[ -f "$RECIPE_ROOT/.cairn-recipe2-root" && ! -L "$RECIPE_ROOT/.cairn-recipe2-root" ]] &&
     [[ "$(realpath -e "$RECIPE_ROOT")" == "$RECIPE_ROOT_REAL" && "$(cat "$RECIPE_ROOT/.cairn-recipe2-root")" == "$RECIPE_ROOT_REAL" ]] &&
     [[ "$(realpath -e "$CAIRN_HOME")" == "$RECIPE_ROOT_REAL/cairn-home" ]] &&
     [[ ! -e "$CAIRN_HOME/event-profiles" || ( -d "$CAIRN_HOME/event-profiles" && ! -L "$CAIRN_HOME/event-profiles" && "$(realpath -e "$CAIRN_HOME/event-profiles")" == "$RECIPE_ROOT_REAL/cairn-home/event-profiles" ) ]] &&
     [[ "$(realpath -e "$ORIGIN_REPO")" == "$RECIPE_ROOT_REAL/orchard-origin.git" ]] &&
     [[ "$(realpath -e "$SEED_REPO")" == "$RECIPE_ROOT_REAL/orchard-seed" ]] &&
     [[ "$IMPL_WT" == "$RECIPE_ROOT_REAL/orchard-impl" && "$REVIEW_WT" == "$RECIPE_ROOT_REAL/orchard-review" ]] &&
     recipe2_check_git_fixture cleanup; then
    if CAIRN_HOME="$RECIPE_ROOT_REAL/cairn-home" cairn store stop; then
      if { [[ ! -e "$IMPL_WT" ]] || git -C "$SEED_REPO" worktree remove "$IMPL_WT"; } &&
         { [[ ! -e "$REVIEW_WT" ]] || git -C "$SEED_REPO" worktree remove "$REVIEW_WT"; } &&
         [[ ! -e "$IMPL_WT" && ! -L "$IMPL_WT" && ! -e "$REVIEW_WT" && ! -L "$REVIEW_WT" ]]; then
        rm -rf -- "$RECIPE_ROOT_REAL"
      else
        echo "Worktree removal failed; preserving $RECIPE_ROOT_REAL" >&2
        return 1
      fi
    else
      echo "cairn store stop failed; preserving $RECIPE_ROOT_REAL" >&2
      return 1
    fi
  else
    echo "Fixture guard failed; preserving state." >&2
    return 1
  fi
}
