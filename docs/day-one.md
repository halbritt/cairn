# Your first day with Cairn

Try carrying a decision from one conversation to the next. Then, if you
want help from other agents, ask Cairn to show you who could take the work.

- **Already connected?** Start with [your first note](#your-first-note).
- **Starting from scratch?** [Run the local example](#run-the-local-example)
  with no model account, client configuration or running Cairn service.
- **Ready to delegate?** [Preview a team](#preview-a-team) before starting work.

## Your first note

A **collection** is the set of records your connection can access. Several
projects can share one collection, so name the project when you save or
search. Ask your agent to check the connection first.

> Check that you can reach Cairn. Search for decisions about our project's
> export format. Read the full matching notes and tell me what you found.

An empty search is fine. If the tools are missing or the API is unavailable,
[connect your client](mcp/overview.md). For a first write, choose a decision
you actually made and may share with the connected model. Use this fictional
example only in a practice collection.

> Save a decision in Cairn for Orchard. Export timestamps use UTC
> so people in different time zones can compare rows. Give me the record ID
> and version.

Hosted clients can retrieve the note. Keep secrets and private material
out of it. Open a **new conversation** connected to the same collection.
Leave the answer out of your question.

> Find Orchard's timestamp decision in Cairn. Read the full note, explain
> why we chose it and give me the record ID and version.

Check that the ID and version match the write. If a decision changes, ask
the agent to [correct the existing record](guides/memory-capture.md).
The next reader can see the change in its history.

## Run the local example

On Linux, use a regular user account with Git, Go 1.25 or newer, Make,
Bash, jq and [PostgreSQL 16 or newer with pgvector](operator/deployment.md#choose-a-postgresql-setup).
From a directory where you want a checkout, run the following commands.
If you already have the source, start at `make build` in the checkout.

```sh
git clone https://github.com/halbritt/cairn.git
cd cairn
make build
bash examples/first-campaign.sh
```

The [example script](../examples/first-campaign.sh) starts its own PostgreSQL
cluster and Cairn API in a temporary directory. It saves a decision, searches
for it and reads the exact version. Look for **Orchard exports use UTC.**

One script then plays five sessions. The chief previews a team and starts
the campaign. When the lead accepts and all four roles enroll, you see
`ready`. The reviewer points to the saved decision. The documentarian cites
that proposal in the first version of the campaign brief.

```text
Documentarian brief v1: Use UTC for export timestamps.
```

The lead returns that exact brief as the result. The chief reads it back
and the lead closes the team. Look for `Team closed.` The script uses
real Cairn operations with scripted decisions. No model runs or performs
an independent review. The script removes its temporary store on exit.

To type the commands yourself or connect an agent to a running practice
store, follow the [quickstart](quickstart.md). Use the
[deployment guide](operator/deployment.md) for a store you intend to keep.

## Give your agent the skills

If your client supports skills, copy the [Cairn skill](../skills/cairn/SKILL.md)
for memory and inbox handling. Add [Cairn Coordinator](../skills/cairn-coordinator/SKILL.md)
to sessions that delegate work or lead teams. Each folder stands alone.
For example, from the checkout in Bash, set `skills_dir` to your client's
skills directory. This example uses the Codex default and skips existing skills.

```bash
skills_dir="${CODEX_HOME:-$HOME/.codex}/skills"
mkdir -p "$skills_dir"
for name in cairn cairn-coordinator; do
  if [[ -e "$skills_dir/$name" || -L "$skills_dir/$name" ]]; then
    echo "Keeping existing $name"
  else
    cp -R "skills/$name" "$skills_dir/"
  fi
done
```

Start a fresh session and check its skill list. Skills teach the agent how
to use its tools. [Connect the tools](mcp/overview.md) separately. Cairn's
[Hermes installers](hermes-lifecycle.md#installation) include the base skill
and add the coordinator when messaging is enabled (standalone
`hermes memory setup cairn` configures the memory provider only). You can also
use the [CLI directly](guides/campaign-start.md#4-preview-the-team).

## Preview a team

For one task with a known recipient, [send a request](guides/session-coordination.md).
For work that needs a lead, builder, independent reviewer and documentarian,
use a **campaign**. The session you ask is the **chief**. Any registered
session can serve, including a chat gateway.

The lead assigns the work, the builder produces a candidate and the reviewer
checks it independently. The [documentarian](guides/campaign-documentarian.md)
keeps a versioned brief with the evidence, decisions and open questions.
The lead still decides whether the work meets the request.

A real campaign needs [session registration](agent-sessions.md),
messaging (`cairn mcp --messaging` for MCP), and four available worker
sessions or [launcher slots](guides/campaign-start.md#2-configure-a-headless-launcher).
Try a read-only assignment in a project you can share with all four workers.

> Use Cairn Coordinator to preview a team for this project. Check whether
> the README's build instructions match the build files. Return the first
> mismatch with file and line references, or explain what agrees. Keep the
> work read-only. For now, show me the proposed team and stop before launch.

A preview reserves nothing. Check the workspace, who would do each job,
the model routes and any [blockers](guides/campaign-start.md#refusals-and-blocked-roles).
If a role is missing, check for idle sessions or authorized launcher capacity
in that workspace. A skill alone cannot supply workers.

## Start and check the result

Starting can consume model quota. When you're ready, ask the same session
to proceed.

> Start the previewed team for that read-only README check. Keep the start
> ID. Have the reviewer verify the evidence independently and the
> documentarian update the brief with the cited lines and any open questions.
> Return the reviewed finding and the brief's record ID and version here,
> then close the team.

Use the start ID to [check progress](guides/campaign-start.md#7-follow-progress)
even after reconnecting. If the roster changed, preview again. If the
start response was lost, retry the same request UUID and inputs to avoid
starting twice. Ask for the [result and its exact source](guides/campaign-start.md#9-record-and-read-the-reviewed-result).
Check the cited lines yourself. A recorded result and a closed team are
separate steps. Confirm the lead closed the campaign so the sessions can
take new work.
