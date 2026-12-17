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

Use only the Cairn tools this session lists. Your client may show them with
a prefix, or reach them through a general tool for calling MCP servers.

- Memory tools include `cairn_search`, `cairn_pull`, `cairn_remember`,
  `cairn_edit` and `cairn_history`. A client can grant only some of them,
  for example only search and pull. Then do not offer to save.
- Messaging tools are present only when the connection enables them, for
  example `cairn_inbox`, `cairn_send` and `cairn_complete`. Sections below
  that need Cairn's messaging tools say so; skip them without those tools.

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
  how it was verified. Leave out credentials, private material and raw
  conversations. Search first; update a matching note instead of writing a
  contradictory copy, and skip identical content.
- Create with `cairn_remember`: a fresh UUID as `request_id`, `body` and a
  fitting `kind` (decision, preference, lesson, procedure, note). Keep the
  default repository scope for guidance other tasks should find. Notes are
  local unless you set `shareable: true`; set it for content that other
  agents, including hosted ones, may read.
- To correct a note, read its whole current version. Use
  `cairn_prepare_note` if available, then `cairn_edit` with `record_id`,
  the current `expected_version`, a fresh UUID `request_id`, and `body`,
  `append` or `replace`. Keep unrelated text and name what you superseded.
  On `VERSION_CONFLICT`, pull the new version, reconcile your change with
  it, and edit again.
- Confirm the record ID and version from the response before reporting a
  save. Retry an uncertain write with the same UUID and arguments.

## Handoffs

Save a handoff when asked, or before compaction or ending unfinished work
whose context would otherwise be lost. Other sessions find it only in this
form: `cairn_remember` with `kind: note`, the default repository scope,
`shareable: true`, and the first body line `Handoff: PROJECT / WORKSTREAM`.
Search for that title first and edit the existing note for continuing work.
Read [references/handoffs.md](references/handoffs.md) for what to include,
how to report the save, and how to resume.

## Command line

If the tools are missing but this machine has the `cairn` program and a
configured connection, use it. Take the socket, token file and collection
from that connection, and never display the token. Run
`cairn agent OPERATION --help` for other forms.

```sh
cairn agent --socket "$CAIRN_SOCKET" --token-file "$CAIRN_TOKEN_FILE" search \
  --repo "$CAIRN_COLLECTION" --task cairn-skill --run RUN_UUID 'topic'
```

Read matches with the returned `pull_command` values. To save a chosen note
from stdin, use `remember --repo "$CAIRN_COLLECTION" --request-id UUID
--stdin` in place of `search`, adding `--shareable` as for `cairn_remember`.
If both routes fail, report the connection failure and do not claim a save.

## Inbox and coordination

This section needs Cairn's messaging tools, or an inbox item that the host
hands to this session. Before you send, receive or complete agent work, read
[references/events.md](references/events.md); its invariants prevent
duplicate or unauthorized work. Ordinary recall does not require checking
an inbox.

- Use only this session's identity. When the host supplies a claimed
  delivery, use its exact commands and never claim it again. For a request,
  prefer its `finish_reply` command with the result on stdin.
- Otherwise `cairn_inbox` with `{"peek": true}` counts items and `{}` claims
  one. If the body is omitted or truncated, read the source with
  `cairn_history` as the reference describes.
- Finish a request with `cairn_complete`: a fresh UUID as `request_id`, the
  `delivery_id` and `lease_id` from the claim, and the result as `body`. Add
  `summary` (one line, at most 280 bytes) when the result is longer than
  280 bytes, or the reply fails after completion. Check `reply_event_id`
  and `reply_error`.
- Settle a notice or response with `cairn_ack` after handling it.

To bring existing sessions together into one team, follow
[Bring sessions together](references/events.md#bring-sessions-together).
