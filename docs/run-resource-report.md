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
  recall/capture selector observation with nullable usage. Exceeded
  `--max-rows` fails explicitly. It is a local operator command only; no
  localapi or MCP surface exposes it, and no migration backs it.
- `cairn.resource-manifest/1` — operator-selected inputs: evidence files,
  transcript files with SHA-256 and an explicit assignment or campaign
  association (`source` and `method` required), explicit manifest usage
  observations, assignment-to-receipt links, owner observations, coverage
  declarations, and an optional pinned rate table. Campaign membership alone
  never assigns a session or its usage to a campaign.
- `cairn.run-resource-report/1` — the report. Output files are created
  exclusively with mode 0600. Assignment and delivery identities are opaque
  hashes.

## Accounting rules

- **Population.** Unique campaign assignment keys created in `[since, until)`,
  followed through the stated evidence cutoff. The report shows scheduled,
  attempted, total attempts, retry attempts, accepted, rejected,
  not-attempted, unknown, and still-open counts, plus the cutoff and this rule.
- **Acceptance.** Only the latest versioned assessment (latest `observed_at`,
  then version) among receipts explicitly linked to the assignment (wake
  attempt receipts or manifest `assignment_receipts`) classifies an assignment.
  Ledger `completed`, a handled delivery, a successful exit, or an earlier
  accepted attempt never override a later rejection and never count as
  accepted on their own. No assessment means `unknown` plus a stated gap.
- **Cost per accepted assignment.** All attributable campaign cost, including
  failures, retries, and campaign-level shared overhead, divided by the unique
  accepted assignments. An exact figure appears only when the accepted count
  is positive, no assignment outcome is unknown, and every attributable usage
  field is complete. Otherwise the figure is `null` with reasons, and
  `known_sum` remains as the lower bound of the numerator. Missing provider
  cost never hides known tokens.
- **No silent zero.** A null usage field means unobserved. Exact `total` is
  null with `missing_records` and gap reasons; `known_sum` is the observed
  lower bound. No observed responses is not observed zero unless the selected
  source declares complete coverage. Negative, non-integer, or non-finite
  usage is refused as malformed input.
- **Retries are a dimension.** Attempts after the first for an assignment are
  retry attempts. Usage linked to them appears under `by_dimension.retry`, a
  subset of the campaign totals; it is never added a second time. Wake,
  native, and delegation attempt identifiers are distinct namespaces.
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
    {"assignment_key": "item-1", "receipt_id": "UUID",
     "source": "operator note", "method": "explicit link"}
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
  "rates": {"source": "pinned price page, 2026-12-01",
            "models": {"model-name": {"input_per_mtok_usd": "3.00",
                                      "output_per_mtok_usd": "15.00"}}}
}
```

Paths are relative to the manifest file. Symlinks, hash mismatches, duplicate
conflicting observations, contradictory campaign or repository values, and
owner observations carrying text fields are refused.

## Limits

- Historical gaps stay visible. This report adds no live collection, hook, or
  dashboard, and does not revive the retired token panel.
- Successful report generation does not prove an efficiency improvement; it
  states what retained evidence supports and what it does not.
- Stop using it by not invoking it; `scripts/coordinator_load_report.py`
  remains the coordinator-only report.
