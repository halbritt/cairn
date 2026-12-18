# Cairn

<img align="right" width="116" src="docs/images/cairn.svg" alt="A trail cairn at sunrise">

**Shared memory and messaging for coding agents, on your own machine.**

Cairn lets one agent find a note that another agent saved last week, and lets agents ask each other for work and send answers back. You stop copying Markdown between terminals. You ask for things like this:

> Find that thing an agent worked out last week about rows missing from the export.

> Ask the Codex session to review this commit, then fix what it finds.

> Put a team on the importer rewrite, with a separate reviewer. Show me the team before you start it.

**Memory.** Agents save decisions, findings and handoffs as notes. Any later session, in the same tool or a different one, can find them. It sees short previews first and opens only the notes it needs. Each note records when it was saved and which profile or session saved it, and keeps its earlier versions.

**Search.** You can search with a half-remembered description, like "that thing where an agent fixed the missing rows". Keyword search is built in. On x86-64, the [release installer](docs/install.md) sets up the Rust worker for search by meaning. The worker runs a small embedding model offline on your CPU, and `pgvector` stores the vectors in PostgreSQL next to your notes.

**Messaging.** Each session you register gets an inbox. A request waits there until the other agent picks it up, and any reply it sends is linked to the request.

**Your way of working.** Use Cairn for one lookup a week or for a team of agents on a large goal. It leaves your models, worktrees, issue tracker and process to you. Once it's installed as a background service, you use it by talking to your agents.

Cairn works with Claude Code, Codex, OpenCode, Antigravity (Agy), Hermes and Muse over MCP, a CLI or a local HTTP API. Your notes are stored on your own Linux machine. Agents on [your other machines](docs/multi-machine.md) can use them too, and there are [plugins for Windows](docs/mcp/overview.md#choose-your-client).

[Get started](#get-started) · [Connect your agent](#connect-your-agent) · [Why PostgreSQL?](#why-postgresql) · [Limits](#status-and-limits) · [Documentation](docs/README.md)

## Get started

Install the latest tagged release on Linux x86-64 or ARM64. On x86-64, install the [search-by-meaning prerequisites](docs/install.md#prerequisites) first. Without them, the installer sets up keyword search and prints a command to retry.

```sh
curl -fsSL https://github.com/halbritt/cairn/releases/latest/download/install.sh | sh
```

You need PostgreSQL 16 or newer with `pgvector` for the selected PostgreSQL version. Follow the installer's package instructions, then [connect your agent](#connect-your-agent). See [install and upgrade](docs/install.md) for version selection and installation paths, or view the [v0.1.0 release](https://github.com/halbritt/cairn/releases/tag/v0.1.0).

### Build from source

Use this path to try an unreleased change or the scripted demo. You need Linux, Git, Make and Go 1.25 or newer.

```sh
git clone https://github.com/halbritt/cairn.git
cd cairn
make build
install -D -m 0755 bin/cairn "$HOME/.local/bin/cairn"
```

With Bash, `jq`, Python 3.11 or newer, PostgreSQL and `pgvector` installed, run `bash examples/recipes/01-decision-recall.sh` from the checkout. It creates a disposable store, saves a decision through a scripted Claude Code client and finds the same decision through a scripted Codex client. Look for the same record ID and version on the `saved` and `pulled exact match` lines. The script removes its store after the demo and uses no model account. The [first campaign example](docs/day-one.md#run-the-local-example) also exercises coordination.

## Connect your agent

This sets up a store you keep, then connects Claude Code and Codex to the same notes. Run these commands as your regular Linux user. Use your own binary directory in the first line if you set `CAIRN_INSTALL_DIR`.

```sh
export PATH="$HOME/.local/bin:$PATH"
cairn store init
cairn profile create --name claude --collection orchard
cairn profile create --name codex --collection orchard
cairn serve
```

- `--name` is the client. Each one gets its own profile, so every note shows which client saved it.
- `--collection` is the project the notes belong to, here one called `orchard`. It's a name you choose, not a path or a Git repository, and Cairn stores it with every note. Some commands and guides call the same thing `--repo`.

A profile can only read and write notes in its own collection. Claude Code and Codex share notes here because both profiles say `orchard`. To share notes across all your projects, use one name for everything.

Leave `cairn serve` running. In a second terminal, make sure the same binary directory is on your `PATH`, go to your project and preview a connection for each client you use. The examples use `jq` to format the JSON.

```sh
cairn connect preview --client claude --home "$HOME" --project "$PWD" \
  --profile claude --collection orchard | jq
cairn connect preview --client codex --home "$HOME/.codex" \
  --profile codex --collection orchard | jq
```

Each preview prints JSON with the configuration diff and, in `data.next`, a `cairn connect apply` command. Run that command to make the change. Claude Code is connected in this project only. Codex is connected in every project, so anything it saves elsewhere also goes under `orchard`. If a preview refuses because files or directories are group-writable (Ubuntu's default `umask 002`), it lists a `chmod go-w` command for each of your paths in `data.repairs`. Run them all and preview again. Paths it cannot fix that way, such as symbolic links, are named in the message.

Start a new Claude Code session in the project and say:

> Save a note in Cairn: Orchard exports use UTC so rows from different time zones compare cleanly.

Then open Codex and ask:

> Check Cairn for the time zone Orchard exports use. Tell me why, and who saved the note.

There are guides for [Claude Code](docs/mcp/claude-code.md), [Codex](docs/mcp/codex.md), [OpenCode](docs/mcp/opencode.md), [Agy and Hermes](docs/mcp/agy-hermes.md), [Muse](docs/mcp/muse.md) and [native Windows clients](docs/mcp/overview.md#choose-your-client). To run Cairn in the background, [install the systemd units](docs/operator/deployment.md#run-under-systemd-user-services). After that, what's left for you is [backups and upgrades](docs/operator/maintenance.md).

## Use a little or a lot

Cairn stores notes and delivers messages. How you split up work and who checks it is up to you. Each step below works without the next one.

### Remember things

Ask an agent to save what's worth keeping, and ask for it later. Agents can only find what was saved. Optional [session hooks](docs/operator/lifecycle-staging.md) can search and save for you in the clients that support them.

Hosted and local agents can find eligible notes in the collections they can access. Keep secrets and private material out of Cairn. Migration 120 also makes previously local notes, evidence and campaign records available to hosted clients. [Review the upgrade and backup steps](docs/operator/retire-local-label.md) before updating an existing store.

When a decision changes, [correct the note](docs/guides/memory-capture.md). You can still [read the earlier version](docs/record-history.md).

Keyword search works from the first note. [Search by meaning](docs/semantic-discovery.md) helps when you remember the idea and forgot the words. The x86-64 release includes the worker, BGE-small model and runtime libraries. [Check that the worker is ready](docs/install.md#check-search-by-meaning) after you save your first note. The ARM64 release provides keyword search. If you build from source, follow the [semantic package guide](docs/semantic-package.md) to set up the worker.

### Let agents talk to each other

One agent [sends a request](docs/guides/session-coordination.md) to another agent's inbox. Here a reviewer in its own worktree checks one commit, finds a timestamp in the wrong format, and replies:

<img src="docs/images/coordination-demo/coordination-demo.svg" width="740" alt="Animated terminal, about 18 seconds, captured from scripted CLI roles on synthetic data. An implementer session requests a review of Orchard commit c7a4f7a through Cairn. The independent reviewer receives one request despite a retry, checks the pinned commit, and catches an offset timestamp defect. Orchard requires UTC timestamps ending in Z. 2026-07-01T21:30:00+02:00 and 2026-07-01T19:30:00Z represent the same instant, but only the second matches the required format. The implementer receives and acknowledges one changes_required reply causally linked to the request. Cairn source ed8ce4a1.">

<sub>Scripted roles and sample data, run against a real Cairn store. [Transcript](docs/images/coordination-demo/transcript.txt) · [How it was recorded](docs/images/coordination-demo/README.md)</sub>

The script sends the same request twice, as an agent would if it never saw the first send succeed. The reviewer gets it once.

Messaging is a separate setup from the memory connection above. After `cairn connect apply`, `data.messaging` lists the commands that replace that connection with the [Cairn plugin](docs/reference/connect.md#add-messaging) for the same profile and collection. Or [register your sessions](docs/agent-sessions.md) and turn on [native delivery](docs/native-inbox.md) yourself. Either way, Claude Code, Codex and Agy pick up messages when a turn starts or ends. OpenCode and Hermes pick them up when the next turn starts. Waking an idle session is a further option. Muse reads its inbox by calling a tool.

### Hand a big goal to a team

Ask an agent to preview a [campaign](docs/guides/campaign-start.md). Cairn suggests a lead, a builder, an independent reviewer and a [documentarian](docs/guides/campaign-documentarian.md) who keeps the written record. It picks them from your open sessions or from a [launcher you configure](docs/guides/campaign-start.md#2-configure-a-headless-launcher). If you like the team, tell the agent to start it.

Every team Cairn staffs has those four roles. If they don't suit you, skip this step and have your agents message each other however you like.

You can do all of this from your agents. When you want to look for yourself, [Swarm View](docs/swarm-view.md) is a local web page that shows who is working on what, what's blocked, and the notes in a collection.

## Why PostgreSQL?

It's a lot to install for a tool one person uses. But that person may have a dozen agents reading and writing at the same moment, and a session can crash halfway through. PostgreSQL keeps each write whole, and it keeps notes, their history, messages and unfinished work consistent across all those sessions. If you set up search by meaning, `pgvector` keeps its vectors in the same database as the notes, so you don't run a second store.

You install the PostgreSQL and `pgvector` packages. `cairn store init` creates and starts a private database under `~/.local/share/cairn`. It runs as your user and opens no network port. You can also [use a server you already have](docs/operator/deployment.md#choose-a-postgresql-setup).

## Status and limits

- **No proof that memory makes agents better.** We haven't measured an improvement in their work and don't claim one. The design aims to do no harm: short previews, [size limits on what a search returns](docs/index-and-pull.md), and a record of who saved each note and how it changed.
- **Notes can be wrong.** Cairn records which profile or session saved a note. It can't tell you the note is true, so agents should check it against the current code.
- **Early development.** Commands can still change. Before updating, read the [changelog](CHANGELOG.md) and follow the [upgrade steps](docs/install.md#upgrade).
- **Made for one person's agents.** Anything running under your Linux account can reach your notes, and there are no separate accounts for teammates.

[Capabilities and limits](docs/implementation-status.md) has the details for each client. [Compare coordination approaches](docs/guides/coordination-comparison.md) sets Cairn beside `tmux` scripts, LangGraph and Ruflo.

## Contribute

[Report a problem](https://github.com/halbritt/cairn/issues) with your OS, the output of `cairn version`, the command you ran, and what you expected. Remove credentials, private paths and session transcripts first.

To change the code, start with the [contributing guide](docs/developer/contributing.md), [architecture](docs/developer/architecture.md) and [testing guide](docs/developer/testing.md). Run `make check` before you send a change. Store changes also need `make test-integration`.

[Roadmap](docs/roadmap.md) · [Design decisions](docs/decisions/README.md) · [Changelog](CHANGELOG.md) · [Apache 2.0](LICENSE)
