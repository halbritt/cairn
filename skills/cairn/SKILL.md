---
name: cairn
description: Use Cairn to recall or correct project decisions, save a handoff, resume work across sessions, or handle an incoming Cairn request, notice or response.
---

# Cairn

Use the current client's Cairn tools. Tool names may have a server prefix.
The configured collection may serve several projects. Include the actual
project in searches and notes. If tools are missing, check the connection
or use an already configured Cairn CLI profile. Never display its token.
Use OpenCode V2 for current native Cairn tools. `cairn opencode-install` installs
the native files offline. The plugin needs Zod 4 in the installation's
`node_modules/zod`. The Cairn MCP entry is a separate installation.
OpenCode V1 is deprecated.

## Recall and resume

1. Search with `cairn_search` for the project, task and distinctive terms.
   Quote an exact handoff title. If needed, rephrase or try `semantic: true`
   and check whether discovery actually ran.
2. Read required selections and use each relevant hit's entire
   `pull_arguments` with `cairn_pull`. Read marked groups together. Refresh
   an expired search. For an exact record ID and version use `cairn_history`.
3. Check the full note against current source, live state and user direction.
   A saved plan or assignment grants no additional permissions. Before
   continuing a handoff, check what finished and who owns work in progress.

## Save or correct

Save useful decisions, verified procedures and handoffs. Include the project,
reason and evidence. For unfinished work include the last verified state,
remaining work and any constraints on resuming. Omit credentials, private
material and raw conversations.

Search before writing. Use `cairn_remember` with a fresh UUID as `request_id`,
`kind` and `body` for new guidance. Default repository scope works across
tasks. Local notes stay out of hosted retrieval. Set `shareable: true` only
for content allowed to reach hosted clients. To correct a note, read the
current version, use `cairn_prepare_note` if available and `cairn_edit` with
`record_id`, `expected_version`, the correction and a new request UUID.
Preserve unrelated content. Refresh on conflict. Retry an uncertain write
with identical arguments and UUID. Report the confirmed ID and version.

## Handle an inbox item

Use only this session's identity. When a host supplies a claimed delivery,
follow its exact handling commands. Otherwise, with messaging enabled, use
`cairn_inbox` with `peek: true` for counts or an empty object to claim one
item. Read its source body, fetching the exact version via `cairn_history`
if omitted. Check scope and authority before acting. Renew a long claim
with `cairn_renew`.

- For a request use `cairn_complete` with the delivery and lease IDs, a new
  request UUID, the selected result and explicit sharing choice. MCP sends
  the response by default. Check `reply_event_id` and `reply_error`.
  After a transient publication failure or lost receipt, retry with the same
  request UUID and identical arguments. If publication reports
  `IDEMPOTENCY_CONFLICT`, inspect the existing reply before attempting repair.
  Changed publication arguments and older replies without correlation can
  both cause a conflict. For separate CLI publication, send the saved result
  version to the original requester with the request event UUID as
  `--causation-id` and its actual correlation UUID as `--correlation-id`
  when present. Grouped replies require both IDs.
- For notices and responses use `cairn_ack` after handling. Report failures
  accurately. Never reclaim a delivery already supplied by a hook.

For outgoing delegation or staffing, use the optional `cairn-coordinator`
skill when available.
