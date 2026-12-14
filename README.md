# Cairn

<img align="right" width="124" src="docs/images/cairn.svg" alt="A trail cairn at sunrise">

Cairn stores decisions and tracked requests in PostgreSQL so you can save a
decision in Claude Code and retrieve it in Codex, while choosing which models
and tools to use and which notes to share.

Cairn is a self-hosted alpha for a trusted, single-user environment.
[Build from source](#build-from-source) to try the demo. If you already
have a local practice archive, follow the [package quickstart](docs/quickstart.md#try-cairn-from-a-local-package).
There’s no public package download yet.

Orchard requires UTC timestamps ending in `Z`. The two timestamps in this
scripted demo represent the same instant, but the one ending in `+02:00`
fails Orchard’s format check. The reviewer flags the offset and sends one
reply linked to the request, even after the implementer retries it.

<picture>
  <source media="(prefers-reduced-motion: reduce)" srcset="docs/images/coordination-demo/coordination-demo.png">
  <img src="docs/images/coordination-demo/coordination-demo.gif" width="600" alt="A scripted reviewer requests changes because Orchard requires a UTC timestamp ending in Z. One request arrives after a retry and one linked reply returns.">
</picture>

[Plain-text transcript](docs/images/coordination-demo/transcript.txt) ·
[Still image](docs/images/coordination-demo/coordination-demo.png) ·
[How the demo was recorded](docs/images/coordination-demo/README.md)

## Get started

### Try a local practice package

Start with an existing local practice archive, its `install-practice.py`
installer and the separately retained build evidence. Keep the archive in a
private directory. Run these steps as a regular user on Linux 5.10+ with
pidfd support, Python 3.11+ and
[PostgreSQL 16+ with pgvector](docs/operator/deployment.md#choose-a-postgresql-setup).
The [package quickstart](docs/quickstart.md#try-cairn-from-a-local-package)
lists the prerequisites and shows how to verify the installer. Use the
archive SHA-256 from the build evidence. Without a local archive,
[build from source](#build-from-source).

```sh
python3 /path/to/install-practice.py install /path/to/cairn-practice.tar.gz --sha256 ARCHIVE_SHA256
"$HOME/.local/opt/cairn-practice/bin/cairn-practice" demo
```

The demo uses scripted roles and synthetic profiles. It saves a decision,
retrieves its exact version through another profile, verifies a reply linked
to its request and removes the disposable store.

[Cross-client recipes](docs/guides/recipes/README.md) ·
[Connect your client](docs/mcp/overview.md#choose-your-client) ·
[Compare coordination approaches](docs/guides/coordination-comparison.md) ·
[Documentation](docs/README.md)

### Build from source

Run a **local demo on Linux** without a model account. Use a regular
user account with Git, Make, Go 1.25+, Bash, jq and [PostgreSQL 16+ with pgvector](docs/operator/deployment.md#choose-a-postgresql-setup).

```sh
git clone https://github.com/halbritt/cairn.git
cd cairn
make build
bash examples/first-campaign.sh
```

The [example](examples/first-campaign.sh) starts a temporary database and
API. One script plays five sessions. It saves the Orchard decision, checks
that the same version comes back, and previews a team. You’ll see the
four roles and their session IDs, followed by `ready` when the team enrolls.

```text
Documentarian brief v1: Use UTC for export timestamps.
5. Return a scripted result and close the team.
Orchard export format
Use UTC for export timestamps.
Team closed.
```

The reviewer points to the saved decision. The **documentarian** cites
that proposal in the brief. The requester reads back the exact brief version
the lead returned. The answers are scripted. No model performs a review.
The script removes its temporary store on exit.

- **On Windows?** Connect [Codex](docs/mcp/codex.md#native-windows-plugin) or [Claude Code](docs/mcp/claude-code.md#install-the-native-windows-plugin) to a Cairn host over SSH.
- **Already connected?** [Save a decision and retrieve it in a new conversation](docs/day-one.md#your-first-note).
- **Want to try each command?** [Start a practice store](docs/quickstart.md) and connect your client.
- **Ready to keep your notes?** [Deploy a persistent store](docs/operator/deployment.md) and [set up backups](docs/operator/maintenance.md).

## Pick up where you left off

A **collection** holds the notes your connected agents can share. In a
practice collection, ask a connected agent to save a decision. A shareable
note can reach a hosted model, so use an example safe to share.

> Save a shareable decision for Orchard. Export timestamps in UTC so people
> in different time zones can compare rows. Give me the record ID and version.

Open a fresh conversation in the same client or another one connected to
the same collection. Leave the answer out of your question.

> Which time zone should Orchard use for exports, and why? Find the decision
> in Cairn and show me the full note, record ID and version.

Cairn returns short search results so the agent can fetch just the notes
it needs. Compare the ID and version to see exactly what it retrieved.
Check the decision against today's code. If it changes,
[correct the note](docs/guides/memory-capture.md) and keep its history.

You can also [browse memories in Swarm view](docs/swarm-view.md#memories).
Search for `Orchard`, filter by **Decision**, and open the note. Compare its
current version with the one your agent found.

## From one request to a team

For a second opinion, [send a request](docs/guides/session-coordination.md)
to one registered agent. Cairn stores the request in a durable inbox.
Track delivery and follow the reply back to the exact request version.

For a change that needs implementation and independent review, ask a
registered agent to [preview a campaign](docs/guides/campaign-start.md#4-preview-the-team).

> Check whether Orchard exports UTC timestamps. Show me the proposed team
> first. I want a reproducible test, an independent review and a brief
> explaining any gaps.

The requesting session is the **chief**. It stays outside the four default
roles and receives the result. Cairn matches your staffing preferences
against available sessions and launcher slots. A preview reserves nothing.
Start with the preview's snapshot ID to prevent an unexpected roster change.

| Role | What to ask each role to deliver in a live campaign |
| --- | --- |
| Lead | A plan, assignments and a decision on whether the work meets the request |
| Builder | A test that exports timestamps from two time zones and compares the rows |
| Independent reviewer | A second check of the test, its output and any missed cases |
| [Documentarian](docs/guides/campaign-documentarian.md) | A versioned brief with decisions, open questions and links to evidence, plus reusable project notes |

An optional [dispatcher](docs/guides/campaign-dispatch.md) can route work
between the lead, builder and reviewer. Keep the start ID to
[check progress](docs/guides/campaign-start.md#7-follow-progress) after reconnecting.

With [Swarm View](docs/swarm-view.md) running, open the campaign's **Line**.
The ledger shows live assignments and blockers. The dated brief shows
what the documentarian has reviewed so far. The lead reports the result
with its record ID and version, then closes the team when the work is done.

## Connect your tools

Use the [CLI](docs/reference/cli.md), [local API](docs/local-api.md) or
[MCP](docs/mcp/overview.md). Client guides cover [Claude Code](docs/mcp/claude-code.md),
[Codex](docs/mcp/codex.md), [OpenCode](docs/mcp/opencode.md),
[Agy and Hermes](docs/mcp/agy-hermes.md) and [Muse](docs/mcp/muse.md).

The optional [Cairn and Cairn Coordinator skills](docs/day-one.md#give-your-agent-the-skills)
teach agents to recall decisions, handle inboxes and delegate work.
Start with memory alone. Campaigns need messaging, a registered chief and
available sessions or [headless launcher slots](docs/guides/campaign-start.md#2-configure-a-headless-launcher).
Live workers can consume model quota. Automatic recall and inbox delivery
vary by client and require [additional setup](docs/implementation-status.md#agent-integrations).
See the [lifecycle guide](docs/operator/lifecycle-staging.md) for hook installation.

## How memory works

- **Find the right context.** [Search](docs/guides/memory-search.md) by text,
  file or symbol. Optional local semantic search can find related wording.
  A context budget limits how much comes back.
- **Choose what to share.** A [profile](docs/operator/configuration.md)
  controls access to a collection. Notes are local-only by default. Mark
  a note shareable to make it eligible for hosted clients. Keep credentials
  and private material out of shared notes.
- **Trace a change.** [Inspect earlier versions](docs/record-history.md) to
  see who recorded a decision and how it changed. A saved note can be wrong
  or out of date, even when its source is known.

## Contribute

Try the example in your environment, improve a client guide, or add a
test for a failure you can reproduce. To [report a problem](https://github.com/halbritt/cairn/issues),
include your OS, the output of `./bin/cairn version`, the command you ran,
what you expected and what happened. Remove credentials, private paths
and conversation content before sharing.

Start with the [contributing guide](docs/developer/contributing.md),
[architecture](docs/developer/architecture.md) and [testing guide](docs/developer/testing.md).
Run `make check` locally. Store changes also need `make test-integration`
with disposable PostgreSQL clusters.

[Roadmap](docs/roadmap.md) · [Changelog](CHANGELOG.md) ·
[Design decisions](docs/decisions/README.md) · [License](LICENSE)
