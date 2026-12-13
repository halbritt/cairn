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
require Bash 4.4+, Go 1.25+, `git`, `jq`, PostgreSQL 16+ with `pgvector`, GNU
coreutils (`realpath`, `sha256sum`, `mktemp`), and Python 3.11+ with `tomllib`
for both manual verification and the automated script, and refuse inherited Git
overrides (`GIT_DIR`, `GIT_WORK_TREE`, `GIT_INDEX_FILE`,
`GIT_OBJECT_DIRECTORY`, `GIT_ALTERNATE_OBJECT_DIRECTORIES`, `GIT_COMMON_DIR`,
`GIT_CONFIG`, `GIT_CONFIG_GLOBAL`, `GIT_CONFIG_SYSTEM`, `GIT_CONFIG_NOSYSTEM`,
`GIT_CONFIG_PARAMETERS`, `GIT_CONFIG_COUNT`, `GIT_TEMPLATE_DIR`,
`GIT_EXEC_PATH`, `GIT_ALLOW_PROTOCOL`, `GIT_SSH_COMMAND`) before isolating
user/system Git config, hooks, templates, and file-only transport. Shared
fail-closed helpers live in [recipe-guards.sh](../../../examples/recipes/recipe-guards.sh).
In Terminal 1 (with `bin/cairn` built via `make build`), set up the isolated
Git fixture, bare origin, worktrees, and disposable store, then start
`cairn serve`:

```sh
if [[ -f "$PWD/examples/recipes/recipe-guards.sh" && ! -L "$PWD/examples/recipes/recipe-guards.sh" ]] &&
   source "$PWD/examples/recipes/recipe-guards.sh" &&
   ! recipe2_check_clean_git_env; then
  echo "Unset inherited GIT_* overrides before running this recipe." >&2
elif declare -F recipe2_check_git_fixture >/dev/null; then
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
  recipe2_check_git_fixture &&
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
if [[ -n "${IMPL_AGENT:-}${IMPL_EXEC:-}${REVIEW_AGENT:-}${REVIEW_EXEC:-}" ]]; then
  echo "Unresolved session IDs remain (IMPL=${IMPL_AGENT:-none}:${IMPL_EXEC:-none} REVIEW=${REVIEW_AGENT:-none}:${REVIEW_EXEC:-none}); preserve fixture context and reconcile via recipe2_leave_sessions." >&2
elif [[ -f "$PWD/examples/recipes/recipe-guards.sh" && ! -L "$PWD/examples/recipes/recipe-guards.sh" ]] &&
     source "$PWD/examples/recipes/recipe-guards.sh" &&
     recipe2_check_clean_git_env; then
  if umask 077 &&
     export PATH="$PWD/bin:$PATH" &&
     unset CAIRN_DATABASE_URL &&
     RECIPE_ROOT="/absolute/path/to/cairn-recipe2.XXXXXXXX" &&
     [[ ! -L "$RECIPE_ROOT" ]] &&
     RECIPE_ROOT_REAL="$(realpath -e "$RECIPE_ROOT")" &&
     RECIPE2_SETUP_FAILED=0 &&
     RECIPE2_OWNED_GIT_ENV=1 &&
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
     install -d -m 0700 "$RECIPE_ROOT_REAL/codex-home" &&
     recipe_write_config "$RECIPE_ROOT_REAL" "cairn-claude.json" json \
       "$CAIRN_SOCKET" "$CAIRN_TOKEN_FILE" "$COLLECTION" 1 "orchard-review" "claude-impl" RECIPE2_CLAUDE_CONFIG_SHA256 \
       cairn claude-config \
       --socket "$CAIRN_SOCKET" --token-file "$CAIRN_TOKEN_FILE" \
       --repo "$COLLECTION" --task orchard-review --run claude-impl \
       --client-harness claude --tool-profile compact/2 --messaging &&
     recipe_write_config "$RECIPE_ROOT_REAL/codex-home" "config.toml" toml \
       "$CAIRN_SOCKET" "$CAIRN_TOKEN_FILE" "$COLLECTION" 1 "" "" RECIPE2_CODEX_CONFIG_SHA256 \
       cairn codex-config \
       --socket "$CAIRN_SOCKET" --token-file "$CAIRN_TOKEN_FILE" \
       --repo "$COLLECTION" --codex-thread \
       --client-harness codex --tool-profile compact/2 --messaging &&
     recipe2_check_configs; then
    unset RECIPE2_OWNED_GIT_ENV
    printf 'Configured %s\n' "$RECIPE_ROOT_REAL"
  else
    recipe2_unset_owned_setup
    echo "Practice setup or config generation failed; retry here or in a fresh Terminal 2." >&2
  fi
else
  declare -F recipe2_unset_owned_setup >/dev/null && recipe2_unset_owned_setup
  echo "Invalid recipe-guards.sh or inherited GIT_* override; unset overrides or use a fresh Terminal 2." >&2
fi
# Keep credentials out of practice state; if the isolated Codex profile needs sign-in, verify guards first, then run:
# declare -F recipe2_check_configs >/dev/null && recipe2_check_configs && CODEX_HOME="$RECIPE_ROOT_REAL/codex-home" codex login
```

For manual practice without native hooks, register two distinct sessions with
separate bindings, native session IDs, and workspaces (`IMPL_AGENT` and
`REVIEW_AGENT`), and verify they resolve cleanly:

```sh
if declare -F recipe2_register_sessions >/dev/null; then
  recipe2_register_sessions
else
  echo "Terminal 2 setup or recipe-guards.sh missing." >&2
fi
```

Manual registrations expire after 90 seconds; run
`recipe2_heartbeat_reviewer` (which validates the fixture and endpoint immediately
before sending `cairn agents heartbeat --socket "$CAIRN_SOCKET" --token-file "$CAIRN_TOKEN_FILE" --agent-id "$REVIEW_AGENT" --execution-id "$REVIEW_EXEC"`) every 30 seconds from Terminal 2 when resolving live presence.
On partial registration failure or uncertainty, any active session IDs remain in
`$IMPL_AGENT`/`$IMPL_EXEC` and `$REVIEW_AGENT`/`$REVIEW_EXEC` so you can inspect
and reconcile them with `recipe2_leave_sessions` after verifying the fixture.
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
  includes only `[mcp_servers.cairn]`, the expected executable/argv, and the
  10 ordinary memory tools plus the 7 session-inbox tools used in this recipe
  (`cairn_agents`, `cairn_send`, `cairn_inbox`, `cairn_ack`, `cairn_complete`,
  `cairn_renew`, `cairn_event_status`; `cairn_campaign` may also appear when
  campaign coordination is built into `codex-config`). `recipe2_check_configs`
  enforces this schema and saved SHA-256 digest while rejecting extra servers,
  changed arguments, duplicates, and editorial tools (`--documentarian`,
  `--campaign-launcher`).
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
   `$CAIRN_SOCKET`, and `$CAIRN_TOKEN_FILE`), revalidate the marked root,
   canonical socket, and token immediately before each `cairn agents leave`
   call, keeping any un-left session IDs for reconciliation if a guard or leave
   fails:

   ```sh
   if declare -F recipe2_leave_sessions >/dev/null; then
     recipe2_leave_sessions
   else
     echo "Session leave guard missing; preserving session IDs for reconciliation." >&2
   fi
   ```

3. In Terminal 1 (the shell owning `$RECIPE_ROOT`, `$RECIPE_ROOT_REAL`,
   `$CAIRN_HOME`, `$SEED_REPO`, `$IMPL_WT`, and `$REVIEW_WT`), press `Ctrl-C` to
   stop `cairn serve`. Preflight paths, markers, effective Git fixture settings,
   clean/unlocked worktree state for both worktrees (or verified already-removed
   unregistered owned worktrees during recovery), and unset
   `CAIRN_DATABASE_URL` before running `cairn store stop`, preserving state on
   any guard, stop, dirty-worktree, or worktree-removal failure:

   ```sh
   if declare -F recipe2_cleanup_terminal1 >/dev/null; then
     recipe2_cleanup_terminal1
   else
     echo "Fixture guard missing; preserving state." >&2
   fi
   ```
