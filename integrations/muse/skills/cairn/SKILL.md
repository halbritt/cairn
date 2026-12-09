---
name: cairn
description: "Use for shared memory, checkpoints, durable agent inbox events, or a request to ‘form voltron’ and bring agents already working on related projects into one Cairn-coordinated team."
---

# Cairn shared memory and agent events

For a live campaign lead replacement, follow the cairn-successor skill when
your harness provides it. This plugin copy stays close to the shared skill in
skillpack (`skills/cairn`), so check that source before editing this copy.

One installed collection serves all projects and agents. Handle connection and
scope details yourself; include the actual project in project-specific notes.

At substantive task start or resume, retrieve relevant decisions, lessons and
handoffs; check them against current source and the user's latest direction.
During work, save meaningful owner corrections, settled decisions and reasons,
and verified reusable fixes without waiting for a save request. Skip routine
progress, speculation, duplicates and facts with no likely future use. Before
compaction or ending unfinished work, save a checkpoint if context would be
lost; use the `handoff` skill for checkpoint contents and resume. A lookup-only
request does not trigger storage. Honor explicit exclusions from memory.

Prefer native `cairn_search`, `cairn_pull`, `cairn_remember` and `cairn_edit`;
discover them if needed. Harnesses may prefix tool names; Agy uses
`call_mcp_tool` with `ServerName: "cairn"`, `ToolName` and `Arguments`. In
Muse these tools come from this plugin's `cairn` MCP server, so use the
Cairn tools your session lists. If no Cairn tools are listed, the plugin is
not loaded in this session. Use the CLI fallback below instead of claiming a
search or save happened.

## Recall

Search the topic; quote known exact phrases, filenames or errors in ASCII double
quotes inside `query`. Read required selected context and pull relevant matches
with their complete `pull_arguments`, including marked competing positions.
Previews are not complete notes. Distinguish saved guidance from verified facts.
If wording misses, reformulate once or try `semantic: true` and check for a
labelled lexical fallback. Use `browse: true` without a query for unfamiliar
saved topics.

## Store or correct

- Select a concise, self-contained note with project, source/verification
  context and decision rationale. Distinguish observations from plans. Exclude
  secrets, private Council content and raw sessions.
- Search for an existing note first; pull it before correcting. Update matching
  guidance rather than making contradictory copies; skip identical content.
- Create with `cairn_remember`: fresh UUID `request_id`, `body`, fitting `kind`
  (decision, preference, lesson, procedure, ...), `shareable: true` and default
  `repository` scope for shared guidance. `shareable: false` marks explicitly
  local-only notes, which hosted searches will not see.
- Correct with `cairn_edit`: `record_id`, current `expected_version`, fresh UUID
  `request_id`, and `body`, `append` or `replace`. Read the whole note before
  replacing its body. Preserve unrelated text and name superseded guidance.
- Confirm success from the response before reporting a save. Reuse the same UUID
  and arguments after an uncertain write; refresh and reconcile version conflicts.

## CLI fallback

Use the existing hosted profile if native tools are unavailable. The repository
below names the shared collection even when working elsewhere. Reuse task/run
labels during the work; run `cairn agent OPERATION --help` for other forms.

```sh
cairn_run=$(uuidgen)
cairn agent --token-file "$HOME/.local/share/cairn/hosted-agent.token" search \
  --repo "$HOME/git/cairn" --task cairn-skill --run "$cairn_run" 'topic'
```

Read matches with the returned `pull_command` values. For a chosen note on stdin:

```sh
cairn_request=$(uuidgen)
cairn agent --token-file "$HOME/.local/share/cairn/hosted-agent.token" remember \
  --repo "$HOME/git/cairn" --request-id "$cairn_request" --shareable --stdin
```

If both interfaces fail, report the connection failure; do not claim a save.

## Form Voltron

When the user says **“form voltron”**, bring live agents already working on
the same or related projects into one Cairn-coordinated team. Use the shared
objective from the conversation. If it is unclear which work to bring
together, ask the user to identify the project or objective.

1. Find the sessions with `cairn_agents` or `cairn agents list`. Start with
   any agents the user named. Look across project names, workspaces, machines
   and harnesses. Use current task summaries to identify overlapping work.
2. Contact the matching sessions directly through Cairn. Confirm what each
   agent owns, what evidence it already has, and where it needs another
   member's help. For example, a Windows GUI operator and a Linux capture
   operator may already hold both halves of the same experiment.
3. Follow the [campaign workflow](references/events.md#campaigns-hierarchy-routing-and-hosted-ledger).
   Reuse the team's existing campaign when one fits. Record the shared objective,
   the lead, and each confirmed member's role. Connect existing assignments
   through scoped requests and replies so members can exchange results
   without duplicating work.
4. Give the user the campaign name, confirmed agents and roles, and any
   outstanding invitations. If no matching sessions are available, report
   what you found.

## Agent coordination

When the task sends, receives or completes agent work, read
[references/events.md](references/events.md) first. Its invariants section
lists the rules that prevent duplicate or unauthorized work.

**Sender & scoping rules (pull vs. push):**
- Pull standing facts instead of broadcasting them: store owner preferences,
  supervision cadence, and recurring reminders as repository-scoped Cairn
  records (`cairn_remember` / `cairn_edit`) or stable docs, not repeated
  `agent_event` pushes.
- Require `action` on every `notice` (`none` for pure FYI, `review` to
  acknowledge/inspect, `decide` when blocked or a choice is needed); `blocker`
  cannot combine with `action: none`.
- Require `--summary` / `summary` (`<= 280` single-line UTF-8 bytes) whenever
  the body or referenced record exceeds 280 bytes; keep details in the record
  body.
- Use `--supersedes TOPIC_KEY` on repeatable status/progress notices so newer
  updates supersede older pending ones, and target narrow recipients (`to:
  agent-N` / `role/CAMPAIGN/root`) or scoped topic subscriptions
  (`--direct-reports-only`, `--subtree-only`, `--actions`, `--blockers`) rather
  than unfiltered broadcasts.
- For persistent multi-turn sessions (`claude`/`codex`), use the `cd1` compact
  line-DSL for message bodies without duplicating envelope fields (`kind`,
  `from`, `to`, `action`, `summary`, `supersedes`, `blocker`, deadlines); pass
  `--plain` (or concise prose) for 1-shot cold starts or unprimed peers.

For multi-agent campaigns (`cairn team` / `cairn ledger`), track assignments, decisions,
blockers, holds and operation idempotency in Cairn's hosted campaign ledger—do
not keep private intent, result or receipt files on disk. For the local
operator's recovery, cancellation and scheduling commands, read
[references/operator.md](references/operator.md). Ordinary recall does not
require checking an inbox.

Use the event reference's task-scoped source recipe for new one-off assignments;
repository-wide memory remains the default for reusable guidance.
