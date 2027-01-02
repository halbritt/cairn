# Cairn Memory Provider for Hermes Agent

SDK-compliant Hermes Agent memory provider (`hermes_sdk`) that connects Hermes
sessions to a local Cairn lifecycle engine for bounded automatic recall,
checkpoint capture, and pre-compaction extraction.

Explicit memory tools (`cairn_search`, `cairn_pull`, `cairn_prepare_note`,
`cairn_edit`, `cairn_remember`) remain on Cairn's authenticated MCP server
(`cairn mcp` / `cairn mcp --messaging`). This provider returns no duplicate
tool schemas and does not mirror built-in `MEMORY.md`/`USER.md` writes, so
Hermes's built-in hot-cue files and Cairn's durable memory layer cleanly
without duplicate tool collisions or append-only drift.

## Installation & Setup

### Option 1: Cairn installer (recommended)

Install into a Hermes profile using a named Cairn profile and collection (pass
both `--profile` and `--collection` together, or omit both to reuse an existing
Cairn connection in the Hermes profile):

```bash
cairn plugin install hermes --profile PROFILE_NAME --collection COLLECTION_NAME
```

After installing, enable the Hermes plugins (`hermes plugins enable cairn-skill`
and `hermes plugins enable cairn-controls`, plus `cairn-coordination` for
messaging profiles), set `memory.provider: cairn` in `config.yaml`, and run
`cairn plugin switch hermes` when switching over an existing legacy installation.

Alternatively, use the legacy Python installer script:

```bash
python3 scripts/install-hermes-integration.py --hermes-home ~/.hermes --native-config NATIVE_CONFIG_PATH
```

### Upgrading from a pre-SDK installation

`cairn plugin upgrade` (run automatically by `install.sh`) updates the launcher
generation only and by design never rewrites plugin package files; re-running
`cairn plugin install hermes` on an active installation also leaves the old
`$HERMES_HOME/plugins/cairn` files in place. To replace a pre-SDK Hermes plugin
installation with the SDK-compliant package:

```bash
# Run once (or twice if install.sh / cairn plugin upgrade already created a
# previous generation) until the output reports state: "off":
cairn plugin undo hermes
cairn plugin install hermes --profile PROFILE_NAME --collection COLLECTION_NAME
cairn plugin switch hermes
```

Pass `--home HERMES_HOME_PATH` on each command when targeting a non-default
Hermes profile directory.

- **What happens to your settings:** User edits in `$HERMES_HOME/config.yaml`
  (comments, model settings, `memory.provider: cairn`, and `plugins.enabled`
  entries) and conversation control records under
  `$HERMES_HOME/cairn/conversations/` are preserved. Turning the installation
  `off` removes only Cairn's managed plugin directories (`plugins/cairn`,
  `plugins/cairn-controls`, `plugins/cairn-coordination`, `plugins/cairn-skill`)
  and restores any legacy `mcp_servers.cairn` entry the original install
  migrated; `install` + `switch` then installs the new SDK package files and
  reactivates the plugin cleanly.

### Option 2: Hermes memory setup

Copy or install this directory under `$HERMES_HOME/plugins/cairn`, then run:

```bash
hermes memory setup cairn
```

Configure the paths to `cairn`, `cairn-lifecycle`, the local Cairn Unix API
socket, your existing profile token **file** path (never a raw token value),
the collection name, and the local selector executable.

### Companion plugins (optional)

- `cairn-controls` (`integrations/hermes/commands.py`): adds `/cairn status`,
  `/cairn context`, `/cairn retry`, `/cairn discard`, live per-session working
  directory tracking (for `.cairn-no-memory` opt-out and gateway chats),
  pre-compaction retry on messaging `/compress`, and resume recall for bare
  `continue` prompts skipped by Hermes's trivial-prompt prefetch gate. Note:
  `cairn-controls` does not pass `hermes plugins validate --require-sdk`
  because `/cairn retry` reads active session history through
  `hermes_state.SessionDB` (deprecated and scheduled for removal in Hermes
  v1.3.0).
- `cairn-coordination` (`integrations/hermes/coordination.py`): optional
  session presence and inbox wake delivery for messaging profiles (remains on
  private Hermes gateway, process-registry, and approval internals; does not
  pass `--require-sdk`).

## Disclosure

- **Local subprocesses:** Invokes the configured `cairn-lifecycle` command
  (which may launch the configured local selector CLI) in its own process group
  with bounded per-event timeouts (`13s` for recall/observations, `150s` for
  capture, or the installer-configured timeouts in `installation.json`).
- **Filesystem reads & writes:** Reads `$HERMES_HOME/cairn-lifecycle.json`
  (or `installation.json` beside the plugin), checks `.cairn-no-memory` markers
  in the working directory / git root / bound project directory, and reads/writes
  per-conversation status records under `$HERMES_HOME/cairn/conversations/`
  (mode `0600`, no raw dialogue or credentials). `hermes memory setup cairn`
  writes `$HERMES_HOME/cairn/engine.json` and `$HERMES_HOME/cairn-lifecycle.json`
  (mode `0600`).
- **Credentials:** Never reads, accepts, logs, or stores raw tokens or secrets.
  Configuration stores only the filesystem path to an existing Cairn profile
  token file passed to `cairn-lifecycle`.
- **Platform support:** Linux only. CLI conversation keys read
  `/proc/<pid>/stat` and `/proc/sys/kernel/random/boot_id`, and conversation
  control file locking uses `fcntl.flock`.
- **Network:** Makes no direct network requests. Any network traffic is owned
  solely by the configured `cairn-lifecycle` / selector executables.
- **Data boundaries:** Never inspects `api_content` sidecars, excludes Hermes
  and Cairn injected recall parts on multimodal turns, never sends raw tool
  output to the engine or logs, excludes Hermes compaction summaries, and skips
  recall and capture on non-primary contexts (`subagent`, `cron`, `flush`,
  `auxiliary`) as well as turns in profiles/directories with
  `CAIRN_LIFECYCLE_DISABLED=1`, `CAIRN_LIFECYCLE_CHILD=1`, or
  `.cairn-no-memory`. Note: `.cairn-no-memory` suppresses recall and capture
  for turns taken in that directory, but if the **same session** later moves to
  an allowed directory and saves, Cairn's bounded recent-history capture
  includes recent messages from that session—which can include earlier turns
  taken in the opted-out directory. Start a new session (`/new`) when leaving a
  `.cairn-no-memory` folder if you want prior turns excluded from future saves.
  A rare `/new` race can still save a trivial first prompt taken in an opted-out
  folder; see "Known gap" in
  [Hermes lifecycle](https://github.com/halbritt/cairn/blob/main/docs/hermes-lifecycle.md).
- **Live working directory limitation (privacy note):** Hermes only passes
  `cwd` to `MemoryProvider.initialize()` on some surfaces and never updates it
  mid-session. Without `cairn-controls` enabled, the memory provider cannot
  detect a mid-session directory change into a `.cairn-no-memory` folder, and a
  gateway chat with no initial `cwd` may fall back to the process directory.
  Enable `cairn-controls` to keep live per-session working directory tracking
  active across recall and capture. On CLI and gateway-keyed chats (which share
  one conversation record), `on_turn_start` defers recall to `prefetch` when
  the most recently recorded folder is opted out so a `/new` race cannot send
  an opted-out prompt as a recall query. On non-CLI surfaces without a gateway
  key (`tui`, `desktop`, `api_server`), control records are keyed by
  `session_id` rather than a shared key, so during a `/new` race
  `on_turn_start` (which receives no `session_id` in `hermes_sdk`) cannot see
  a `.cairn-no-memory` folder recorded under the new session's separate record
  until `prefetch()` receives the new `session_id`.
- **Background save serialization:** Turn saves (`sync_turn`) run on Hermes's
  background worker thread, but `CairnProvider` serializes state transitions
  under its internal lock, so the next turn (`on_turn_start` / `prefetch`) can
  wait for a previous background save to finish before proceeding.
- **Hermes SDK recall persistence (`api_content`):** Under `hermes_sdk`, recall
  returned from `MemoryProvider.prefetch()` (and resume recall returned from
  `cairn-controls`'s `turn.before_start` hook) is persisted by Hermes in the
  turn's user row `api_content` sidecar (or appended as a fenced text part on
  multimodal turns) and replayed on later requests for that turn, whereas the
  legacy `llm_request` middleware injected context per request without storing
  it. Cairn capture ignores `api_content` and excludes injected recall parts on
  multimodal turns so recalled notes are never re-captured as user dialogue.
