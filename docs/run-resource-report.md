# Run resource report: cost per accepted assignment

One offline command joins retained local evidence into a per-campaign
`cairn.run-resource-report/1` document: worker, coordinator, recall-selector
and capture-selector cost per accepted assignment, retries as a dimension,
coverage per source, and owner-burden counts beside (never inside) token
costs. It uses only retained local evidence. It never calls a live API or
provider, never scans a home directory, and emits no message bodies, prompts,
commands, assessment reasons, lease identifiers, or credentials.

```sh
# 1. Export retained store evidence (local operator command, payload-free).
cairn resource-export --campaign CAMPAIGN \
  --since 2026-12-01T00:00:00Z --until 2026-12-08T00:00:00Z REPO \
  > evidence.json

# 2. Join it, explicitly selected transcripts/annotations, offline.
python3 -B scripts/run_resource_report.py \
  --manifest manifest.json --campaign CAMPAIGN \
  --since 2026-12-01T00:00:00Z --until 2026-12-08T00:00:00Z \
  --output report.json
```

## Contracts

- `cairn.resource-evidence/1` — output of `cairn resource-export`. One bounded
  repeatable-read snapshot for one repository and campaign: assignment,
  delivery, every wake/native/delegation attempt, reissue edges, run receipts,
  every assessment version, run-retrieval links, and every linked
  recall/capture selector observation with nullable usage. It also exports
  `unlinked_dispatch_deliveries`: deliveries of the campaign's journaled
  send/publish events and direct campaign-bound request publications in the
  window that no current ledger item names, with
  their attempts and selector observations and the gap
  `campaign_dispatch_events_not_linked_to_current_items`. `--max-rows`
  bounds every exported row, selector calls and delegation attempts
  included; each query reads at most one row past the remaining budget, and
  an exceeded bound fails explicitly. It is a local operator command only;
  no localapi or MCP surface exposes it, and no migration backs it.
- `cairn.resource-manifest/1` — operator-selected inputs: evidence files,
  transcript files with SHA-256 and an explicit assignment or campaign
  association (`source` and `method` required), explicit manifest usage
  observations, assignment-to-receipt links, dispatch links, owner
  observations, role and owner coverage declarations, and an optional pinned
  rate table. Campaign membership alone
  never assigns a session or its usage to a campaign.
- `cairn.run-resource-report/1` — the report. Output files are created
  exclusively with mode 0600. Assignment and delivery identities are opaque
  hashes.

## Accounting rules

- **Population.** Unique campaign assignment keys created in `[since, until)`,
  followed through the stated evidence cutoff. An exported assignment with a
  missing or unparseable `created_at` cannot be placed in the window; it is
  excluded with the gap `assignment_without_created_at`. The report shows
  scheduled, attempted, total attempts, retry attempts, accepted, rejected,
  not-attempted, unknown, still-open, and unlinked dispatch delivery counts,
  plus the cutoff and this rule.
- **Acceptance.** Only the assignment's final linked receipt classifies it.
  Receipts are linked by wake attempts on the assignment's deliveries
  or by manifest `assignment_receipts`. When attempts are present, select
  the latest by `created_at` before checking its receipt. If the latest
  attempt lacks a receipt or the evidence disagrees on the final receipt,
  the outcome is `unknown`. If there are linked receipts but the final one
  cannot be established, the gap is `final_receipt_ambiguous`. With no
  recorded attempts, a lone linked receipt or a single manifest entry with
  `"final": true` identifies the receipt. If multiple assignments would be
  accepted from the same receipt, each has outcome `unknown` with the gap
  `shared_final_receipt` until they have distinct acceptance evidence.
  Within the final receipt the highest assessment version (versions are
  monotonic) observed before the cutoff decides. A later re-assessment of a
  superseded attempt never overrides the final attempt; it adds the gap
  `earlier_attempt_reassessed_after_final`. Ledger `completed`, a handled
  delivery, a successful exit, or an earlier accepted attempt never count as
  accepted on their own. No assessment means `unknown` plus a stated gap.
- **Native sessions and receipt bindings.** Native session attempts never
  carry a receipt, so an assignment delivered in a native session stays
  `unknown` unless the manifest binds a receipt to one of its attempts. An
  `assignment_receipts` entry with `attempt_namespace` (`wake`, `native`, or
  `delegation`) and `attempt_id` binds its receipt to that exported attempt,
  which then counts as if it carried the receipt; the latest-attempt rule
  above still applies, so a binding on an earlier attempt does not classify
  the assignment. A binding whose attempt is not in the export, or is not an
  attempt of that assignment, leaves the assignment `unknown` with the gap
  `receipt_binding_attempt_not_in_export` or
  `receipt_binding_attempt_not_owned`. A binding is refused when it
  contradicts the receipt the attempt carries, binds one attempt to two
  receipts or one receipt to two attempts, or names a receipt that another
  attempt of an assignment in the population already carries. Validation
  checks every observation of the attempt across the evidence files. A
  receipt recorded in any observation counts as carried, including when an
  earlier observation has no receipt. Conflicting receipt IDs, ownership,
  or creation times leave affected acceptance unknown with a gap. A bound
  receipt counts for every assignment that owns the attempt, so
  `shared_final_receipt` still applies.
- **Role coverage.** Usage comes from four roles: `worker`, `coordinator`,
  `recall_selector`, and `capture_selector`. A role counts as complete only
  when the manifest's `role_coverage` declares it `complete: true` with
  `source` and `method`: every usage of that role in the window is in the
  supplied sources. A declared-complete role with no observations incurred
  none. An undeclared or incomplete role may have incurred usage that no
  source shows, so it never counts as zero: every figure spanning it is
  `null` with the reason `role_coverage_missing:<role>`, and its known sums
  remain lower bounds. The report's `role_coverage` block shows each role's
  declaration and observation count.
- **Cost per accepted assignment.** All attributable campaign cost, including
  failures, retries, and campaign-level shared overhead, divided by the unique
  accepted assignments. An exact figure (each token field and the
  provider-reported USD) appears only when the accepted count is positive, no
  assignment outcome is unknown, every unlinked campaign dispatch is
  resolved, every role is declared complete, and every usage field of the
  supplied observations is complete. Otherwise the figure is `null` with
  reasons, and `known_sum` remains as the lower bound of the numerator.
  Missing provider cost never hides known tokens.
- **Unlinked dispatches.** The ledger keeps only an item's current event and
  delivery, so a re-dispatch under the same item key hides the earlier one;
  item-less campaign sends have no item at all. Their deliveries, attempts,
  and selector usage come from `unlinked_dispatch_deliveries`. Their usage
  counts at campaign level, their attempts count in `total_attempts`, and
  while any stays unresolved, exact ratios are `null` with the reason
  `unlinked_campaign_dispatches`. A manifest `dispatch_links` entry resolves
  one event: `assignment_key` attributes its deliveries (and so their
  attempts, receipts, and selector usage) to that assignment, or
  `"campaign_overhead": true` declares it shared campaign cost.
  Contradictory declarations for the same event are refused.
- **No silent zero.** A null usage field means unobserved. Exact `total` is
  null with `missing_records` and gap reasons; `known_sum` is the observed
  lower bound. No observed responses is not observed zero unless the selected
  source declares complete coverage. Negative, non-integer, or non-finite
  usage is refused as malformed input.
- **Retries are a dimension.** Attempts after the first for an assignment are
  retry attempts. Usage linked to them appears under `by_dimension.retry`, a
  subset of the campaign totals; it is never added a second time. Wake,
  native, and delegation attempt identifiers are distinct namespaces.
  Selector observations carry a bare attempt UUID; it attributes their
  usage to an attempt only when it names exactly one exported attempt,
  otherwise the usage stays without attempt attribution and the gap
  `selector_attempt_not_in_export` is stated.
- **Token fields stay separate.** `input`, `cached`, `write`, `output`, and
  `reasoning` are never summed into one synthetic total, because cached and
  reasoning tokens may be subsets of other fields. Shared or coordinator usage
  counts once at campaign level. It is never split between events or campaigns
  by input-token equality or byte share; unallocatable cross-campaign usage
  stays unallocated and suppresses exact campaign ratios.
- **Money stays separate.** Provider-reported USD, estimated API-equivalent
  USD from the manifest's pinned rate table, and subscription token
  consumption are three different things. Estimates are labelled estimates,
  computed with decimal arithmetic, and never merged with provider-reported
  totals. Subscription usage is token consumption, not a measured API bill.
- **Owner burden.** `owner_visible_deliveries`, `intervention_asks`, and
  `corrective_replies` come only from explicit manifest annotations with a
  stable observation identity, campaign, timestamp, kind, `source`, and
  `method`, and no message text. An agent inbox delivery or a generic owner
  turn is not evidence. Counts are reported beside token costs and are never
  merged into them, and no reading-time conversion is applied. Exact totals
  require a manifest coverage declaration per kind; otherwise the exact total
  is null and the observed count is a lower bound with a stated gap.

## Manifest shape

```json
{
  "schema": "cairn.resource-manifest/1",
  "campaign": "example",
  "repo": "REPO",
  "evidence_files": ["evidence.json"],
  "transcripts": [
    {"path": "worker.jsonl", "harness": "codex", "sha256": "…",
     "role": "worker", "assignment_key": "item-1",
     "source": "retained transcript", "method": "explicit selection",
     "complete": true}
  ],
  "assignment_receipts": [
    {"assignment_key": "item-1", "receipt_id": "UUID", "final": true,
     "source": "operator note", "method": "explicit link"},
    {"assignment_key": "item-2", "receipt_id": "UUID",
     "attempt_namespace": "native", "attempt_id": "UUID",
     "source": "operator note", "method": "receipt of the native turn"}
  ],
  "dispatch_links": [
    {"event_id": "UUID", "assignment_key": "item-1",
     "source": "dispatch log review", "method": "explicit link"},
    {"event_id": "UUID", "campaign_overhead": true,
     "source": "dispatch log review", "method": "explicit link"}
  ],
  "usage_observations": [
    {"observation_id": "obs-1", "role": "coordinator", "campaign": "example",
     "tokens": {"input": 100, "cached": null, "write": null,
                "output": 10, "reasoning": null},
     "source": "provider export", "method": "explicit selection",
     "complete": false}
  ],
  "owner_observations": [
    {"observation_id": "own-1", "campaign": "example",
     "kind": "intervention_ask", "at": "2026-12-02T00:00:00Z",
     "source": "reviewer annotation", "method": "manual count"}
  ],
  "owner_coverage": {
    "intervention_ask": {"complete": true,
                         "source": "reviewer annotation",
                         "method": "manual count"}
  },
  "role_coverage": {
    "worker": {"complete": true, "source": "retained transcripts",
               "method": "every worker session of the campaign selected"},
    "coordinator": {"complete": true, "source": "retained transcripts",
                    "method": "lead session selected"},
    "recall_selector": {"complete": true, "source": "resource export",
                        "method": "hook observations linked by export"},
    "capture_selector": {"complete": true, "source": "resource export",
                         "method": "hook observations linked by export"}
  },
  "rates": {"source": "pinned price page, 2026-12-01",
            "models": {"model-name": {"input_per_mtok_usd": "3.00",
                                      "output_per_mtok_usd": "15.00"}}}
}
```

Paths are relative to the manifest file. Symlinks, hash mismatches, duplicate
conflicting observations, contradictory campaign or repository values, owner
observations carrying text fields, coverage declared complete without
`source` and `method`, unknown roles, dispatch links that name both an
assignment and campaign overhead, and contradictory receipt bindings are
refused.

## Limits

- Historical gaps stay visible. This report adds no live collection, hook, or
  dashboard, and does not revive the retired token panel.
- Successful report generation does not prove an efficiency improvement; it
  states what retained evidence supports and what it does not.
- Stop using it by not invoking it; `scripts/coordinator_load_report.py`
  remains the coordinator-only report.
