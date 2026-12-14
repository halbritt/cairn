# Explain a historical receipt

`cairn agent explain` summarizes one search receipt you own, or compares two.
It reads the receipt's complete [explain-page](../currentness-and-replay.md#inspect-retained-candidate-decisions)
chain with your own profile and reports only what the receipt recorded. It
does not rerun the search, reconstruct a score or infer a rank. Today's search
is not an explanation of yesterday's result.

```sh
cairn agent --token-file "$HOME/.local/share/cairn/hosted-agent.token" explain \
  --receipt RECEIPT_UUID --record RECORD_UUID
```

Use the profile and destination that created the receipt. Another profile, or a
receipt from another scope, is refused.

## What one receipt shows

The command follows every explain-page from the start. The chain is complete
only when all of these hold. Otherwise it fails with `REPLAY_INCOMPLETE` and
prints nothing else:

- Every page names the same receipt, seal, coverage and explanation version.
- Entries strictly ascend by record ID and version across pages, with no record
  listed twice.
- Each continuation cursor names the last entry of its page.
- The last page carries no cursor.
- Every page that continues returns at least one entry, and the chain holds at
  most 10,000 candidates, the API's retained bound. The API also limits each
  page by encoded size, so a page can hold fewer entries than `--page-size`
  asks for and a long receipt can need more than 100 pages.
- The seal is `blake3:` followed by 64 lowercase hexadecimal characters.

If the API refuses any page because a retained member was withdrawn or is no
longer disclosable to you, the whole inspection is unavailable
(`PAYLOAD_UNAVAILABLE`). No partial summary, counts or rows are printed.

For each evaluated record, the summary reports the recorded facts:

| Field | Meaning |
| --- | --- |
| `version` | The record version the receipt evaluated. |
| `rank` | The recorded pre-packing rank. A recorded `0` is shown as `rank_state: unranked` with no rank. |
| `reason` | The recorded reason, verbatim, such as `INDEXED` or `OPTIONAL_BUDGET`. |
| `outcome` | A grouping of the reason: `delivered` (`SELECTED`), `previewed` (`INDEXED`), `omitted_budget`, `omitted_offset`, `omitted_redundant`, `not_matched` or `excluded`. |
| `previewed` | `yes` for a recorded preview, `delivered_in_package` for a record selected whole, otherwise `no`. |
| `cost_bytes` | The recorded packing cost. Without a recorded cost, it is null and `cost_state` is `unknown`. This is not the cost of a later pull. |
| `opened` | `unknown`, unless `--open` evidence binds a whole pull to this receipt. |

`--record` reports a record even if the receipt did not evaluate it. Such a
record shows `evaluated: unknown`: the receipt does not say whether the record
existed then or why it was not evaluated. Records skipped before evaluation,
such as private, inactive or out-of-scope ones, are never listed.

The receipt-level summary counts records by outcome and reason, ranked and
unranked records, and records without a recorded cost. `--rows` limits how many
candidates are listed; the counts always cover the whole chain.

## Previews, opens and semantic state

Explain-pages record neither the semantic discovery state nor whether you
opened a record. Without extra input, both are `unknown`.

`--search FILE` takes your saved `agent search` output for the receipt. It is
accepted only when its receipt ID and seal match and it lists exactly the
records the receipt recorded as `INDEXED`, with the same versions and body
digests. The summary then reports `semantic.state` from its `discovery` field:
`ready` or `not_needed` (not degraded), `unavailable` or `invalid_result`
(degraded, lexical fallback), or `not_requested` when the search did not ask for
semantic discovery.

`--open FILE` takes a JSON object with `pull_arguments`, copied from that
search, and `result`, your saved output of a whole `agent pull` made with
them:

```json
{"pull_arguments":{"request_id":"...","receipt_id":"RECEIPT_UUID","handle":"..."},"result":{"schema":"cairn.response/1","ok":true,"data":{"selection":{"record":{"record_id":"...","version":1,"body":"..."}}}}}
```

It is accepted only when the pull arguments name the receipt, and the pulled
record version is one the receipt previewed or delivered. The body must also
match the digest the receipt retained. The record then shows
`opened: caller_evidence`. You supply this evidence; the API does not attest
it. A partial pull, another receipt's pull or an edited body is refused.

## Compare two receipts

Give `--receipt` twice. Both chains are read completely first. If either chain
is incomplete, refused or unavailable, the comparison fails.

```sh
cairn agent --token-file "$HOME/.local/share/cairn/hosted-agent.token" explain \
  --receipt FIRST_RECEIPT_UUID --receipt SECOND_RECEIPT_UUID --record RECORD_UUID
```

For each record evaluated by either receipt, the comparison names the recorded
facts that differ: `version`, `rank`, `reason` and `cost_bytes`. When only one
side recorded a cost it reports `cost_unknown_on_one_side`, not a change. A
record evaluated by only one receipt is `only_first` or `only_second`. The other
receipt does not say why it was absent. `counts` totals each change and the
unchanged records. `differences` lists changed records up to `--rows`.
`--search` and `--open` apply to whichever receipt they name.

## Limits

- The summary is historical diagnostic metadata. It is not a reconstruction,
  proof of relevance or permission to act.
- The seal is reported, not verified. To check ranking against the original
  query, use `recompile` separately.
- Completeness relies on the API's `more` flag on each page. The command checks
  the order, cursors and seal it can see.
- Each `--search` and `--open` file is read up to 8 MiB. A larger file is
  refused without reading the rest.
- Receipts with expired candidate detail or unsupported explanation formats
  refuse as `explain-page` does.
