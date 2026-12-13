# Recipe: Claude Code implementer to independent Codex reviewer

Have Claude Code implement a change in an isolated externally prepared worktree,
send a pinned-commit review request through Cairn, and have a distinct Codex
session independently verify that exact commit in a separate externally prepared
worktree, catching a seeded defect before verifying the fix.

- **Runnable local script:** [02-worktree-review.sh](../../../examples/recipes/02-worktree-review.sh)
- **Coordination references:** [session coordination](../session-coordination.md),
  [agent sessions](../../agent-sessions.md), [quickstart](../../quickstart.md)
- **Live qualification status:** Scripted checks verify the disposable store,
  isolated worktrees, `--messaging` configs, session registration, idempotent
  retries, stale-commit and seeded-defect catches, completion, causal reply,
  and cleanup. End-to-end live Claude Code and Codex model runs remain pending
  separate lead qualification after `C01`, `C02`, `C16`, and `A09`.

## Duties and grants

| Actor | Duties | Grants and boundaries |
| --- | --- | --- |
| User / lead | Create the isolated worktrees, start the practice store and API, supply config/session UUIDs, integrate verified commits, and run cleanup. | Owns Git branches, `git worktree` lifecycle, landing, and `$CAIRN_HOME`. |
| Claude Code (implementer) | Edit and test only inside `$IMPL_WT`, commit cleanly, push to the local bare origin, send the pinned-SHA request (`cairn_send`), and acknowledge replies (`cairn_ack`). | Ordinary `hosted` profile for `$COLLECTION` with `--messaging` (17 tools: 10 memory + 7 messaging; no `--documentarian`, no `--campaign-launcher`). Registered as its own session (`IMPL_AGENT` / `IMPL_EXEC`). |
| Codex (independent reviewer) | Verify `HEAD` matches the exact requested SHA and `$REVIEW_WT` is clean, run tests without editing candidate code, report defects or pass via `cairn_complete`. | Same `hosted` collection with `--messaging` and its own distinct session (`REVIEW_AGENT` / `REVIEW_EXEC`). Never modifies `$IMPL_WT` or lands commits. |
| Cairn (`serve`, `mcp`, PostgreSQL) | Store task-scoped request sources, deliver events, enforce lease/idempotency/resolution checks, and link causal responses (`causation_id`). | Never creates Git worktrees, never launches harnesses, never merges code, and never verifies test truth. |

## 1. Prepare the disposable Orchard repository and worktrees

Place all temporary repositories and worktrees under `$HOME/.cache` (never `/tmp`,
where `systemd-tmpfiles-clean` removes aged files). Keep the reviewer's
worktree separate from the implementer's worktree:

```sh
mkdir -p "$HOME/.cache"
export RECIPE_ROOT
RECIPE_ROOT="$(mktemp -d "$HOME/.cache/cairn-recipe2.XXXXXXXX")"
export ORIGIN_REPO="$RECIPE_ROOT/orchard-origin.git"
export SEED_REPO="$RECIPE_ROOT/orchard-seed"
export IMPL_WT="$RECIPE_ROOT/orchard-impl"
export REVIEW_WT="$RECIPE_ROOT/orchard-review"

git init --bare -q "$ORIGIN_REPO"
git clone -q "$ORIGIN_REPO" "$SEED_REPO"
git -C "$SEED_REPO" config user.name "Orchard Practice"
git -C "$SEED_REPO" config user.email "practice@orchard.example"
cat <<'EOF' > "$SEED_REPO/README.md"
# Orchard disposable fixture
EOF
printf '__pycache__/\n*.pyc\n' > "$SEED_REPO/.gitignore"
git -C "$SEED_REPO" add README.md .gitignore
git -C "$SEED_REPO" commit -q -m "Initial Orchard fixture"
git -C "$SEED_REPO" push -q -u origin HEAD:main
export BASE_SHA
BASE_SHA="$(git -C "$SEED_REPO" rev-parse HEAD)"

git -C "$SEED_REPO" worktree add -q -b impl/utc-export "$IMPL_WT" "$BASE_SHA"
git -C "$SEED_REPO" worktree add -q --detach "$REVIEW_WT" "$BASE_SHA"
```

## 2. Start the practice store and `--messaging` configs

In Terminal 1, start the disposable store and API:

```sh
export PATH="$PWD/bin:$PATH"
export CAIRN_HOME="$RECIPE_ROOT/cairn-home"
unset CAIRN_DATABASE_URL
export COLLECTION="practice:orchard-review"

cairn store init
cairn profile create --name practice --repo "$COLLECTION" --destination hosted
cairn serve
```

In Terminal 2, generate both `--messaging` configs (keep generated files in
`$RECIPE_ROOT` without altering `$HOME/.claude` or production configs):

```sh
export PATH="$PWD/bin:$PATH"
export CAIRN_SOCKET="$CAIRN_HOME/api.sock"
export CAIRN_TOKEN_FILE="$CAIRN_HOME/event-profiles/practice.token"
export COLLECTION="practice:orchard-review"

cairn claude-config \
  --socket "$CAIRN_SOCKET" --token-file "$CAIRN_TOKEN_FILE" \
  --repo "$COLLECTION" --task orchard-review --run claude-impl \
  --client-harness claude --tool-profile compact/2 --messaging > "$RECIPE_ROOT/cairn-claude.json"

cairn codex-config \
  --socket "$CAIRN_SOCKET" --token-file "$CAIRN_TOKEN_FILE" \
  --repo "$COLLECTION" --codex-thread \
  --client-harness codex --tool-profile compact/2 --messaging > "$RECIPE_ROOT/codex-cairn.toml"
```

For manual practice without host coordination hooks, register one session for
each client (`--workspace "$IMPL_WT"` for Claude Code, `--workspace "$REVIEW_WT"`
for Codex), or configure [native presence hooks](../../agent-sessions.md#native-presence-adapters).
Keep the returned `agent_id` and `execution_id` pairs (`IMPL_AGENT` / `IMPL_EXEC`
and `REVIEW_AGENT` / `REVIEW_EXEC`). Manual registrations expire after 90
seconds unless refreshed with `cairn agents heartbeat` or addressed directly by
inbox (`agent/$REVIEW_AGENT`).

## 3. Round 1: implement with a seeded defect and catch it in review

Launch Claude Code in `$IMPL_WT` with `--mcp-config "$RECIPE_ROOT/cairn-claude.json"`
and run this prompt (for a seeded defect test, intentionally keep the export
offset wrong on the first commit):

> Work only inside this worktree. Add `orchard_export.py` and `test_orchard_export.py`
> testing UTC `Z` export formatting, with a deliberate `+02:00` bug in
> `orchard_export.py` so the test fails. Commit cleanly, push `HEAD` to
> `origin`, and call `cairn_send` (`kind: "request"`, `shareable: true`,
> `to: "agent/<REVIEW_AGENT>"`, using `agent_id` and `execution_id`) pinning
> the exact `git rev-parse HEAD` SHA, `$REVIEW_WT`, and `python3 -m unittest`
> command.

If `cairn_send` returns an uncertain result, retry with the **exact same
`request_id` UUID and identical arguments** (or, via CLI, `cairn agent send`
with the same `--journal` path and stdin). Cairn returns the existing `event_id`
without creating a second event or duplicate inbox item.

### Reviewer negative case A: stale revision caught before testing

Start a distinct Codex session in `$REVIEW_WT` with the generated `[mcp_servers.cairn]`
configuration and send this prompt:

> Work read-only in `$REVIEW_WT`; never edit candidate files. Claim your Cairn
> inbox request (`cairn_inbox` with your `agent_id` and `execution_id`, or use
> native inbox context). Check `git rev-parse HEAD` and `git status --porcelain`
> against the requested pinned commit SHA BEFORE running tests. If `HEAD` does
> not match the pinned SHA, stop, report the mismatch, then `git fetch origin`
> and `git checkout --detach <PINNED_SHA>`. Only once `HEAD` matches and the
> worktree is clean, run the requested test command and complete the request
> (`cairn_complete`) with the exact SHA, command, and pass/fail evidence.

Because `$REVIEW_WT` starts on `$BASE_SHA`, Codex first observes
`HEAD != <CANDIDATE_SHA>` and refuses to run tests against stale code until it
checks out `<CANDIDATE_SHA>`.

### Reviewer negative case B: seeded defect caught at `<CANDIDATE_SHA>`

At clean `<CANDIDATE_SHA>`, `python3 -m unittest` fails on the `+02:00` vs `Z`
assertion. Codex calls `cairn_complete` (which saves the result note, marks the
delivery `handled`, and publishes a causal `response` with `causation_id` set to
the request's `event_id`):

- **Expected evidence (rejection):** `outcome: changes_required`, exact
  `commit: <CANDIDATE_SHA>`, clean `git status --porcelain`, failing test name
  and assertion diff, and `reply_committed: true`.
- **Implementer acknowledgment:** Claude Code inspects the reply (`cairn_inbox`
  or native delivery) and acknowledges it with `cairn_ack` (`handled`).

## 4. Round 2: fix and independent re-verification

1. In Claude Code (`$IMPL_WT`), fix `orchard_export.py` to format UTC (`Z`), run
   `python3 -m unittest`, commit `<FIXED_SHA>`, push to `origin`, and call
   `cairn_send` with a **fresh** `request_id` pinning `<FIXED_SHA>`.
2. In Codex (`$REVIEW_WT`), claim the new request, fetch and detach to
   `<FIXED_SHA>`, confirm `git rev-parse HEAD` equals `<FIXED_SHA>` and
   `git status --porcelain` is empty, run `python3 -m unittest`, and call
   `cairn_complete` with `outcome: pass`, exact `<FIXED_SHA>`, and test counts.
3. In Claude Code, read the reply (`cairn_inbox` / `cairn_event_status`) and
   acknowledge it (`cairn_ack`). The user or lead handles landing in the
   repository.

## 5. Failure and retry rules

- **Uncertain `cairn_complete`:** If `cairn_complete` drops or returns
  `reply_pending: true`, retry with the **exact same `request_id`, `delivery_id`,
  `lease_id`, and `body`** so Cairn reuses the saved result without repeating
  the write.
- **`STALE_LEASE`:** Reconcile `cairn_event_status` before claiming or
  retrying; never start a second worker for an already-completed request.
- **`STALE_RESOLUTION` / `RECIPIENT_STOPPED`:** Re-check presence (`cairn_agents`),
  or address the stable inbox `agent/<UUID>` when an offline wait is intended.

## 6. Swaps

- **Swap implementer and reviewer:** Have Codex implement in `$IMPL_WT` and a
  fresh Claude Code session verify in `$REVIEW_WT` using the same `--messaging`
  grants and pinned-commit check.
- **Add a third documentarian / campaign brief step:** Enroll a full four-role
  team with [campaign start](../../guides/campaign-start.md) (requires
  `--documentarian` on `cairn mcp` and an enrolled documentarian session).

## 7. Cleanup

1. Exit both client sessions and revert any temporary `[mcp_servers.cairn]`
   entry from your Codex configuration.
2. Mark both practice sessions stopped, stop `cairn serve` (`Ctrl-C` in
   Terminal 1), and remove the worktrees, store, and temp root:

   ```sh
   cairn agents leave --token-file "$CAIRN_TOKEN_FILE" --agent-id "$IMPL_AGENT" --execution-id "$IMPL_EXEC"
   cairn agents leave --token-file "$CAIRN_TOKEN_FILE" --agent-id "$REVIEW_AGENT" --execution-id "$REVIEW_EXEC"
   cairn store stop
   git -C "$SEED_REPO" worktree remove "$IMPL_WT"
   git -C "$SEED_REPO" worktree remove "$REVIEW_WT"
   rm -rf -- "$RECIPE_ROOT"
   ```
