# Recipe: Claude Code decision to fresh Codex recall

Save a shareable decision in Claude Code and retrieve its exact `record_id`,
`version`, and full body in a fresh Codex session, including recovery from a
wrong-collection failure.

- **Runnable local script:** [01-decision-recall.sh](../../../examples/recipes/01-decision-recall.sh)
- **Manual store setup:** [quickstart](../../quickstart.md)
- **Live qualification status:** Scripted stdio MCP and CLI checks run locally on
  disposable state. End-to-end verification with live Claude Code and Codex
  model sessions is pending separate lead qualification after `C01`, `C02`,
  `C16`, and `A09`.

## Duties and grants

| Actor | Duties | Grants and boundaries |
| --- | --- | --- |
| User | Start the disposable store and API, generate client configs, launch fresh sessions, check IDs/versions, and run cleanup. | Owns `$CAIRN_HOME` and client config files. Never mixes practice tokens with operational stores. |
| Claude Code (writer) | Verify connection (`cairn_client_info`) and save one shareable Orchard decision via `cairn_remember`. | Uses an ordinary `hosted` profile scoped to `$COLLECTION` with `--tool-profile compact/2` (10 memory tools; no `--messaging`, no `--documentarian`, no `--campaign-launcher`). |
| Codex (fresh reader) | Start with no prior thread history, search by project/terms (`cairn_search`), and pull the whole note (`cairn_pull`). | Same `hosted` collection access (`$COLLECTION`). Cannot read `shareable: false` notes or records in other collections. |
| Cairn (`serve`, `mcp`, PostgreSQL) | Enforce profile collection/destination access, persist immutable note versions, issue bounded receipts, and check idempotency. | Never starts client sessions, never copies notes across collections, and never certifies claim truth. |

## 1. Manual practice setup

From a clean Cairn checkout after `make build`, start a disposable PostgreSQL
cluster and API under `$HOME/.cache`. Keep the API running in Terminal 1:

```sh
export PATH="$PWD/bin:$PATH"
mkdir -p "$HOME/.cache"
export CAIRN_HOME
CAIRN_HOME="$(mktemp -d "$HOME/.cache/cairn-recipe1.XXXXXXXX")"
unset CAIRN_DATABASE_URL

export COLLECTION="practice:orchard"
cairn store init
cairn profile create --name practice --repo "$COLLECTION" --destination hosted
printf 'CAIRN_HOME=%s\n' "$CAIRN_HOME"
cairn serve
```

In Terminal 2, set the shared connection variables for this practice store:

```sh
export PATH="$PWD/bin:$PATH"
export CAIRN_HOME="/absolute/path/to/cairn-recipe1.XXXXXXXX"
export CAIRN_SOCKET="$CAIRN_HOME/api.sock"
export CAIRN_TOKEN_FILE="$CAIRN_HOME/event-profiles/practice.token"
export COLLECTION="practice:orchard"
export WORK_DIR
WORK_DIR="$(mktemp -d "$HOME/.cache/cairn-recipe1-work.XXXXXXXX")"
```

## 2. Save a decision in Claude Code

Generate a standalone MCP config JSON file without altering your user-level
Claude configuration, then launch Claude Code in an empty scratch directory:

```sh
cairn claude-config \
  --socket "$CAIRN_SOCKET" \
  --token-file "$CAIRN_TOKEN_FILE" \
  --repo "$COLLECTION" \
  --task orchard-practice \
  --run claude-write \
  --client-harness claude \
  --tool-profile compact/2 > "$WORK_DIR/cairn-claude.json"

(cd "$WORK_DIR" && claude --mcp-config "$WORK_DIR/cairn-claude.json")
```

Send this prompt to Claude Code (with synthetic Orchard data safe for a hosted
model):

> Call `cairn_client_info` first and confirm `api.state` is `available`. Then
> save a shareable `decision` note in Cairn for Orchard: "Orchard CSV exports
> must format all timestamps in UTC (RFC 3339 `Z`) so comparisons across time
> zones stay consistent." Return the exact `record_id`, `version`, and the
> `request_id` you used.

### Expected evidence (write)

- `cairn_client_info` reports `"api": {"state": "available", ...}`.
- `cairn_remember` returns `record_id`, `version: 1`, `scope.repo: "practice:orchard"`,
  and `sensitivity: "shareable"`.
- Retain `record_id`, `version`, and `request_id` out of band for verification.

### Retry without duplicate work

If the `cairn_remember` response times out or drops before you read it, retry
with the **exact same `request_id` UUID and identical arguments**:

```json
{
  "request_id": "11111111-2222-4333-8444-555555555555",
  "body": "Orchard CSV exports must format all timestamps in UTC (RFC 3339 Z) so comparisons across time zones stay consistent.",
  "kind": "decision",
  "scope": "repository",
  "shareable": true
}
```

Cairn's idempotency lock returns the already-committed `record_id` and `version`
without creating a second record. Changing `body` or flags under the same
`request_id` refuses with `IDEMPOTENCY_CONFLICT`.

## 3. Negative case: wrong-collection failure and diagnosis

Before testing positive recall, reproduce a wrong-collection configuration so you
can recognize both failure modes:

1. **Mismatched `--repo` against the provisioned profile (`AUTHORITY_DENIED`):**
   Generate a Codex block pointing at `practice:wrong-collection` while keeping
   `practice.token` (which is bound to `practice:orchard`):

   ```sh
   cairn codex-config \
     --socket "$CAIRN_SOCKET" \
     --token-file "$CAIRN_TOKEN_FILE" \
     --repo "practice:wrong-collection" \
     --codex-thread \
     --client-harness codex \
     --tool-profile compact/2 > "$WORK_DIR/codex-wrong-repo.toml"
   ```

   If a Codex session launches with this `[mcp_servers.cairn]` block,
   `cairn_client_info` shows the API is reachable (`api.state: available`), but
   `cairn_search` refuses with `AUTHORITY_DENIED` because `practice.token` is
   only authorized for `practice:orchard`.

2. **Isolated second profile (`empty index`):** If the API has a second profile
   bound to `practice:wrong-collection`, `cairn_search` succeeds with
   `index: []` and never returns the Orchard note saved in `practice:orchard`.

To diagnose either case, run `cairn_client_info` or the CLI probe with the same
socket and token, and verify `--repo` matches the profile in
`$CAIRN_HOME/identities.json`:

```sh
cairn agent --socket "$CAIRN_SOCKET" --token-file "$CAIRN_TOKEN_FILE" version
```

## 4. Positive recall in fresh Codex

Generate the matching Codex configuration for `practice:orchard`:

```sh
cairn codex-config \
  --socket "$CAIRN_SOCKET" \
  --token-file "$CAIRN_TOKEN_FILE" \
  --repo "$COLLECTION" \
  --codex-thread \
  --client-harness codex \
  --tool-profile compact/2 > "$WORK_DIR/codex-cairn.toml"
```

Back up your target Codex config file (for example `$HOME/.codex/config.toml`)
before merging the `[mcp_servers.cairn]` block, or inspect any existing
`[mcp_servers.cairn]` stanza first. Start a **fresh** Codex session in an empty
directory with no prior conversation, no pasted `record_id`, and no local file
containing the answer:

> Which timestamp format must Orchard CSV exports use, and why? Search Cairn
> (`cairn_search`), pull the full matching note with its `pull_arguments`
> (`cairn_pull`), and report the full body, `record_id`, and `version`.

### Expected evidence (fresh recall)

- `cairn_search` returns a preview in `index` containing `pull_arguments`
  (`request_id`, `receipt_id`, `handle`).
- `cairn_pull` returns the complete `selection.record` whose `record_id`,
  `version`, and full `body` exactly match the decision saved in Claude Code.
- A preview without `cairn_pull` is not sufficient evidence of the full decision.

## 5. Swaps

- **Reverse direction (Codex writes, Claude Code recalls):** Save the
  decision in Codex using `cairn_remember` (`shareable: true`), then launch a
  fresh Claude Code session with a new `--run claude-read` label in
  `cairn claude-config` and run the recall prompt there.
- **Swap client:** Replace either side with OpenCode, Agy, Hermes, or Muse
  using the generators or guides listed in
  [connect your client](../../mcp/overview.md#choose-your-client). All clients
  must point at the same `$CAIRN_SOCKET`, an authorized token for `$COLLECTION`,
  and the exact same `--repo` string.
- **Swap destination (`local` vs `hosted`):** A profile created with
  `--destination local` keeps notes restricted to local-destination clients;
  `shareable: false` notes are withheld from `hosted` profiles.

## 6. Cleanup

1. Exit both practice client sessions.
2. Restore your backed-up Codex config (remove the temporary `[mcp_servers.cairn]`
   practice block) so live sessions do not point at a stopped practice socket.
3. In Terminal 1, stop `cairn serve` with `Ctrl-C`, then stop the disposable
   cluster and remove only the owned practice directories:

   ```sh
   cairn store stop
   rm -rf -- "$CAIRN_HOME" "$WORK_DIR"
   ```
