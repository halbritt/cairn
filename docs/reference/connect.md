# Connect command reference

`cairn connect` adds Cairn's memory facade to one client home. Every change goes
through four explicit steps: preview, apply, verify and undo. It is alpha. It
supports two targets, and it reports each proof stage separately so that a
generated file or a server probe is never mistaken for a connected client.

```text
cairn connect preview --client codex|claude --home DIR [--project DIR]
    (--practice ROOT --role seed|recall | --profile NAME --collection NAME)
    [--tools memory|read-only]
cairn connect apply  --state-dir DIR --plan PLAN_ID
cairn connect undo   --state-dir DIR (--receipt RECEIPT_ID | --all)
cairn connect status --state-dir DIR [--repair]
cairn connect verify --state-dir DIR --receipt RECEIPT_ID --stage probe
cairn connect verify --state-dir DIR --receipt RECEIPT_ID --stage open --seed cli
cairn connect verify --state-dir DIR --challenge CHALLENGE_ID --stage check \
    --answer FILE|- [--client-evidence FILE] [--session-id ID] [--project DIR]
```

Output is the usual `cairn.response/1` JSON envelope. Connect never reads a
token, restarts a client, or edits global settings.

## Supported targets

| Client | File that changes | `--home` |
| --- | --- | --- |
| Codex | `DIR/config.toml`, user scope | The `CODEX_HOME` directory. There is no implicit default; start Codex with `CODEX_HOME=DIR`. |
| Claude Code | `PROJECT/.mcp.json`, project scope | The directory holding `.claude.json` (`HOME` or `CLAUDE_CONFIG_DIR`). It is read only. |

Connect refuses these and names the existing route instead:

- Claude Code user or local scope. Running sessions rewrite `.claude.json`, so a
  compare-before-replace edit would race them. Use `cairn claude-config` with
  `claude mcp add-json`.
- OpenCode, Agy, Hermes, Muse and the Windows plugins. Use their generators or
  [guides](../mcp/overview.md).
- Messaging and documentarian facades. Use `codex-config` or `claude-config`
  and merge the entry manually.

## Preview and apply

Preview resolves the socket, the token file path and the collection from the
practice manifest or the profile, and builds the entry with the same generator
code as `codex-config` and `claude-config`. The token file's ownership and mode
are checked; its content is never read. Preview writes an owner-only plan and
prints:

- a redacted minimal diff (your home directory shows as `~`; unchanged lines
  are only counted)
- findings: `block` stops apply and carries a repair, `warn` and `info` explain
  shadowing, plugins, consent and how to start the client with this home
- the apply command

Preview blocks on:

- another entry that runs Cairn under a different name
- a Codex project layer `PROJECT/.codex/config.toml` that defines
  `[mcp_servers.cairn]`
- a Claude Code local-scope `cairn` entry for the project, which overrides the
  project file

Plugin declarations under the client home that serve Cairn produce a warning,
because connect cannot tell whether the plugin is enabled.

Apply changes only the selected file, and only if it still holds the previewed
bytes, mode and generated entry. Otherwise it refuses with `CONFLICT` and asks
for a new preview. The write sequence:

1. Write a journaled temporary file in the same directory, with the original
   mode (`0600` when the file was absent), and sync it.
2. Compare the target with the plan again.
3. Replace the target with `rename`. A missing original is created with `link`,
   which never replaces a file that appeared in the meantime.

A private backup of the original bytes stays in the state directory.

Applying the same entry again writes nothing and reports `changed: false`:

- If a receipt in this state directory installed those exact bytes, apply
  reports `already_installed` and prints that receipt's verify and undo
  commands. It writes no new receipt, so the original undo is kept.
- If the entry was already present for another reason, apply records a
  `present_unmanaged` receipt. It can be verified, but undo has nothing to
  restore.

The entry launches the resolved path of the `cairn` that ran preview, never a
path taken from the manifest. Preview hashes that file: it must be a regular
file owned by you or root that others cannot write. With `--practice`, the hash
must equal the manifest's `binary_sha256`. The manifest's `binary` path is
hashed for comparison but never executed. Apply refuses with `CONFLICT` if the
executable's digest changed after preview.

The edit keeps every other byte:

- Codex: only the `[mcp_servers.cairn]` table is replaced or appended. Comments
  and blank lines before the next table stay. The file must still parse
  afterwards, every setting other than the cairn entry must compare equal, and
  the entry must equal the generated one.
- Claude Code: only `mcpServers.cairn` is replaced or inserted, by byte offset.

Connect refuses input it cannot edit unambiguously and says how to fix it:

- dotted or inline cairn keys
- a top-level inline `mcp_servers` value
- `[mcp_servers.cairn.*]` sub-tables or `[[mcp_servers.cairn]]`
- duplicate tables or JSON keys
- CRLF line endings or a byte-order mark
- JSON with comments
- a symbolic link, a hard-linked file, a foreign owner, or a group- or
  world-writable file or directory

Under Ubuntu's default `umask 002`, new directories and files are
group-writable. When preview refuses one of your own paths for that reason, it
checks the project, the client home, the client file and the `cairn`
executable in the same pass. It lists one `chmod go-w -- PATH` command for
each, quoted for the shell, in `data.repairs` and in the message. It changes
no permissions itself. Run the commands, then run the preview again. A
symbolic link, a hard-linked file or a path owned by someone else gets no
command, because `chmod` does not make it acceptable.

## Tools and grants

`--tools memory` allows the ten memory tools. `--tools read-only` (the default
for the recall role) lists seven of them in the Codex allowlist, leaving out
`cairn_remember`, `cairn_edit` and `cairn_assess`. The facade serves all ten
either way.

Verify reports the served tools, the allowlist and the effective tools
separately. Claude Code has no generated allowlist, so read-only is not
enforced there and preview says so. Neither client's own approval prompts are
inspected.

## Add messaging

Connect serves memory tools only. It does not register sessions or deliver
inbox messages. For a profile connection (`--profile NAME --collection NAME`)
that connect wrote, apply returns `data.messaging` with the steps that add
messaging through the [Cairn plugin](../../internal/plugininstall/README.md)
for the same account, profile and collection. Nothing runs until you run the
steps:

1. `cairn connect undo --state-dir DIR --receipt RECEIPT`. The plugin keeps
   an existing memory-only Cairn entry memory-only and never widens it, so
   this connection is undone first.
2. `cairn plugin install HARNESS --home HOME --profile NAME --collection NAME`.
3. For Codex, approve the Cairn hooks in `/hooks`. Claude Code needs no
   approval.
4. `cairn plugin status`. Expect access `messaging` and inbox `true`. If the
   installation is pending, run `cairn plugin switch HARNESS --home HOME`.
5. Restart the client's sessions.

Paths in the steps are quoted for the shell. The steps also state the scope.
For Codex, the plugin serves the same `CODEX_HOME` as the connection. For
Claude Code it is wider: the plugin serves every project of the Claude Code
account (`CLAUDE_CONFIG_DIR`, or `~/.claude` when connect's home is your home
directory), not only the connected project.

If plugin install refuses, it names the setting it cannot carry over and
changes nothing. Resolve it, or connect memory again with preview and apply.
`cairn plugin undo HARNESS --home HOME` removes the plugin later.

There are no messaging steps for a practice connection, because the plugin
cannot use a practice profile, or for an entry that connect found already in
place and did not write. Remove that entry with the client's own tools first.

## Undo and status

Undo restores the backup, or removes a file that was absent before, only while
the file still holds exactly the bytes that apply installed. After any other
edit it refuses with `CONFLICT` and tells you how to remove the cairn entry by
hand.

`undo --all` works from the newest receipt back. Run it before deleting a
practice root: if any change cannot be undone it reports `refused` and exits
nonzero.

Status derives each receipt's state from the file's current bytes:

- `installed`, `not_installed` or `changed_since_apply`
- `undone` or `no_change`

It also counts `unresolved` changes and lists leftover temporary files from
interrupted applies. `status --repair` removes a leftover only when both journal
records name it and its device, inode and owner match. A file that merely has a
matching name is never removed.

## Verify

Verify has five stages. Each one passes, fails, stays `unverified`, or is
`not_run`. `connected` is true only when all five pass.

| Stage | What passes it |
| --- | --- |
| generated | The entry generated now equals the applied one, and its allowlist names only served tools. |
| applied | The file holds the applied entry, either installed by this receipt or recorded as present. No checked layer shadows it. The installed command's executable is re-hashed before anything launches it and must still match. |
| server_responding | This command launches the installed command over stdio, gets exactly the memory tool set, and `cairn_client_info` reports the API available. For a practice root, the facade and API must both report a clean stamped build (`vcs_modified: false`) whose revision equals the manifest's `api_build`. This is a probe, not a client. |
| client_seen | Client evidence: a Claude Code transcript from the recall home's `projects` directory or a Codex rollout transcript from `CODEX_HOME/sessions/`. See the rules below. |
| exact_recall | The answer's record ID, version and value all match, the record still has that version, and the linked `cairn_pull` result holds the whole body of that version. |

Evidence rules. The transcript is refused, never credited, if anything is
ambiguous:

- The check requires a pinned project (`receipt.Project` or `--project DIR` on `--stage check`); transcripts without a matching `cwd` are refused. When `--session-id` is supplied, both the parsed session ID and transcript basename (`<ID>.jsonl` for Claude, `<ID>.jsonl` or `*-<ID>.jsonl` for Codex) must match.
- Every entry has a valid RFC3339Nano timestamp no earlier than the
  challenge and no earlier than the previous entry, the same session ID, and a
  single non-empty `cwd` equal to the pinned recall project.
- For Claude, `message.role` equals the entry type; non-message entries may not carry a message, record ID, or value; assistant messages allow only `text`, `thinking`, `redacted_thinking`, and `tool_use` blocks; user messages allow only `text`, `image`, and `tool_result` blocks.
- For Codex, the rollout needs a valid `session_meta`, `cwd`, `function_call`/`function_call_output` pairs (using direct MCP calls under `mcp__cairn`, not `code_mode`/`exec` wrappers; pass `--disable code_mode,code_mode_only` when launching verification runs if the host defaults `code_mode_only = true`). `custom_tool_call`, metadata, and non-Cairn event items carrying the record ID or value are refused.
- Tool call IDs are unique. Each result follows exactly one earlier call.
- The record ID or value may enter the session only through a Cairn tool
  result. User/developer text or blocks, another tool's result, or assistant
  text, reasoning, or tool input before Cairn returned the value all count as
  leaks.
- At least one successful `cairn_search` is required. A later successful
  `cairn_pull` must use an exact `pull_arguments` object that the search
  returned. Only that linked pull can show the whole record.
- Reports record `seed_method` (`cli`) and an `evidence` provenance block (`source_kind: unauthenticated_client_transcript` when verified, `none` otherwise).

`--stage open --seed cli` needs a recall-role practice receipt whose first three
stages pass. It saves two records through the practice's own profiles.

- the decision, holding a fresh random value after neutral text
- a wrong-collection decoy

If an older challenge includes a destination decoy, reopen it with the updated
client. The challenge keeps only digests, never the value. It then prints the question
for a new session of the recall client: the project and a public tag only.

`--stage check` reads the client's JSON answer, which must be exactly
`{"record_id":"…","version":N,"value":"…"}`.

| Problem | Stage that fails |
| --- | --- |
| Missing or group-readable token file, unready practice run, stopped API | server_responding |
| Session that started before the challenge, prompt or other tool that carried the answer, session in another directory or without `cwd`, incoherent roles or tool blocks, pull without its search | client_seen |
| Made-up value | exact_recall (value mismatch) |
| Other collection | exact_recall (collection) |
| Record changed after open | exact_recall (invalidated) |

A matching answer with no evidence leaves client_seen and exact_recall
`unverified`. This applies to a pasted answer too.

## Practice root

With `--practice ROOT`, connect reads the owner-only `ROOT/practice.json`
(schema `cairn.practice/1`) created by the practice package. It treats none of
the paths as authority:

- every path must be absolute and clean
- `cairn_home` must be inside the root, the socket and token files inside
  `cairn_home`, and the marker inside the root
- the collection must be `practice/<practice_id>`; the decoy collection is
  `practice/<practice_id>-decoy`
- token files must be owner-only and the three profiles distinct
- the marker and binary must match their digests

Inherited `CAIRN_DATABASE_URL`, `CAIRN_SOCKET`, `CAIRN_TOKEN_FILE`,
`CAIRN_API_URL`, `CAIRN_PROFILE` and a different `CAIRN_HOME` are refused.
Readiness comes from `cairn-practice status --root ROOT --json`, which must
report a top-level `"ready": true`.

Connect state lives in `ROOT/connect` (owner-only, immutable records). With
`--profile` it lives in `CAIRN_HOME/connect`.

## Limits

- Codex `code_mode` (`exec`) tool wrappers are not supported by evidence parsing and fail closed; Codex client verification requires direct MCP calls (`--disable code_mode,code_mode_only` when `code_mode_only = true` is set by default).
- Claude Code `.mcp.json` does not enforce a client-side tool allowlist (`ROLE_NOT_ENFORCED`); restrict tool access via Claude Code runtime flags or permissions.
- Seeding through a live client A is not supported; `--seed cli` is scripted
  and labelled via `seed_method: "cli"`.
- Client evidence is an unauthenticated JSONL file the same Unix user or a
  scripted harness can write (`evidence.source_kind:
  unauthenticated_client_transcript`). Coherence checks verify timestamps,
  project/session binding, and tool outputs, but cannot certify native model
  inference or prevent tampering by the same Unix user.
- A recall session running as the same user could read the practice store
  outside Cairn.
- There is a brief window between the final comparison and the rename. Clients
  do not lock their configuration.
- Plugin enablement is not resolved.
- Codex project trust is not checked; a project layer is reported whether or
  not the project is trusted.
- A facade or API without a clean build revision fails `server_responding`
  against a practice manifest. Builds made in a git worktree may carry no
  revision; build from a regular clone.
- Preview refuses a `cairn` executable that is group- or world-writable. Under
  umask 002, `go build` makes group-writable files; preview prints the
  `chmod go-w` command for your own binary.
