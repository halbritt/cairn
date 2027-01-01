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

```bash
cairn plugin install --harness hermes --profile <profile>
```

or the legacy script:

```bash
python3 scripts/install-hermes-integration.py --hermes-home ~/.hermes --native-config <native.json>
```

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
  `/cairn context`, `/cairn retry`, `/cairn discard`, and resume recall for
  bare `continue` prompts skipped by Hermes's trivial-prompt prefetch gate.
- `cairn-coordination` (`integrations/hermes/coordination.py`): optional
  session presence and inbox wake delivery for messaging profiles.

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
- **Network:** Makes no direct network requests. Any network traffic is owned
  solely by the configured `cairn-lifecycle` / selector executables.
- **Data boundaries:** Never inspects `api_content` sidecars, never sends raw
  tool output to the engine or logs, excludes Hermes compaction summaries, and
  skips non-primary contexts (`subagent`, `cron`, `flush`, `auxiliary`) as well
  as profiles/directories with `CAIRN_LIFECYCLE_DISABLED=1`,
  `CAIRN_LIFECYCLE_CHILD=1`, or `.cairn-no-memory`.
- **Hermes SDK recall persistence (`api_content`):** Under `hermes_sdk`, recall
  returned from `MemoryProvider.prefetch()` (and resume recall returned from
  `cairn-controls`'s `turn.before_start` hook) is persisted by Hermes in the
  turn's user row `api_content` sidecar and replayed on later requests for that
  turn, whereas the legacy `llm_request` middleware injected context per
  request without storing it. Cairn capture continues to ignore `api_content`
  so recalled notes are never re-captured as user dialogue.
