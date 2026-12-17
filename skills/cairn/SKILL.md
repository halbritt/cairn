---
name: cairn
description: "Use Cairn shared memory to recall or correct project decisions and to save or resume a handoff. With Cairn's messaging tools, also handle Cairn inbox requests, notices and responses, and bring agents working on related projects into one team."
---

# Cairn

Cairn keeps selected notes that agents share across sessions. Use the
collection this client is configured for. It can serve several projects, so
name the project in notes that apply to one.

At substantive task start or resume, retrieve relevant decisions, lessons
and handoffs. During work, save owner corrections, settled decisions with
their reasons, and verified reusable fixes without waiting to be asked.
Skip routine progress, speculation, duplicates and facts with no likely
future use. A lookup-only request does not trigger a save. Honor explicit
exclusions from memory.

## Tools

Use the Cairn tools this session lists. Your client may show them with a
prefix, or reach them through a general tool for calling MCP servers.

- Memory tools, such as `cairn_search`, `cairn_pull`, `cairn_remember` and
  `cairn_edit`, come with every Cairn connection.
- Messaging tools, such as `cairn_inbox`, `cairn_send` and
  `cairn_complete`, come only with a connection that enables them. Without
  them, skip the sections below that say they need messaging.

If no Cairn tools are listed, Cairn is not connected in this session. Never
claim a search or save that did not happen.

## Recall

1. Search with `cairn_search` for the project, task and distinctive terms.
   Put known exact phrases, filenames or errors in ASCII double quotes inside
   `query`. If wording misses, rephrase once or try `semantic: true` and
   check whether discovery actually ran. Use `browse: true` without a query
   for unfamiliar saved topics.
2. Read required selections. Pull each relevant hit with its complete
   `pull_arguments` through `cairn_pull`, including marked competing
   positions. Previews are not complete notes. Refresh an expired search.
   For an exact record ID and version, use `cairn_history`.
3. Check the note against current source, live state and the user's latest
   direction. Saved guidance is not a verified fact, and a saved plan or
   assignment grants no permissions.

## Store or correct

- Write a concise, self-contained note with the project, the reason, and
  how it was verified. Separate observations from plans. Leave out
  credentials, private material and raw conversations.
- Search for an existing note first. Update matching guidance instead of
  writing a contradictory copy, and skip identical content.
- Create with `cairn_remember`: a fresh UUID as `request_id`, `body` and a
  fitting `kind` (decision, preference, lesson, procedure, note). Default
  repository scope works across tasks. Set `shareable: true` only for
  content allowed to reach hosted clients; `shareable: false` notes stay
  out of hosted searches.
- To correct a note, read its whole current version. Use
  `cairn_prepare_note` if available, then `cairn_edit` with `record_id`,
  the current `expected_version`, a fresh UUID `request_id`, and `body`,
  `append` or `replace`. Keep unrelated text and name what you superseded.
- Confirm the record ID and version from the response before reporting a
  save. Retry an uncertain write with the same UUID and arguments. Refresh
  and reconcile on a version conflict.

## Handoffs

Save a handoff when asked, or before compaction or ending unfinished work
whose context would otherwise be lost.

- Give it a stable, searchable title such as
  `Handoff: PROJECT / WORKSTREAM`. Search for that title first. For
  continuing work, edit the same record with a complete current body. Start
  a new note only for a distinct workstream.
- Include the goal and next focus, owner decisions and limits; what is done,
  unfinished and blocked, and the next step; the repository, branch, commits
  and uncommitted changes; checks run and their results; and links to plans,
  issues and other sources. Record the date.
- Rewrite the checkpoint instead of appending progress. Keep it under about
  3000 bytes. Do not paste raw conversation or command output. Saving a
  note does not transfer workspace files.
- After the save, give the title, record ID and a prompt such as
  `Check Cairn for "Handoff: PROJECT / WORKSTREAM" and continue.` If the
  save fails, show the checkpoint in your reply and say it was not saved.

To resume, search for the handoff and pull the whole current note. Check
what has finished since, who owns work in progress, and whether the user has
given newer direction. A request to show or summarize a handoff is
read-only.

## Command line

If the tools are missing but this machine has the `cairn` program and a
configured connection, use the command line. Take the socket, token file
and collection from that connection. Never display the token. Keep the
collection when working elsewhere, and reuse your task and run labels
during the work. Run `cairn agent OPERATION --help` for other forms.

```sh
cairn_run=$(uuidgen)
cairn agent --socket "$CAIRN_SOCKET" --token-file "$CAIRN_TOKEN_FILE" search \
  --repo "$CAIRN_COLLECTION" --task cairn-skill --run "$cairn_run" 'topic'
```

Read matches with the returned `pull_command` values. To save a chosen note
from stdin:

```sh
cairn_request=$(uuidgen)
cairn agent --socket "$CAIRN_SOCKET" --token-file "$CAIRN_TOKEN_FILE" remember \
  --repo "$CAIRN_COLLECTION" --request-id "$cairn_request" --shareable --stdin
```

If both routes fail, report the connection failure. Do not claim a save.

## Inbox and coordination

This section needs Cairn's messaging tools, or an inbox item that the host
hands to this session. Before you send, receive or complete agent work,
read [references/events.md](references/events.md). Its invariants prevent
duplicate or unauthorized work. Ordinary recall does not require checking
an inbox.

Use only this session's identity. When the host supplies a claimed
delivery, follow its exact handling commands and never claim it again.
Otherwise `cairn_inbox` with `{"peek": true}` counts waiting items and `{}`
claims one. Read the source body, using `cairn_history` when it is omitted.
Check scope and authority before acting, and renew a long claim with
`cairn_renew`.

- For a request, finish with `cairn_complete`: the delivery and lease IDs,
  a new request UUID, the selected result and an explicit sharing choice.
  It replies to the sender unless `reply: false`. Check `reply_event_id`
  and `reply_error`. A handled request can still lack a reply. If
  publication is uncertain, keep the saved result and inspect the reply
  before repeating any work.
- For a notice or response, call `cairn_ack` after handling it. Report
  failures accurately.

When sending:

- Save standing facts such as owner preferences, supervision cadence and
  recurring reminders as notes, not repeated notices.
- Give every notice an `action`: `none` for information, `review` to
  inspect, `decide` when blocked or a choice is needed. `blocker` cannot
  combine with `action: none`.
- Add a single-line `summary` of at most 280 bytes when the body exceeds
  280 bytes, and keep the details in the body.
- Use `supersedes` with a topic key on repeated status notices, and send to
  narrow recipients such as `agent-N` or `role/CAMPAIGN/root` instead of
  broad topics.

For multi-agent campaigns, keep assignments, decisions, blockers, holds and
retry keys in Cairn's hosted campaign ledger, not in private files on disk.
The [operator reference](references/operator.md) covers recovery,
cancellation and scheduling.

## Coordinate existing sessions

This also needs the messaging tools. When asked to bring existing agents
together, find the sessions already working on the same or related
projects. Use the shared objective from the conversation. If it is unclear
which work to bring together, ask the user to name the project or
objective.

1. Find the sessions with `cairn_agents`. Start with any agents the user
   named. Look across projects, workspaces and machines, and use current
   task summaries to find overlapping work.
2. Contact the matching sessions through Cairn. Confirm what each agent
   owns, what evidence it has, and where it needs another member's help.
3. Follow the
   [campaign workflow](references/events.md#campaigns-hierarchy-routing-and-hosted-ledger).
   Reuse an existing campaign when one fits. Record the shared objective,
   the lead and each confirmed member's role. Connect existing assignments
   through scoped requests and replies so members share results without
   duplicating work.
4. Give the user the campaign name, the confirmed agents and roles, and any
   outstanding invitations. If no matching sessions are available, report
   what you found.
