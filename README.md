# Cairn

Cairn gives AI agents memory across sessions and a way to coordinate work with
other agents. It stores selected knowledge in PostgreSQL and makes it available
through command-line tools, MCP, and integrations for Codex, Claude Code,
OpenCode, Agy, Hermes, and [Muse](docs/mcp/muse.md).

An agent starting a new session can recover a project's decisions, a working
procedure, or the state of unfinished work. Agents can share that knowledge
across tools and send requests and results through durable inboxes.

## Why use Cairn?

Agent conversations have limited context. When a session ends or its history is
compacted, useful decisions and hard-won fixes can disappear with it. Switching
tools can mean explaining the same project again.

Cairn lets you keep the parts worth carrying forward. For example, an agent can
save the reason a migration needs a particular test, retrieve that guidance when
working on the next migration, and revise it when the procedure changes. A
handoff can preserve what remains to be done so another session can continue.

Memory stays inspectable: notes have versions, retrieval can return a small
index before fetching full text, and saved evidence and observations can help
you review what happened. Scope and sharing settings control which memory is
eligible for a task and whether it can be sent to a hosted model. Agents still
need to check remembered advice against current source and instructions.

## What you can do

- **Remember and recall:** save decisions, preferences, procedures, lessons, and
  handoffs; search by text, file or symbol association, or optional semantic
  discovery; read and correct notes.
- **Share across sessions and tools:** connect supported agents to the same
  collection and use lifecycle integrations for selected recall and capture.
- **Coordinate agents:** discover sessions, publish requests or notices, track
  replies, and schedule work through durable inboxes. Native delivery and worker
  launch require configured host integrations.
- **Start a staffed campaign:** turn one request into a team with a lead,
  builder, independent reviewer and documentarian chosen by your staffing
  preferences. A chief of staff can be any agent or a script; headless
  launchers keep roles running without a terminal multiplexer or chat gateway.
- **Bound coordination load:** inspect fanout and backlog, then explicitly
  configure per-collection admission limits. Reserved capacity lets exact replies
  and accepted wait notices finish when ordinary queues are full.
- **Inspect and operate:** examine retrieval receipts and recorded outcomes,
  manage evidence and authorized instructions, delete or forget records through
  explicit workflows, and back up or restore the store.

Cairn is an untagged alpha designed for a trusted, single-user environment. It
requires operating a PostgreSQL store; harness integrations have different
setup and delivery contracts. The [capability overview](docs/implementation-status.md)
describes the implemented surfaces and their limits. Broad improvements in task
quality or cost remain evaluation questions.

## Get started

Start with [Your first day with Cairn](docs/day-one.md). Carry a decision
into a new conversation, run a local example without a model account, or
preview a team from a connected client.

| Your goal | Start here |
| --- | --- |
| Try memory locally | [Quickstart](docs/quickstart.md) |
| Add memory and delegation skills | [Cairn and Cairn Coordinator](docs/day-one.md#give-your-agent-the-skills) |
| Connect an agent | [MCP setup](docs/mcp/overview.md) |
| Save useful knowledge | [Memory capture](docs/guides/memory-capture.md) |
| Find and inspect memory | [Memory search](docs/guides/memory-search.md) |
| Resume or hand off work | [Agent workflows](docs/guides/agent-workflows.md) |
| Pack and inspect selected development context | [Development checkpoints](docs/development-checkpoints.md) |
| Send a request and get a reply | [Session coordination](docs/guides/session-coordination.md) |
| Start a staffed campaign from one request | [Campaign start](docs/guides/campaign-start.md) |
| Run a campaign or collect a group's replies | [Scoped coordination](docs/guides/scoped-coordination.md) |
| Limit event fanout and backlog | [Event admission](docs/event-admission.md) and [rollout](docs/operator/event-admission-rollout.md) |
| Inspect work and historical deliverables | [Work coordination](docs/operator/work-coordination.md) |
| Find completed campaign deliverables | [Swarm View Line](docs/swarm-view.md#line) |
| Find an agent and inspect its inbox | [Swarm navigation](docs/guides/swarm-navigation.md) |
| Run a shared service | [Deployment](docs/operator/deployment.md) |
| Understand or extend Cairn | [Architecture](docs/developer/architecture.md) and [contributing](docs/developer/contributing.md) |
| Check open direction and runtime release gates | [Roadmap](docs/roadmap.md) and [hybrid runtime release gates](docs/plans/hybrid-runtime-contracts/release.md) |

Use the [documentation index](docs/README.md) for reference material and advanced
features. The [glossary](GLOSSARY.md) explains terms used in the API and design.

## How it fits together

The Go core owns record validation, retrieval, and state transitions in
PostgreSQL. The operator CLI can use the store directly. Agent clients use an
authenticated local API; the MCP server exposes ordinary memory tools over that
API. Host integrations connect those tools and inbox delivery to agent sessions.

Ordinary notes are fallible knowledge. Evidence-backed claims and authorized
instructions have additional contracts; saving a note does not grant it
authority. Retrieval records what context was supplied, while task assessments
record judgments about the result. Those are separate observations.

The default store runs locally. Shared collections and
[multiple-machine deployments](docs/multi-machine.md) use explicit configuration.
Collection identity is independent of a project's working directory, so a note
shared across projects should name the project when that affects its meaning.

## Verify changes

Validation runs locally. Start with the [testing guide](docs/developer/testing.md)
for dependencies and checks appropriate to your change:

```sh
make check
make test-integration
```

Integration tests create disposable PostgreSQL clusters. `make test` alone skips
database coverage unless a test DSN is supplied. Use a disposable database for
all tests. Backup and recovery changes also require `make test-lifecycle`.

See the [roadmap](docs/roadmap.md) for remaining acceptance work and the
[changelog](CHANGELOG.md) for development changes.
[Decision records](docs/decisions/README.md) explain why a direction was chosen.
