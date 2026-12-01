# Search and inspect memory

Start with the project, the problem, and any exact terms you know. Pull the full
note before relying on its advice or changing it.

The CLI examples use the same provisioned `CAIRN_SOCKET`,
`CAIRN_AGENT_TOKEN_FILE`, and `CAIRN_COLLECTION` values as the
[capture guide](memory-capture.md#save-a-selected-note). CLI search requires
explicit task and run labels. Choose the labels for your work and keep them
consistent across related searches. In MCP, the host sets the collection, task,
and run.

## Choose how to search

Start with a lexical query. ASCII double quotes inside the query give an exact
case-sensitive body substring preference.

```sh
cairn agent --socket "$CAIRN_SOCKET" --token-file "$CAIRN_AGENT_TOKEN_FILE" search \
  --repo "$CAIRN_COLLECTION" --task storage-repair --run attempt-1 \
  'Example project "disposable clusters"'
```

With `cairn_search`, send that string as `query`. For explicit file or symbol
associations, add `--entity-file` or `--entity-symbol` in the CLI, or `entities` in
MCP. Quoting and associations rank likely matches. Verify the actual file,
symbol, or error in the current workspace. See [quoted search](../quoted-search.md)
and [entity search](../entity-search.md).

When you know the concept but lack the saved wording, add `--semantic` before the
CLI query or send `"semantic": true` with a nonempty MCP query. Read
`discovery.state` before interpreting the result.

| State | How to use the result |
| --- | --- |
| `ready` | The backend returned semantic rankings. Pull likely matches and read the source. |
| `unavailable` or `invalid_result` | Cairn labelled the lexical fallback. Try more specific terms or check the [semantic backend](../semantic-discovery.md) if you need semantic results. |
| `not_needed` | No eligible optional set needed semantic scoring. Check scope and filters before concluding the collection lacks the information. |

If you lack a starting query, use `--browse` in place of the query, or
`"browse": true` without `query` in MCP. Add `--kind decision --kind preference`
or `"kinds": ["decision", "preference"]` when you want those saved labels.
Browsing gives a bounded set of eligible previews.

To request more ranked matches, start with `--offset 0` or `"offset": 0`.
Follow `page.next_offset` for ranked results and `browse.next_offset` for
browsing. Keep the query, scope, semantic mode, filters, and declared context
fixed across pages. Each page has a new budget and reads current state. Restart
if records or semantic availability change and you need a consistent ranking.

## Pull a complete note

Read any required entries in `selected`. For a likely match in `index`, use its
complete `pull_arguments` object with `cairn_pull`. In the CLI, run the returned
`pull_command` verbatim when present. If search returns only structured
arguments, save that object as `pull.json` and use the same connection flags:

```sh
cairn agent --socket "$CAIRN_SOCKET" --token-file "$CAIRN_AGENT_TOKEN_FILE" pull < pull.json
```

The CLI returns the note under `data.selection.record`. Keep the record ID and
version for edits or history.
If you request [competing advisory positions](../advisory-conflicts.md), read all
returned positions for a marked group.

A receipt identifies a search and carries its own expansion expiry, credits,
and byte allowance. A new receipt's handles expire after 15 minutes and share
four credits across body and evidence pulls. The handle names a particular
source within that receipt. Use the same authenticated profile. Cairn checks the
version, eligibility, and destination again when it returns a body.

| What happened | Recovery |
| --- | --- |
| Pull response lost | Retry with the original `request_id` and identical arguments. An accepted retry rechecks access without spending another credit. |
| `already_delivered: true` | The client recognized an earlier delivery in this session. Use the body already in context, or request a fresh read with a new pull UUID and `force: true` in the JSON. |
| `STALE_HANDLE` after an edit or expiry | Search again and use the new pull arguments. If retrying the old search gives `STALE_PACKAGE`, use a fresh search request UUID. |
| `BUDGET_REFUSED` or no expansion room remains | Start a new search sized for the complete source and its envelope. For a narrow question about an ordinary note, a [byte span](../note-span-openings.md) can fit within remaining room. Use a new pull UUID for a different span. |
| Empty index | Check the collection, task/run labels, kind filters, and context. Broaden the query or browse. A hosted profile cannot see local-only notes. Eligible matches can also be omitted by the budget. |

Required instructions and marked competing positions need whole reads. A
preview, byte span, or source opening can omit applicability conditions and
exceptions. See [index and pull](../index-and-pull.md).

## Make room for a long source

For a whole read, start a fresh search with enough actual context room for
required selections, the source body, and response metadata. Example
`cairn_search` arguments, assuming that much room is free and your client and
API support this policy:

```json
{
  "query": "Example project disposable clusters",
  "available_tokens": 16000,
  "memory_budget_bytes": 12000,
  "inspection_policy": "first-fitting-whole/2"
}
```

Cairn counts the declared room conservatively in UTF-8 bytes.
`memory_budget_bytes` limits the response plus later pulls under its receipt.
When allocation reports `ready`, it has reserved room for the first indexed
whole source or competing group. Check the preview for relevance, then pull.
`no_whole_fits` means eligible sources existed but the budget could not fit any
of them whole. An existing receipt cannot be enlarged. The
[allocation reference](../inspection-allocation.md) explains the older `/1`
ceiling and how to check support.

## Compare earlier wording

Use `cairn_history` or `cairn agent history` with a known `record_id`. Omit
`version` to list retained version metadata, or pass a specific version to read
that body. For example, send this request shape with the actual record ID:

```json
{"record_id":"RECORD_UUID","version":1}
```

History uses a separate read allowance. It marks the result historical and still
enforces current privacy and forgetting. `PAYLOAD_UNAVAILABLE` can mean the body
was excluded. Before editing or relying on current guidance, get a fresh search
and pull. See [record history](../record-history.md).

To diagnose why a specific search ranked or omitted a note, retain the
`receipt_id`. The original profile can use
[`cairn agent explain-page`](../currentness-and-replay.md#inspect-retained-candidate-decisions)
to inspect retained candidate detail where permitted.
[Historical recompilation](../currentness-and-replay.md#recompile-a-retained-read-set)
reconstructs the old read set and still respects current disclosure restrictions.
Search and pull observations describe exposure. To assess whether the work
benefited, review the result separately.
