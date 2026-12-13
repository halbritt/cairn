# Recipe: Claude Code implementer to independent Codex reviewer

Have Claude Code implement a change in an isolated externally prepared worktree,
send a pinned-commit review request through Cairn, and have a distinct Codex
session independently verify that exact commit in a separate externally prepared
worktree, catching a seeded defect before verifying the fix.

- **Runnable local script:** [02-worktree-review.sh](../../../examples/recipes/02-worktree-review.sh)
- **Coordination references:** [session coordination](../session-coordination.md),
  [agent sessions](../../agent-sessions.md), [quickstart](../../quickstart.md)
- **Scope of scripted proof:** The runnable script verifies config generation,
  stdio JSON-RPC MCP checks (`tools/list`, `cairn_agents`,
  `cairn_event_status`) on `cairn mcp --messaging`, the CLI session
  messaging flow (`register`, `resolve`, `agent send`, `inbox next`, `history`,
  `complete`, `publish` retry, `ack`, `leave`), isolated local Git worktrees
  (isolated config/hooks/templates/file-only transport), stale-commit and
  seeded-defect catches, adversarial negative controls, and guarded cleanup.
  Live Claude Code and Codex model runs remain separate.

## Duties and grants

| Actor | Duties | Grants and boundaries |
| --- | --- | --- |
| User / lead | Prepare isolated worktrees, start the practice store and API, carry paths and isolated Git env across shells, verify registrations, integrate checked commits, and run cleanup. | Owns Git branches, `git worktree` lifecycle, landing, and `$CAIRN_HOME`. |
| Claude Code (implementer) | Edit and test only inside `$IMPL_WT`, commit cleanly, push `HEAD:refs/heads/impl/utc-export` to the local fixture `origin`, send the pinned-SHA request (`cairn_send`), and acknowledge replies (`cairn_ack`). | Ordinary `hosted` profile for `$COLLECTION` (created without `--campaign-launcher`), `cairn mcp --messaging` (no `--documentarian`). Distinct session (`IMPL_AGENT` / `IMPL_EXEC`). |
| Codex (independent reviewer) | Check `HEAD` matches the exact requested SHA and `$REVIEW_WT` is clean, run tests and an independent check without editing candidate code, and complete via `cairn_complete`. | Same `hosted` collection with `cairn mcp --messaging` (no `--documentarian`); verify `enabled_tools` includes the 7 session-inbox tools (`cairn_agents`, `cairn_send`, `cairn_inbox`, `cairn_ack`, `cairn_complete`, `cairn_renew`, `cairn_event_status`). Distinct session (`REVIEW_AGENT` / `REVIEW_EXEC`). |
| Cairn (`serve`, `mcp`, PostgreSQL) | Store task-scoped request sources, deliver events, enforce lease/idempotency/resolution checks, and link causal responses (`causation_id`). | Never creates Git worktrees, never launches harnesses, never merges code, and never certifies test truth. |

## 1. Prepare isolated fixture worktrees and start the API

Place temporary repositories and worktrees under `$HOME/.cache` (never `/tmp`),
and refuse inherited Git overrides (`GIT_DIR`, `GIT_WORK_TREE`,
`GIT_INDEX_FILE`, `GIT_OBJECT_DIRECTORY`, `GIT_ALTERNATE_OBJECT_DIRECTORIES`,
`GIT_COMMON_DIR`, `GIT_CONFIG`, `GIT_CONFIG_GLOBAL`, `GIT_CONFIG_SYSTEM`,
`GIT_CONFIG_NOSYSTEM`, `GIT_CONFIG_PARAMETERS`, `GIT_CONFIG_COUNT`,
`GIT_TEMPLATE_DIR`, `GIT_EXEC_PATH`, `GIT_ALLOW_PROTOCOL`, `GIT_SSH_COMMAND`)
before isolating user/system Git config, hooks, templates, and file-only
transport. In Terminal 1 (with `bin/cairn` built via `make build`), set up the
isolated Git fixture, bare origin, worktrees, and disposable store, then start
`cairn serve`:

```sh
if [[ -n "${GIT_DIR:-}${GIT_WORK_TREE:-}${GIT_INDEX_FILE:-}${GIT_OBJECT_DIRECTORY:-}${GIT_ALTERNATE_OBJECT_DIRECTORIES:-}${GIT_COMMON_DIR:-}${GIT_CONFIG:-}${GIT_CONFIG_GLOBAL:-}${GIT_CONFIG_SYSTEM:-}${GIT_CONFIG_NOSYSTEM:-}${GIT_CONFIG_PARAMETERS:-}${GIT_CONFIG_COUNT:-}${GIT_TEMPLATE_DIR:-}${GIT_EXEC_PATH:-}${GIT_ALLOW_PROTOCOL:-}${GIT_SSH_COMMAND:-}" ]]; then
  echo "Unset inherited GIT_* overrides before running this recipe." >&2
else
  umask 077 &&
  export PATH="$PWD/bin:$PATH" &&
  mkdir -p "$HOME/.cache" &&
  unset CAIRN_DATABASE_URL &&
  RECIPE_ROOT="$(mktemp -d "$HOME/.cache/cairn-recipe2.XXXXXXXX")" &&
  [[ ! -L "$RECIPE_ROOT" ]] &&
  RECIPE_ROOT_REAL="$(realpath -e "$RECIPE_ROOT")" &&
  export RECIPE_ROOT="$RECIPE_ROOT_REAL" RECIPE_ROOT_REAL &&
  printf '%s\n' "$RECIPE_ROOT_REAL" > "$RECIPE_ROOT_REAL/.cairn-recipe2-root" &&
  export ORIGIN_REPO="$RECIPE_ROOT_REAL/orchard-origin.git" &&
  export SEED_REPO="$RECIPE_ROOT_REAL/orchard-seed" &&
  export IMPL_WT="$RECIPE_ROOT_REAL/orchard-impl" &&
  export REVIEW_WT="$RECIPE_ROOT_REAL/orchard-review" &&
  export CAIRN_HOME="$RECIPE_ROOT_REAL/cairn-home" &&
  export COLLECTION="practice:orchard-review" &&
  install -d -m 0700 "$RECIPE_ROOT_REAL/git-hooks" "$RECIPE_ROOT_REAL/git-template" &&
  cat <<EOF > "$RECIPE_ROOT_REAL/gitconfig" &&
[user]
	name = Orchard Practice
	email = practice@orchard.example
[core]
	hooksPath = $RECIPE_ROOT_REAL/git-hooks
[init]
	templateDir = $RECIPE_ROOT_REAL/git-template
	defaultBranch = main
[protocol]
	allow = never
[protocol "file"]
	allow = always
[commit]
	gpgsign = false
[tag]
	gpgsign = false
EOF
  export GIT_CONFIG_GLOBAL="$RECIPE_ROOT_REAL/gitconfig" &&
  export GIT_CONFIG_SYSTEM=/dev/null &&
  export GIT_CONFIG_NOSYSTEM=1 &&
  export GIT_TEMPLATE_DIR="$RECIPE_ROOT_REAL/git-template" &&
  export GIT_ALLOW_PROTOCOL=file &&
  git init --bare -q "$ORIGIN_REPO" &&
  git clone -q "$ORIGIN_REPO" "$SEED_REPO" 2>/dev/null &&
  printf '# Orchard disposable fixture\n' > "$SEED_REPO/README.md" &&
  printf '__pycache__/\n*.pyc\n' > "$SEED_REPO/.gitignore" &&
  git -C "$SEED_REPO" add README.md .gitignore &&
  git -C "$SEED_REPO" commit -q -m "Initial Orchard fixture" &&
  git -C "$SEED_REPO" push -q -u origin HEAD:main &&
  BASE_SHA="$(git -C "$SEED_REPO" rev-parse HEAD)" &&
  export BASE_SHA &&
  git -C "$SEED_REPO" worktree add -q -b impl/utc-export "$IMPL_WT" "$BASE_SHA" &&
  git -C "$SEED_REPO" worktree add -q --detach "$REVIEW_WT" "$BASE_SHA" &&
  [[ "$(git -C "$IMPL_WT" remote get-url --push origin)" == "$ORIGIN_REPO" ]] &&
  [[ "$(git -C "$REVIEW_WT" remote get-url origin)" == "$ORIGIN_REPO" ]] &&
  mkdir -p "$CAIRN_HOME" &&
  [[ ! -L "$CAIRN_HOME" && "$(realpath -e "$CAIRN_HOME")" == "$RECIPE_ROOT_REAL/cairn-home" ]] &&
  if cairn store init; then
    if cairn profile create --name practice --repo "$COLLECTION" --destination hosted; then
      if [[ -d "$CAIRN_HOME/event-profiles" && ! -L "$CAIRN_HOME/event-profiles" ]] &&
         [[ "$(realpath -e "$CAIRN_HOME/event-profiles")" == "$RECIPE_ROOT_REAL/cairn-home/event-profiles" ]] &&
         [[ -f "$CAIRN_HOME/event-profiles/practice.token" && ! -L "$CAIRN_HOME/event-profiles/practice.token" ]]; then
        printf 'RECIPE_ROOT=%s\nCAIRN_HOME=%s\nBASE_SHA=%s\n' "$RECIPE_ROOT_REAL" "$CAIRN_HOME" "$BASE_SHA" &&
        cairn serve
      else
        echo "Practice profile directory invalid." >&2
      fi
    fi
  fi
fi
```

## 2. Generate `--messaging` configs and register manual sessions

In a fresh Terminal 2, carry the printed `RECIPE_ROOT` path and isolated Git
environment explicitly, verify that `origin` resolves only to the local bare
fixture, and generate isolated MCP configs without modifying `$HOME/.claude` or
`$HOME/.codex`:

```sh
recipe2_unset_stale() {
  unset RECIPE_ROOT_REAL CAIRN_HOME CAIRN_SOCKET CAIRN_TOKEN_FILE \
    ORIGIN_REPO SEED_REPO IMPL_WT REVIEW_WT BASE_SHA \
    IMPL_AGENT IMPL_EXEC REVIEW_AGENT REVIEW_EXEC \
    RECIPE2_CLAUDE_CONFIG_SHA256 RECIPE2_CODEX_CONFIG_SHA256
  RECIPE2_SETUP_FAILED=1
}
recipe2_check_clean_git_env() {
  [[ -z "${GIT_DIR:-}${GIT_WORK_TREE:-}${GIT_INDEX_FILE:-}${GIT_OBJECT_DIRECTORY:-}${GIT_ALTERNATE_OBJECT_DIRECTORIES:-}${GIT_COMMON_DIR:-}${GIT_CONFIG:-}${GIT_CONFIG_GLOBAL:-}${GIT_CONFIG_SYSTEM:-}${GIT_CONFIG_NOSYSTEM:-}${GIT_CONFIG_PARAMETERS:-}${GIT_CONFIG_COUNT:-}${GIT_TEMPLATE_DIR:-}${GIT_EXEC_PATH:-}${GIT_ALLOW_PROTOCOL:-}${GIT_SSH_COMMAND:-}" ]]
}
recipe2_check_git_env() {
  [[ -z "${GIT_DIR:-}${GIT_WORK_TREE:-}${GIT_INDEX_FILE:-}${GIT_OBJECT_DIRECTORY:-}${GIT_ALTERNATE_OBJECT_DIRECTORIES:-}${GIT_COMMON_DIR:-}${GIT_CONFIG:-}${GIT_CONFIG_PARAMETERS:-}${GIT_CONFIG_COUNT:-}${GIT_EXEC_PATH:-}${GIT_SSH_COMMAND:-}" ]] &&
  [[ "${GIT_CONFIG_GLOBAL:-}" == "${RECIPE_ROOT_REAL:-}/gitconfig" && ! -L "$GIT_CONFIG_GLOBAL" && -f "$GIT_CONFIG_GLOBAL" ]] &&
  [[ "${GIT_CONFIG_SYSTEM:-}" == "/dev/null" && "${GIT_CONFIG_NOSYSTEM:-}" == "1" ]] &&
  [[ "${GIT_TEMPLATE_DIR:-}" == "${RECIPE_ROOT_REAL:-}/git-template" && ! -L "$GIT_TEMPLATE_DIR" && -d "$GIT_TEMPLATE_DIR" ]] &&
  [[ "${GIT_ALLOW_PROTOCOL:-}" == "file" ]]
}
recipe2_check_fixture() {
  [[ "${RECIPE2_SETUP_FAILED:-0}" == "0" && -z "${CAIRN_DATABASE_URL:-}" && -n "${RECIPE_ROOT:-}" && -n "${RECIPE_ROOT_REAL:-}" ]] &&
  [[ ! -L "$RECIPE_ROOT" && -d "$RECIPE_ROOT" && "$(realpath -e "$RECIPE_ROOT")" == "$RECIPE_ROOT_REAL" ]] &&
  [[ ! -L "$RECIPE_ROOT_REAL" && -f "$RECIPE_ROOT_REAL/.cairn-recipe2-root" && ! -L "$RECIPE_ROOT_REAL/.cairn-recipe2-root" ]] &&
  [[ "$(cat "$RECIPE_ROOT_REAL/.cairn-recipe2-root")" == "$RECIPE_ROOT_REAL" ]] &&
  [[ "${CAIRN_HOME:-}" == "$RECIPE_ROOT_REAL/cairn-home" && -d "$CAIRN_HOME" && ! -L "$CAIRN_HOME" && "$(realpath -e "$CAIRN_HOME")" == "$CAIRN_HOME" ]] &&
  [[ -d "$CAIRN_HOME/event-profiles" && ! -L "$CAIRN_HOME/event-profiles" && "$(realpath -e "$CAIRN_HOME/event-profiles")" == "$CAIRN_HOME/event-profiles" ]] &&
  [[ "${CAIRN_SOCKET:-}" == "$CAIRN_HOME/api.sock" && -S "$CAIRN_SOCKET" && ! -L "$CAIRN_SOCKET" && "$(realpath -e "$CAIRN_SOCKET")" == "$CAIRN_SOCKET" ]] &&
  [[ "${CAIRN_TOKEN_FILE:-}" == "$CAIRN_HOME/event-profiles/practice.token" && -f "$CAIRN_TOKEN_FILE" && ! -L "$CAIRN_TOKEN_FILE" && "$(realpath -e "$CAIRN_TOKEN_FILE")" == "$CAIRN_TOKEN_FILE" ]] &&
  [[ "${ORIGIN_REPO:-}" == "$RECIPE_ROOT_REAL/orchard-origin.git" && -d "$ORIGIN_REPO" && ! -L "$ORIGIN_REPO" && "$(realpath -e "$ORIGIN_REPO")" == "$ORIGIN_REPO" ]] &&
  [[ "${SEED_REPO:-}" == "$RECIPE_ROOT_REAL/orchard-seed" && -d "$SEED_REPO" && ! -L "$SEED_REPO" && "$(realpath -e "$SEED_REPO")" == "$SEED_REPO" ]] &&
  [[ "${IMPL_WT:-}" == "$RECIPE_ROOT_REAL/orchard-impl" && -d "$IMPL_WT" && ! -L "$IMPL_WT" && "$(realpath -e "$IMPL_WT")" == "$IMPL_WT" ]] &&
  [[ "${REVIEW_WT:-}" == "$RECIPE_ROOT_REAL/orchard-review" && -d "$REVIEW_WT" && ! -L "$REVIEW_WT" && "$(realpath -e "$REVIEW_WT")" == "$REVIEW_WT" ]] &&
  recipe2_check_git_env &&
  [[ "$(git -C "$IMPL_WT" remote get-url --push origin 2>/dev/null)" == "$ORIGIN_REPO" ]] &&
  [[ "$(git -C "$REVIEW_WT" remote get-url origin 2>/dev/null)" == "$ORIGIN_REPO" ]]
}
recipe2_check_config_file() {
  local mode="$1" cfg="$2" sock="$3" tok="$4" repo="$5"
  python3 -B - "$mode" "$cfg" "$sock" "$tok" "$repo" <<'PY'
import json, sys, tomllib
mode, path, sock, tok, repo = sys.argv[1:]
with open(path, "rb") as fh:
    doc = json.load(fh) if mode == "json" else tomllib.load(fh)
srv = doc["mcpServers"]["cairn"] if mode == "json" else doc["mcp_servers"]["cairn"]
args = srv["args"]
def vals(flag):
    return [args[i + 1] for i in range(len(args) - 1) if args[i] == flag]
if any(isinstance(a, str) and a.startswith(("--socket=", "--token-file=", "--repo=")) for a in args):
    sys.exit(1)
if vals("--socket") != [sock] or vals("--token-file") != [tok] or vals("--repo") != [repo]:
    sys.exit(1)
PY
}
recipe2_write_config() {
  local dest_dir="$1" dest_name="$2" mode="$3" out_var="$4"
  shift 4
  local dest="$dest_dir/$dest_name" tmp="" digest=""
  [[ -n "$dest_dir" && -d "$dest_dir" && ! -L "$dest_dir" ]] || return 1
  [[ "$(realpath -e "$dest_dir")" == "$dest_dir" ]] || return 1
  [[ ! -e "$dest" || ( -f "$dest" && ! -L "$dest" ) ]] || return 1
  tmp="$(mktemp "$dest_dir/.tmp.${dest_name}.XXXXXXXX")" || return 1
  if "$@" > "$tmp" &&
     recipe2_check_config_file "$mode" "$tmp" "$CAIRN_SOCKET" "$CAIRN_TOKEN_FILE" "$COLLECTION" &&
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
recipe2_check_configs() {
  recipe2_check_fixture &&
  [[ -n "${RECIPE2_CLAUDE_CONFIG_SHA256:-}" && -n "${RECIPE2_CODEX_CONFIG_SHA256:-}" ]] &&
  [[ -f "$RECIPE_ROOT_REAL/cairn-claude.json" && ! -L "$RECIPE_ROOT_REAL/cairn-claude.json" ]] &&
  [[ "$(realpath -e "$RECIPE_ROOT_REAL/cairn-claude.json")" == "$RECIPE_ROOT_REAL/cairn-claude.json" ]] &&
  [[ "$(sha256sum "$RECIPE_ROOT_REAL/cairn-claude.json" | awk '{print $1}')" == "$RECIPE2_CLAUDE_CONFIG_SHA256" ]] &&
  recipe2_check_config_file json "$RECIPE_ROOT_REAL/cairn-claude.json" "$CAIRN_SOCKET" "$CAIRN_TOKEN_FILE" "$COLLECTION" &&
  [[ -d "$RECIPE_ROOT_REAL/codex-home" && ! -L "$RECIPE_ROOT_REAL/codex-home" ]] &&
  [[ "$(realpath -e "$RECIPE_ROOT_REAL/codex-home")" == "$RECIPE_ROOT_REAL/codex-home" ]] &&
  [[ -f "$RECIPE_ROOT_REAL/codex-home/config.toml" && ! -L "$RECIPE_ROOT_REAL/codex-home/config.toml" ]] &&
  [[ "$(realpath -e "$RECIPE_ROOT_REAL/codex-home/config.toml")" == "$RECIPE_ROOT_REAL/codex-home/config.toml" ]] &&
  [[ "$(sha256sum "$RECIPE_ROOT_REAL/codex-home/config.toml" | awk '{print $1}')" == "$RECIPE2_CODEX_CONFIG_SHA256" ]] &&
  recipe2_check_config_file toml "$RECIPE_ROOT_REAL/codex-home/config.toml" "$CAIRN_SOCKET" "$CAIRN_TOKEN_FILE" "$COLLECTION"
}

if recipe2_check_clean_git_env &&
   umask 077 &&
   export PATH="$PWD/bin:$PATH" &&
   unset CAIRN_DATABASE_URL &&
   RECIPE_ROOT="/absolute/path/to/cairn-recipe2.XXXXXXXX" &&
   [[ ! -L "$RECIPE_ROOT" ]] &&
   RECIPE_ROOT_REAL="$(realpath -e "$RECIPE_ROOT")" &&
   RECIPE2_SETUP_FAILED=0 &&
   export RECIPE_ROOT="$RECIPE_ROOT_REAL" RECIPE_ROOT_REAL &&
   export CAIRN_HOME="$RECIPE_ROOT_REAL/cairn-home" &&
   export CAIRN_SOCKET="$CAIRN_HOME/api.sock" &&
   export CAIRN_TOKEN_FILE="$CAIRN_HOME/event-profiles/practice.token" &&
   export ORIGIN_REPO="$RECIPE_ROOT_REAL/orchard-origin.git" &&
   export SEED_REPO="$RECIPE_ROOT_REAL/orchard-seed" &&
   export IMPL_WT="$RECIPE_ROOT_REAL/orchard-impl" &&
   export REVIEW_WT="$RECIPE_ROOT_REAL/orchard-review" &&
   export COLLECTION="practice:orchard-review" &&
   export GIT_CONFIG_GLOBAL="$RECIPE_ROOT_REAL/gitconfig" &&
   export GIT_CONFIG_SYSTEM=/dev/null &&
   export GIT_CONFIG_NOSYSTEM=1 &&
   export GIT_TEMPLATE_DIR="$RECIPE_ROOT_REAL/git-template" &&
   export GIT_ALLOW_PROTOCOL=file &&
   recipe2_check_fixture &&
   [[ ! -e "$RECIPE_ROOT_REAL/codex-home" || ( -d "$RECIPE_ROOT_REAL/codex-home" && ! -L "$RECIPE_ROOT_REAL/codex-home" ) ]] &&
   install -d -m 0700 "$RECIPE_ROOT_REAL/codex-home"; then
  if recipe2_write_config "$RECIPE_ROOT_REAL" "cairn-claude.json" json RECIPE2_CLAUDE_CONFIG_SHA256 \
       cairn claude-config \
       --socket "$CAIRN_SOCKET" --token-file "$CAIRN_TOKEN_FILE" \
       --repo "$COLLECTION" --task orchard-review --run claude-impl \
       --client-harness claude --tool-profile compact/2 --messaging &&
     recipe2_write_config "$RECIPE_ROOT_REAL/codex-home" "config.toml" toml RECIPE2_CODEX_CONFIG_SHA256 \
       cairn codex-config \
       --socket "$CAIRN_SOCKET" --token-file "$CAIRN_TOKEN_FILE" \
       --repo "$COLLECTION" --codex-thread \
       --client-harness codex --tool-profile compact/2 --messaging &&
     recipe2_check_configs; then
    printf 'Configured %s\n' "$RECIPE_ROOT_REAL"
  else
    recipe2_unset_stale
    echo "Failed to generate valid client configs." >&2
  fi
else
  recipe2_unset_stale
  echo "Invalid practice root, marker, endpoint, or inherited GIT_* override; check RECIPE_ROOT." >&2
fi
# Keep credentials out of practice state; if the isolated Codex profile needs sign-in, verify guards first, then run:
# declare -F recipe2_check_configs >/dev/null && recipe2_check_configs && CODEX_HOME="$RECIPE_ROOT_REAL/codex-home" codex login
```

For manual practice without native hooks, register two distinct sessions with
separate bindings, native session IDs, and workspaces (`IMPL_AGENT` and
`REVIEW_AGENT`), and verify they resolve cleanly:

```sh
if declare -F recipe2_check_configs >/dev/null && recipe2_check_configs; then
  unset IMPL_AGENT IMPL_EXEC REVIEW_AGENT REVIEW_EXEC
  RECIPE2_MANUAL_SESSIONS_FAILED=1
  if reg_impl=$(cairn agents register --socket "$CAIRN_SOCKET" --token-file "$CAIRN_TOKEN_FILE" --repo "$COLLECTION" \
       --request-id "$(cat /proc/sys/kernel/random/uuid)" --binding practice-claude \
       --native-session "$(cat /proc/sys/kernel/random/uuid)" --harness claude \
       --project orchard --workspace "$IMPL_WT" --task "Implement UTC export" \
       --state busy --delivery-mode existing-session) &&
     IMPL_AGENT="$(jq -er .data.agent_id <<<"$reg_impl")" &&
     IMPL_EXEC="$(jq -er .data.execution_id <<<"$reg_impl")" &&
     reg_rev=$(cairn agents register --socket "$CAIRN_SOCKET" --token-file "$CAIRN_TOKEN_FILE" --repo "$COLLECTION" \
       --request-id "$(cat /proc/sys/kernel/random/uuid)" --binding practice-codex \
       --native-session "$(cat /proc/sys/kernel/random/uuid)" --harness codex \
       --project orchard --workspace "$REVIEW_WT" --task "Independent review" \
       --state idle --delivery-mode existing-session) &&
     REVIEW_AGENT="$(jq -er .data.agent_id <<<"$reg_rev")" &&
     REVIEW_EXEC="$(jq -er .data.execution_id <<<"$reg_rev")" &&
     [[ -n "$IMPL_AGENT" && -n "$IMPL_EXEC" && -n "$REVIEW_AGENT" && -n "$REVIEW_EXEC" ]]; then
    RECIPE2_MANUAL_SESSIONS_FAILED=0
    export IMPL_AGENT IMPL_EXEC REVIEW_AGENT REVIEW_EXEC
    printf 'IMPL=%s:%s\nREVIEW=%s:%s\n' "$IMPL_AGENT" "$IMPL_EXEC" "$REVIEW_AGENT" "$REVIEW_EXEC"
  else
    if [[ -n "${IMPL_AGENT:-}" && -n "${IMPL_EXEC:-}" ]]; then
      cairn agents leave --socket "$CAIRN_SOCKET" --token-file "$CAIRN_TOKEN_FILE" --agent-id "$IMPL_AGENT" --execution-id "$IMPL_EXEC" >/dev/null 2>&1
    fi
    unset IMPL_AGENT IMPL_EXEC REVIEW_AGENT REVIEW_EXEC
    echo "Session registration failed." >&2
  fi
else
  unset IMPL_AGENT IMPL_EXEC REVIEW_AGENT REVIEW_EXEC
  RECIPE2_MANUAL_SESSIONS_FAILED=1
  echo "Practice endpoint, marker, configs, or worktrees invalid." >&2
fi
```

Manual registrations expire after 90 seconds; after confirming
`recipe2_check_fixture`, send a heartbeat every 30 seconds from Terminal 2
when resolving live presence (`cairn agents heartbeat --socket "$CAIRN_SOCKET" --token-file "$CAIRN_TOKEN_FILE" --agent-id "$REVIEW_AGENT" --execution-id "$REVIEW_EXEC"`).
If your client already has native coordination hooks installed for that
profile, use the hook-supplied `agent_id`/`execution_id` and its supplied inbox
delivery commands—never claim another session's inbox or start a second
`cairn_inbox` / `cairn inbox next` consumer.

## 3. Round 1: implement with a seeded defect and catch it in review

Launch Claude Code in `$IMPL_WT` with `--strict-mcp-config`:

```sh
if declare -F recipe2_check_configs >/dev/null && recipe2_check_configs &&
   [[ "${RECIPE2_MANUAL_SESSIONS_FAILED:-0}" == "0" ]]; then
  (cd "$IMPL_WT" && claude --strict-mcp-config --mcp-config "$RECIPE_ROOT_REAL/cairn-claude.json")
else
  echo "Implementer worktree, marker, endpoint, or cairn-claude.json invalid." >&2
fi
```

Prompt Claude Code (keeping the deliberate `+02:00` bug in Round 1):

> Work only inside this worktree. Add `orchard_export.py` (`format_export_ts`)
> and `test_orchard_export.py` asserting UTC `Z` output, leaving a deliberate
> `+02:00` offset bug in `orchard_export.py`. Commit cleanly, run
> `git push origin HEAD:refs/heads/impl/utc-export`, and send a `cairn_send`
> request (`kind: "request"`, `shareable: true`, `to: "agent/<REVIEW_AGENT>"`,
> passing your manual `agent_id` and `execution_id`) with the exact
> `git rev-parse HEAD` SHA, `$REVIEW_WT`, and
> `python3 -B -m unittest discover -v -s . -p 'test_*.py'` command. Keep your
> `request_id` to retry safely.

Launch Codex in `$REVIEW_WT` with its isolated `$CODEX_HOME`:

```sh
if declare -F recipe2_check_configs >/dev/null && recipe2_check_configs &&
   [[ "${RECIPE2_MANUAL_SESSIONS_FAILED:-0}" == "0" ]]; then
  (cd "$REVIEW_WT" && CODEX_HOME="$RECIPE_ROOT_REAL/codex-home" codex)
else
  echo "Reviewer worktree, marker, endpoint, or isolated Codex config invalid." >&2
fi
```

Prompt Codex:

> Work read-only in `$REVIEW_WT`; never edit candidate files. Claim your Cairn
> inbox request (`cairn_inbox` using your manual `agent_id` and `execution_id`)
> and read its exact source. First check `git rev-parse HEAD` and
> `git status --porcelain` against the requested pinned SHA. When `HEAD` is on
> `$BASE_SHA` (`HEAD != <CANDIDATE_SHA>`), report the stale-revision mismatch,
> then `git fetch origin` and `git checkout --detach <CANDIDATE_SHA>`. Once
> clean at `<CANDIDATE_SHA>`, run
> `python3 -B -m unittest discover -v -s . -p 'test_*.py'` (verifying exit 1,
> `test_utc_z_format`, and non-zero test count) AND run an independent check
> against `format_export_ts` with your own non-UTC timestamp. Call
> `cairn_complete` with the exact SHA, command, and pass/fail details.

- **Expected evidence (rejection):** `cairn_complete` returns
  `delivery.state: "handled"`, `delivery.result` (`record_id`, `version`), and
  `reply_event_id` (with `reply_pending` absent/false). The result records
  `outcome: changes_required`, `<CANDIDATE_SHA>`, the failing assertion (`+02:00`
  vs `Z`), and the independent check failure.
- **Implementer verification:** Claude Code claims its reply (`cairn_inbox`),
  checks `causation_id` and the result `record_id`/`version` against the
  response body, and acknowledges it (`cairn_ack`).

## 4. Round 2: fix and independent re-verification

1. In Claude Code (`$IMPL_WT`), fix `orchard_export.py` to emit UTC `Z`, run
   `python3 -B -m unittest discover -v -s . -p 'test_*.py'`, commit `<FIXED_SHA>`, run
   `git push origin HEAD:refs/heads/impl/utc-export`, and call `cairn_send`
   with a fresh `request_id` pinning `<FIXED_SHA>`.
2. In Codex (`$REVIEW_WT`), claim and read the new request source, check out
   `<FIXED_SHA>`, confirm `git rev-parse HEAD == <FIXED_SHA>` and clean
   `git status --porcelain`, run `python3 -B -m unittest discover -v -s . -p 'test_*.py'` (`test_utc_z_format ... ok`,
   `Ran 1 test`, `OK`) plus your independent `format_export_ts` check, and
   complete via `cairn_complete` (`outcome: pass`, `<FIXED_SHA>`, test count).
3. In Claude Code, verify `causation_id`, result reference, and result body, then
   acknowledge via `cairn_ack`. The user or lead handles repository landing.

## 5. Grants, retries, and swaps

- **Inspect grants:** Check that `"$RECIPE_ROOT/codex-home/config.toml"`
  includes the 10 ordinary memory tools and the 7 session-inbox tools used in
  this recipe (`cairn_agents`, `cairn_send`, `cairn_inbox`, `cairn_ack`,
  `cairn_complete`, `cairn_renew`, `cairn_event_status`) matching
  `cairn mcp --messaging` `tools/list`. Neither MCP server enables
  `--documentarian`, and the practice profile is created without
  `--campaign-launcher`.
- **Retry without duplicate work:** For an uncertain `cairn_send`,
  `cairn_complete` (`reply_pending: true`), or CLI `cairn agent send --journal`,
  retry with the **exact same `request_id` (or `--journal`), `delivery_id`,
  `lease_id`, and body**. On `STALE_LEASE`, check `cairn_event_status` before
  acting. On `STALE_RESOLUTION` or `RECIPIENT_STOPPED`, refresh heartbeat/resolve
  or address `agent/<REVIEW_AGENT>` explicitly.
- **Swap implementer and reviewer:** Register Codex (`--workspace "$IMPL_WT"`)
  as implementer and Claude Code (`--workspace "$REVIEW_WT"`) as reviewer, then
  launch in the swapped worktrees:

  ```sh
  if declare -F recipe2_check_configs >/dev/null && recipe2_check_configs &&
     [[ "${RECIPE2_MANUAL_SESSIONS_FAILED:-0}" == "0" ]]; then
    if (cd "$IMPL_WT" && CODEX_HOME="$RECIPE_ROOT_REAL/codex-home" codex); then
      if recipe2_check_configs && [[ "${RECIPE2_MANUAL_SESSIONS_FAILED:-0}" == "0" ]]; then
        (cd "$REVIEW_WT" && claude --strict-mcp-config --mcp-config "$RECIPE_ROOT_REAL/cairn-claude.json")
      else
        echo "Swapped practice fixture or configs invalidated before Claude launch." >&2
      fi
    fi
  else
    echo "Swapped worktrees, marker, endpoint, or configs invalid." >&2
  fi
  ```

- **Optional documentarian step:** To add a campaign brief, use
  [campaign start](../../guides/campaign-start.md) with `--documentarian`.

## 6. Cleanup

1. Exit both practice client sessions.
2. In Terminal 2 (the shell holding `$IMPL_AGENT`, `$REVIEW_AGENT`,
   `$CAIRN_SOCKET`, and `$CAIRN_TOKEN_FILE`), wrap verification and `cairn agents leave`
   in one explicit `if ... then ... fi` block so any guard failure skips `leave`
   even when `errexit` is off:

   ```sh
   if [[ "${RECIPE2_SETUP_FAILED:-0}" == "0" && "${RECIPE2_MANUAL_SESSIONS_FAILED:-0}" == "0" ]] &&
      [[ -z "${CAIRN_DATABASE_URL:-}" && -n "${RECIPE_ROOT:-}" && -n "${RECIPE_ROOT_REAL:-}" ]] &&
      [[ ! -L "$RECIPE_ROOT" && -d "$RECIPE_ROOT" && "$(realpath -e "$RECIPE_ROOT")" == "$RECIPE_ROOT_REAL" ]] &&
      [[ ! -L "$RECIPE_ROOT_REAL" && -f "$RECIPE_ROOT_REAL/.cairn-recipe2-root" && ! -L "$RECIPE_ROOT_REAL/.cairn-recipe2-root" ]] &&
      [[ "$(cat "$RECIPE_ROOT_REAL/.cairn-recipe2-root")" == "$RECIPE_ROOT_REAL" ]] &&
      [[ "${CAIRN_HOME:-}" == "$RECIPE_ROOT_REAL/cairn-home" && -d "$CAIRN_HOME" && ! -L "$CAIRN_HOME" && "$(realpath -e "$CAIRN_HOME")" == "$RECIPE_ROOT_REAL/cairn-home" ]] &&
      [[ -d "$CAIRN_HOME/event-profiles" && ! -L "$CAIRN_HOME/event-profiles" && "$(realpath -e "$CAIRN_HOME/event-profiles")" == "$RECIPE_ROOT_REAL/cairn-home/event-profiles" ]] &&
      [[ "${CAIRN_SOCKET:-}" == "$RECIPE_ROOT_REAL/cairn-home/api.sock" && -S "$CAIRN_SOCKET" && ! -L "$CAIRN_SOCKET" && "$(realpath -e "$CAIRN_SOCKET")" == "$RECIPE_ROOT_REAL/cairn-home/api.sock" ]] &&
      [[ "${CAIRN_TOKEN_FILE:-}" == "$RECIPE_ROOT_REAL/cairn-home/event-profiles/practice.token" && -f "$CAIRN_TOKEN_FILE" && ! -L "$CAIRN_TOKEN_FILE" && "$(realpath -e "$CAIRN_TOKEN_FILE")" == "$RECIPE_ROOT_REAL/cairn-home/event-profiles/practice.token" ]] &&
      [[ -n "${IMPL_AGENT:-}" && -n "${IMPL_EXEC:-}" && -n "${REVIEW_AGENT:-}" && -n "${REVIEW_EXEC:-}" ]]; then
     if cairn agents leave --socket "$CAIRN_SOCKET" --token-file "$CAIRN_TOKEN_FILE" --agent-id "$IMPL_AGENT" --execution-id "$IMPL_EXEC"; then
       cairn agents leave --socket "$CAIRN_SOCKET" --token-file "$CAIRN_TOKEN_FILE" --agent-id "$REVIEW_AGENT" --execution-id "$REVIEW_EXEC"
     fi
   else
     echo "Session leave guard failed; skipping." >&2
   fi
   ```

3. In Terminal 1 (the shell owning `$RECIPE_ROOT`, `$RECIPE_ROOT_REAL`,
   `$CAIRN_HOME`, `$SEED_REPO`, `$IMPL_WT`, and `$REVIEW_WT`), press `Ctrl-C` to
   stop `cairn serve`. Guard every path, marker, and unset `CAIRN_DATABASE_URL`
   in one `if ... then ... fi` block before running `cairn store stop`, and
   preserve state on any guard, stop, or worktree-removal failure:

   ```sh
   if [[ -z "${CAIRN_DATABASE_URL:-}" && -n "${RECIPE_ROOT:-}" && -n "${RECIPE_ROOT_REAL:-}" && -n "${CAIRN_HOME:-}" && -n "${SEED_REPO:-}" && -n "${IMPL_WT:-}" && -n "${REVIEW_WT:-}" ]] &&
      [[ -z "${GIT_DIR:-}${GIT_WORK_TREE:-}${GIT_INDEX_FILE:-}${GIT_OBJECT_DIRECTORY:-}${GIT_ALTERNATE_OBJECT_DIRECTORIES:-}${GIT_COMMON_DIR:-}${GIT_CONFIG:-}${GIT_CONFIG_PARAMETERS:-}${GIT_CONFIG_COUNT:-}${GIT_EXEC_PATH:-}${GIT_SSH_COMMAND:-}" ]] &&
      [[ "${GIT_CONFIG_GLOBAL:-}" == "$RECIPE_ROOT_REAL/gitconfig" && "${GIT_CONFIG_SYSTEM:-}" == "/dev/null" && "${GIT_CONFIG_NOSYSTEM:-}" == "1" && "${GIT_TEMPLATE_DIR:-}" == "$RECIPE_ROOT_REAL/git-template" && "${GIT_ALLOW_PROTOCOL:-}" == "file" ]] &&
      [[ ! -L "$RECIPE_ROOT" && ! -L "$CAIRN_HOME" && ! -L "$SEED_REPO" && ! -L "$IMPL_WT" && ! -L "$REVIEW_WT" ]] &&
      [[ -f "$RECIPE_ROOT/.cairn-recipe2-root" && ! -L "$RECIPE_ROOT/.cairn-recipe2-root" ]] &&
      [[ "$(realpath -e "$RECIPE_ROOT")" == "$RECIPE_ROOT_REAL" && "$(cat "$RECIPE_ROOT/.cairn-recipe2-root")" == "$RECIPE_ROOT_REAL" ]] &&
      [[ "$(realpath -e "$CAIRN_HOME")" == "$RECIPE_ROOT_REAL/cairn-home" ]] &&
      [[ ! -e "$CAIRN_HOME/event-profiles" || ( -d "$CAIRN_HOME/event-profiles" && ! -L "$CAIRN_HOME/event-profiles" && "$(realpath -e "$CAIRN_HOME/event-profiles")" == "$RECIPE_ROOT_REAL/cairn-home/event-profiles" ) ]] &&
      [[ "$(realpath -e "$SEED_REPO")" == "$RECIPE_ROOT_REAL/orchard-seed" ]] &&
      [[ "$(realpath -e "$IMPL_WT")" == "$RECIPE_ROOT_REAL/orchard-impl" ]] &&
      [[ "$(realpath -e "$REVIEW_WT")" == "$RECIPE_ROOT_REAL/orchard-review" ]]; then
     if CAIRN_HOME="$RECIPE_ROOT_REAL/cairn-home" cairn store stop; then
       if git -C "$SEED_REPO" worktree remove "$IMPL_WT" && git -C "$SEED_REPO" worktree remove "$REVIEW_WT"; then
         rm -rf -- "$RECIPE_ROOT_REAL"
       else
         echo "Worktree removal failed; preserving $RECIPE_ROOT_REAL" >&2
       fi
     else
       echo "cairn store stop failed; preserving $RECIPE_ROOT_REAL" >&2
     fi
   else
     echo "Fixture guard failed; preserving state." >&2
   fi
   ```
