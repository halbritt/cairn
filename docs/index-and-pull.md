# Index, body and evidence expansion

`cairn index` accepts the same JSON scope, query, context pins and budget as
`compile`. The authenticated agent API exposes `index`, `expand` and `expand-evidence` with its
configured destination. The [observed index runner](observed-index.md) can supply
an initial index and designate one ordinary reader for its existing tool route.
Body compilation remains the default for the process wrapper.

## Agent commands without request JSON

With a host-provisioned token and Unix socket, an agent can search directly:

```sh
cairn agent --socket /path/to/api.sock --token-file /path/to/agent.token \
  search --repo /path/to/repo --task TASK_ID --run RUN_ID 'relevant query'
```

Use the same host task/run identities across queries. They are required; the
repository defaults to the current directory. The token determines caller,
repository boundary and destination. Search does not accept a destination or
observer override and does not use database credentials. Context and scope flags
include `--tokens` (default 32000), `--request-id`, `--revision`,
`--workspace-sha256`, `--task-class`, `--task-phase`, `--binding` and
`--capability`; budget, paging and filter flags (`--memory-budget-bytes`,
`--min-pull-bytes`, `--inspection-policy`, `--advisory-conflicts`,
`--entity-file`, `--entity-symbol`, `--error-signature-sha256`, `--kind`,
`--semantic`, `--semantic-query-file`, `--semantic-query-stdin`, `--browse`,
`--offset`) are described below.

To continue beyond the first ranked results, opt in with `--offset 0`:

```sh
cairn agent --token-file /path/to/agent.token search \
  --repo /path/to/repo --task TASK_ID --run RUN_ID \
  --offset 0 'relevant query'
```

When `page.next_offset` is present, repeat the query with `--offset N` using that
value. Keep the query, semantic mode, kinds, scope and context unchanged.
Use a new request UUID for each page and preserve all arguments for identical
retries. When sharing a memory allowance across pages, set `memory_budget_bytes`
to the remaining allowance on each new request. Each receipt has its own pull
balance; spending context on another page does not reduce an earlier receipt's
balance. The caller must account for combined delivery before using either one.
Native tools accept `{"query":"relevant query","offset":0}` and then the returned
offset. Raw `index` requests use `page_offset`. This works with lexical search
and optional semantic discovery. Check `discovery.state` on every semantic page:
fallback can change the ordering, so restart if the mode changes.

Offsets address eligible optional candidates after full ranking, including
candidates subsequently omitted during packing. Use the returned offset, not the
number of previews. Each page reads current state; edits, captures or eligibility
changes can shift positions. Restart if necessary and deduplicate records across
pages. There is no retained multi-page snapshot. Required instructions appear on
every page. Each page has its own retrieval and pull budget; the host must account
for their combined context. Reducing the allowance can make more entries fail
to fit; reaching the final page does not prove every candidate was delivered.
Paging cannot recover a lexical vocabulary miss or make an oversized preview fit.

Omitting `offset` keeps unpaged search behavior. Ranked pages use semantic
format v11 and `omitted.PAGE_OFFSET` for eligible candidates before the page;
older binaries cannot reconstruct v11 receipts, while current binaries retain
historical unpaged and browse behavior.

If a query misses because the saved vocabulary is unknown, inspect eligible
topics explicitly:

```sh
cairn agent --socket /path/to/api.sock --token-file /path/to/agent.token \
  search --repo /path/to/repo --task TASK_ID --run RUN_ID --browse
```

`--browse` takes no query text. It uses an empty-query index, retaining
scope, applicability, destination, mandatory-context and budget checks. Optional
entries are ordered by scope specificity and recency. This is a bounded preview,
not a complete inventory; `omitted.OPTIONAL_BUDGET` reports packing omissions.
Use the returned pull arguments normally or refine a query using the previews.
Leaving the query blank without `--browse` remains an error.

When `browse.next_offset` is present, continue with `--browse --offset N`, using
that exact offset and the same task/run, context and budget. Use a new request ID
for each page; reuse its ID and arguments only for a retry. The native tools use
`{"browse": true, "offset": N}`. Required instructions appear on every page.
Stop when `next_offset` is absent. Entries that cannot fit even a fresh page are
still counted as budget omissions; pagination does not override the policy.

Offsets count eligible optional candidates in scope/recency order, including
candidates omitted during packing. Do not calculate them from the number of
returned previews. Each page reads current state, so edits or captures between
pages can shift positions; restart browsing if necessary. Each page is a new
retrieval with its own credits and budget. Hosts must still account for the
combined context from multiple pages and pulls.

Use saved labels when you know the kind of memory needed:

```sh
cairn agent --token-file /path/to/agent.token search \
  --repo /path/to/repo --task TASK --run RUN --browse \
  --kind decision --kind preference
```

The same repeated `--kind` flags work with a query, `--semantic`, and trusted
`cairn search`. Native `cairn_search` and raw compile/index requests accept
`"kinds": ["decision", "preference"]`. This selects any listed optional label;
omitting it or passing an empty array selects all kinds. Accepted labels are
`note`, `observation`, `claim`, `lesson`, `procedure`, `decision`, `preference`
and `instruction`, with at most eight inputs. Order and duplicates normalize to
the same intent. Labels are fallible classification, so use an unfiltered search
when a note might be mislabelled. They do not establish authority.

Required instructions and all eligibility, privacy and budget checks still apply.
Filtering happens before ranking and paging; excluded kinds do not consume browse
positions or reach the semantic worker. Keep the same kinds across page requests.
Only eligible omissions contribute to `KIND_FILTERED`. Filtered requests use
semantic format v9 and retain their labels for retries and historical
reconstruction; unfiltered requests keep their normal formats and request
identities.

Raw `index` requests can opt in with `"browse_offset": 0` and an empty query;
later requests use the returned `browse.next_offset`. Paged and unpaged
unfiltered indexes use semantic format v8; older binaries cannot reconstruct v8
or v9 receipts, while retained v5/v6 receipts remain replayable.

The `cairn.agent-search/1` view retains the index order and metadata, full
mandatory `selected` entries, scope/currentness/policy fields, omission counts
and session limits. When space permits, each index entry includes a complete
`pull_command` with the correct receipt and version-bound handle. Run it to inspect the
body; it carries the executable/socket/token-file paths used by search. Paths
are shell-quoted. The token contents never appear in the command. The included
pull request UUID lets the exact displayed command be retried without spending
another credit, subject to the usual live checks. A repeated search can generate
new pull request UUIDs; retain the original command when retrying a pull.
Entries also include `pull_arguments` containing the same `request_id`,
`receipt_id` and `handle`. Native adapters can pass that object to `agent expand`
without parsing shell text. The CLI also accepts it directly on stdin with
`agent pull` and no trailing arguments; both forms share the same retry key.

This is a presentation view, not a new sealed semantic package. `source_schema`
and `source_seal` identify the underlying package; `receipt_id` identifies the
original retrieval for host observation. The entire encoded view is checked
against the declared input room. If the repeated shell commands make it too large,
the view omits all `pull_command` strings and retains the complete `pull_arguments`
for every entry. Pass those arguments on stdin to `agent pull` using the same
connection profile. If the structured view still exceeds the room, it refuses
without truncating entries or mandatory context. The original index may already
be recorded; this refusal does not erase exposure history or prove delivery.

For ordinary lexical searches using semantic format v17, the stored canonical
CBOR package also contains the IDF scoring snapshot. Public JSON, including raw
`agent index` and historical package responses, omits that snapshot. The seal
identifies the complete stored package; clients cannot reconstruct it from the
JSON projection. The server validates retained bytes when expanding or
recompiling a receipt. This keeps per-query scoring statistics out of the memory
room while preserving their replay identity.

Body and evidence commands are also available directly:

```sh
cairn agent --socket /path/to/api.sock --token-file /path/to/agent.token \
  pull --request-id NEW_UUID RECEIPT_UUID HANDLE_UUID
cairn agent --socket /path/to/api.sock --token-file /path/to/agent.token \
  pull-evidence --request-id NEW_UUID RECEIPT_UUID HANDLE_UUID EVIDENCE_UUID EXPECTED_SHA256
```

The evidence ID and expected SHA-256 come from the pulled selection's attached
evidence metadata. These commands return the existing expansion response. A
missing request ID in the shell form generates a new one; preserve an explicit
ID for retries. The JSON form requires the supplied request ID.
To use a saved entry's `pull_arguments` object directly:

```sh
cairn agent --socket /path/to/api.sock --token-file /path/to/agent.token \
  pull < pull-arguments.json
```

The file contains the argument object itself, not the enclosing search response.
`agent pull-evidence` also accepts one JSON request on stdin: add `evidence_id`
and `expected_sha256` from the selected evidence. Both accept the existing
optional `span: {offset, length}`. Supply no trailing flags or positional arguments
in this form. JSON requests keep the existing 128 KiB encoded-input limit and
server validation; missing IDs, unknown fields and stale handles refuse normally.
A successful retry across shell/JSON forms retains the same response and credit
count when its request ID and intent are identical. It still rechecks current
eligibility.

Within a session, `agent pull` and `cairn_pull` deduplicate repeated pulls of
the same record version or covered span (CLI caches per session under
`$XDG_CACHE_HOME/cairn/pull-dedup/` with a 3600-second TTL; MCP tracks delivered
records in process memory). When already covered, the pull returns
`{"already_delivered": true, ...}` without spending a credit or calling the API.
Pass `--force` (CLI) or `force: true` (JSON/MCP) to re-read, or set
`CAIRN_RECALL_DEDUP=0` to disable session pull deduplication.

The raw JSON `agent index`, `expand` and `expand-evidence` operations remain
available. A host may [link the retrieval to its run](use-outcome-loop.md#retrieval-during-an-observed-run);
search itself does not assert that association or task acceptance.

## Index and expansion contract

An index contains mandatory instructions in full, plus optional pointers with
record/version, class, kind, a summary of at most 160 UTF-8 bytes and a body digest.
It uses the same currentness, authority, conflict, evidence and destination gates
as ordinary compilation. It fits at most 100 pointers into the existing optional
budget and reserves room for the handle envelope. Earlier index formats use
semantic format v8 for the unfiltered base, v9 with kind filters, v10 with task
phase, v11 with a ranked page offset, v12 with a failure signature, or v13 with
entity hints; a later facet can select a later format. These formats seal the
index and bootstrap; opaque delivery handles stay outside that seal. Historical
recompilation reproduces the index without issuing new handles, including the
prefix previews in older v4 packages.

## Ordinary lexical ranking

New nonempty context index queries with `semantic: false` use semantic format
v17 and `binary-idf-scope-recency/5..8`. These versions retain the v4 tokenizer
and add query-specific adjacent compounds. A valid hyphenated query token such
as `panel-board` also matches `panel board` or `panel\tboard` in a source. Each
separator must be exactly one ASCII hyphen or a run of tabs / Unicode space
separator characters (category Zs). Matching is case-insensitive using Go's
Unicode lowercase mapping. Underscores stay inside compound segments.

The source segments must be contiguous and complete. Newlines, punctuation,
intervening words, repeated hyphens and mixed separators such as `panel - board`
do not match. Surrounding letters, Unicode numbers, underscores and hyphens
prevent a partial compound match. Existing word and underscore-component terms
remain; a compound adds one distinct term, not an extra occurrence count.
Quoted-text preference still requires the original exact substring: the spaced
alias does not satisfy it. No new stop words are removed.

Each distinct matching query term contributes an integer weight based on how
rare it is in the eligible optional cohort. Repeated occurrences do not add
weight. A raw lexical match remains eligible even when its weight is zero.

The cohort includes eligible notes with no query match and applies the request's
scope, destination, currentness, kind and conflict checks. Required instructions
do not contribute. Entity, quoted-text and failure-signature preferences remain
above the weighted score; conflict groups and scope, recency and identity ties
retain their existing rules. Index packing can skip an entry that does not fit,
so the returned entries need not be an uninterrupted ranking prefix.

Browse and body compilation retain separate ranking paths. Ready persistent
`semantic: true` retrieval uses the same lexical features within its
[interleaved channels](persistent-semantic-retrieval.md#ranking-and-delivery);
unavailable semantic discovery retains its earlier lexical fallback. Different modes can therefore rank the same query differently.
Each new page reads the current cohort, so changes to any eligible note can
affect later pages. Follow the pagination rules above.

The server seals retained identities, aggregate counts, term frequencies and integer weights for
[historical reconstruction](currentness-and-replay.md#recompile-a-retained-read-set).
Older binaries cannot reconstruct `/5..8` receipts; earlier `/1..4` receipts
retain their original word-only matching and remain reconstructable.
A same-request-ID retry retains its existing IDF ranking version while checking
current source state and disclosure; use a new ID to request current ranking.

## Scope size

A search evaluates the active notes in its scope: the collection's
repository-wide notes plus the notes of the request's task and run. The
receipt lists the candidates kept for individual explanation. Filtered
lexical receipts also seal counts for omitted ordinary notes.

### Filtering before evaluation

For a nonempty lexical context index query, the compiler checks whether the
scope has more than 256 visible notes. Above that size, a PostgreSQL GIN
index checks query words before the evaluation window is allocated. An older matching note can therefore surface even when the
scope contains many newer, unrelated notes. The database counts plain,
eligible class A nonmatches in the same repeatable-read snapshot. Each
counts toward the population for inverse document frequency (IDF), but
contributes to no query term's frequency. Go still scores each possible
match, including compound and literal matches, with the original tokenizer.

Only definite nonmatches are skipped. The prefilter keeps non-ASCII bodies,
quoted substring matches, relevant entity candidates, other kinds, notes
with applicability, authority, evidence, deletion dependencies or conflict
membership, and records required for a currentness check. Tokens truncated
in the index can keep extra candidates but cannot remove matches.
Privileged records get the existing policy checks. Semantic retrieval,
failure-signature requests, exact references, browse and whole-body compile
keep their existing scans.

A receipt with SQL exclusions uses `cairn.semantic/22` or, for broad
matches, `cairn.semantic/23`. The omission census distinguishes three
stages of filtering.

- `SQL_NONMATCH` counts eligible ordinary notes that SQL ruled out. These
  have no individual candidate rows, just the aggregate count.
- `NO_LEXICAL_MATCH` counts notes the compiler evaluated and rejected for
  a lack of lexical matches. Format 23 can count these in aggregate.
- `SCAN_LIMIT` counts visible ordinary candidates outside the window after
  filtering. Broad queries can still reach the limit.

### Broad lexical matches

When more than 256 ordinary notes survive filtering, format 23 scores
them before allocating space to previews. For example, an older note
containing both a common and a rare term can beat 15,000 newer notes
that contain only the common term. A zero IDF weight still counts as
a lexical match.

The receipt keeps individual evidence for the first 32 ranking positions,
selected notes, the page stop, total-budget trims, policy and eligibility
decisions, conflicts, pinned records and records retained for rechecks.
For other eligible ordinary notes, it can seal counts in place of individual
rows. These counts preserve the existing omission reasons, including
`PAGE_OFFSET`, `OPTIONAL_BUDGET`, `REDUNDANT` and `WHOLE_PULL_BUDGET`.
They contribute to the exact population and term frequencies. Pagination
still counts all ranked positions. Explanation pages list retained sources
only. Diagnostics that look for possible missed recalls also see only
the retained rows. [Recompile](currentness-and-replay.md#recompile-a-retained-read-set)
checks each retained source and uses the sealed counts for the rest.

Filtering reduces per-request work and storage for selective queries.
Counting eligible records and processing matches still takes time that
depends on collection size. Indexing also adds write work when notes are
created or revised. Migration 119 builds the GIN index over all retained
record versions. Allow time for the build while the store is offline.
Until migration 119 is applied, searches keep the previous scan. Stores
using an encoding other than UTF-8 also keep that scan, because the index
uses byte length to detect non-ASCII text.

### Evaluation window

The filtered lexical window covers up to 98,968 visible candidates.
The 100,000-position replay and paging limit reserves 1,000 places for
conflict counterparts and 32 for exact references. Other scans and retries
of older receipts keep the 15,000-candidate window. In either case the
search first evaluates visible privileged notes (class B or C, such as
promoted claims and instructions). It fills the remaining room with visible
ordinary notes, task and run first, then most recently written. `omitted.SCAN_LIMIT` counts the visible ordinary notes that were not
evaluated. The key is present only when that count is above zero.

Some notes outside the window are evaluated as well:

- Exact references that the destination may see, such as `index-refs`
  requests, so a pull by record ID still reaches an older note.
- In a pull or launch check, the notes that the receipt returned. A newer,
  unrelated note therefore does not make them stale. The pull still fails with
  `STALE_HANDLE`, and the launch check with `STALE_PACKAGE`, when a returned
  note, its competing positions or the required instructions changed.
- The visible notes on the other side of an open conflict with an evaluated
  note that the destination may see, so a window never splits an advisory
  conflict group. A search adds at most 1,000 of them. The counterparts of the
  exact references and returned notes come first, so unrelated conflicts cannot
  use up the allowance before them.

For filtered lexical searches the IDF population also counts `SQL_NONMATCH`
notes. Search by meaning, failure-signature matches and page offsets use
only evaluated candidates. The search refuses with `BUDGET_REFUSED` only when the
scope holds more than 15,000 privileged notes that the destination may see.

Search time grows with the number of notes evaluated. Lifecycle hooks allow
each further search page 3 seconds (Hermes 2 seconds). Broad queries can
still exceed those deadlines. The following measurements predate format 23.
These medians were measured on the
development host (Intel i5-11400F, 12 threads, PostgreSQL 19) while other work
kept the load average between 9 and 23. Each keyword search ran over synthetic
notes of typical length and matched about a quarter of them:

| Notes in scope | Notes evaluated | Search time | Search CPU |
| --- | --- | --- | --- |
| 9,900, before CAIRN-1114 | 9,900 | 1.1 to 2.1 s | 1.2 to 1.6 s |
| 9,900 | 9,900 | 1.0 to 1.9 s | 0.5 to 0.6 s |
| 15,000 | 15,000 | 1.7 to 2.0 s | 0.8 s |
| 40,000 | 15,000 | 1.7 s | 0.9 s |

Search CPU is the server process's time, without PostgreSQL. In an earlier run
at a lower load, with queries that matched an eighth of the notes, evaluating
every note took about 2.2 seconds at 40,000 notes and 5.6 seconds at 100,000.
For a separate timing of concurrent starts, run `TestSearchReceiptLatency`
with the same environment. It measures elapsed time through ranking and
sealing, the candidate COPY including JSON encoding, and exposure inserts.
On a disposable PostgreSQL 18 store, four simultaneous searches over 8,000
synthetic notes took 440–485 ms each before filtering and 257–295 ms after
filtering. Each wrote 1,884 candidate rows instead of 8,000. With 18,000
notes, four simultaneous searches took 1.01–1.13 seconds each and wrote
4,207 rows per request. These measurements used the same synthetic query,
without Go race instrumentation. They are not latency guarantees.

To measure a host, run `TestSearchScaleLatency` in `core/search_scale_test.go`
against a disposable database with `CAIRN_SEARCH_SCALE_NOTES` set to the scope
sizes.

Receipts hold at most 100,000 candidates, and browse and ranked page offsets go
up to 100,000. A later release can therefore raise the limit to 98,968, which
leaves room for exact references and conflict notes, without making these
receipts unreadable. Releases before CAIRN-1114 refused every search, pull and
launch check in a scope above 10,000 notes. Going back to one also limits what
it can read of the receipts that this release wrote:

- It refuses every read of a receipt that records more than 10,000 skipped
  inspection units (`memory_budget.skipped_units`), including pulls.
- It cannot inspect or reconstruct a receipt with more than 10,000 candidates.
- It cannot reconstruct a receipt whose page offset is above 10,000 or that
  counts `SCAN_LIMIT`.

## Previews and expansion limits

Adjacent-compound IDF ranking uses the same preview policy as `/1..4`; alias
evidence does not change preview windows or their source-byte spans.

Search previews show a matching passage when it contains more distinct query
terms than the note's opening 160 bytes. They use the ranker's existing word and
identifier matching, preserve exact source text, and mark omitted context with
`...`. Empty queries, unmatched queries and ties keep the opening preview.
The 160-byte limit includes omission markers. A preview can cut an explanation
short: pull the body before applying its advice.

New A/B previews include `summary_span: {"offset": N, "length": N}` identifying
their source bytes, excluding synthetic `...` markers. Offsets and lengths count
UTF-8 bytes, not characters. Copy `summary_span` into a pull's `span` field with
a new request UUID and the original receipt/handle; the ordinary full-body
`pull_arguments` remain unchanged. This locates a buried passage even when the
whole note exceeds the pull budget. To read surrounding context, choose a wider
range under the existing span limits. A preview alone may omit qualifications;
read sufficient context before applying it and the complete note before editing.
Class C and [competing advisory positions](advisory-conflicts.md) omit
`summary_span` because they require whole pulls.

The location is sealed with the record version and full-body digest and counts
toward index packing cost; fewer entries can fit a page. It grants no extra access
or credits. Historical v4–v7 indexes retain their original shape and seals; a
search retry whose current package differs returns `STALE_PACKAGE`, so use a new
request UUID.

The result supplies `package`, `handles`, `expires_at`, `credits_remaining` and
`bytes_remaining`. Each handle is bound to one authenticated caller, receipt,
record version and destination. A session lasts 15 minutes, permits four body/evidence
pulls in total. Legacy receipts reserve at most 24,000 additional bytes within
their declared context room. Explicit `inspection_policy: "first-fitting-whole/2"` allocations
use `cairn.memory-budget/4` and can reserve the remaining declared memory
room, including enough for a complete 65,536-byte handoff and its response overhead.
Limits use the same conservative UTF-8-byte upper bound as compilation.
These are per-retrieval limits; a real host must account for its overall task
context and control when it starts another retrieval.

Submit a pull as JSON:

```json
{"request_id":"NEW_UUID","receipt_id":"INDEX_RECEIPT_UUID","handle":"OPAQUE_HANDLE_UUID"}
```

`cairn expand` is local operator inspection. `cairn agent expand` uses the
configured agent identity and destination. The response includes the selection,
its evidence/authority metadata, and remaining session credits and bytes.
For a partial A/B note body, add `"span":{"offset":0,"length":4096}` to the
pull JSON, or use:

```sh
cairn agent --socket /path/to/api.sock --token-file /path/to/agent.token \
  pull --request-id NEW_UUID --offset 0 --length 4096 RECEIPT_UUID HANDLE_UUID
```

This makes selected text from a long saved note readable within the receipt's
existing allowance. Note offsets range from 0 to 65,535 and lengths from
1 to 65,536 bytes. The offset must be inside the body; only EOF clips the length.
Class C instructions and marked competing advisory positions refuse partial delivery. Omitting the span retains the whole
pull, including its original retry identity and budget accounting.

In a note excerpt, `selection` retains record, scope, evidence and authority
metadata, but `selection.record.body` is empty. The separate `span` contains
`offset`, exclusive `end`, `total_bytes`, the selected bytes' `sha256` and the full
indexed body's `source_sha256`. Its `body` is UTF-8 text; a range splitting a
multibyte character uses `body_base64`. Compare `source_sha256` with the index's
`body_sha256`. All eligibility checks still inspect the complete current source.
A range spends one of the shared credits plus encoded response bytes; it does not
provide unlimited streaming. Use a new request UUID for a different range and
repeat the same UUID only for identical retries. `end` is the next offset when
below `total_bytes`. A rejected whole pull spends no credit.

Treat the result as a partial source, not a replacement record body. Read the
complete note and reconcile unseen text before editing it.

To inspect one attached evidence object, use `cairn agent expand-evidence` with
its `evidence_id` and `sha256` from the selection's evidence metadata:

```json
{"request_id":"NEW_UUID","receipt_id":"INDEX_RECEIPT_UUID","handle":"OPAQUE_HANDLE_UUID","evidence_id":"ATTACHED_EVIDENCE_UUID","expected_sha256":"CAPTURED_EVIDENCE_SHA256"}
```

The response identifies the record/version and returns `evidence` with its exact
captured body, expected/actual digests, witness and check state. Non-UTF-8 bytes
use `body_base64`. Evidence must belong to that exact current record version and
repository, match the expected digest and remain resolvable.
Unavailable/divergent objects refuse; no external file or locator is opened.
The expected digest also binds retries if an object's body and stored digest
change together.

For larger evidence, add `"span":{"offset":0,"length":4096}` to the JSON
request, or use the CLI flags before the positional arguments:

```sh
cairn agent --socket /path/to/api.sock --token-file /path/to/agent.token \
  pull-evidence --request-id NEW_UUID --offset 0 --length 4096 \
  RECEIPT_UUID HANDLE_UUID EVIDENCE_UUID EXPECTED_SHA256
```

Offsets and lengths count **bytes**. Offset must be 0–1048575 and inside the
captured object; length must be 1–1048576. Length is a maximum, clipped only at
EOF. `--length` alone starts at zero; `--offset` requires a positive `--length`.

In span mode, `evidence` keeps the full object's metadata and digests but its
body is empty. The separate `span` contains `offset`, exclusive `end`,
`total_bytes`, a SHA-256 of the selected bytes, and either `body` or
`body_base64`. A range that cuts a UTF-8 character returns exact bytes as base64;
offsets are never silently adjusted. When `end < total_bytes`, `end` can be used
as the next offset. Each different range needs a new request UUID and consumes
one shared credit. The full-object expected digest and live checks still apply,
including changes outside the selected range. Omitting `span` retains whole-object
behavior and existing retry identity.

Evidence pulls share the same credits and bytes as body pulls, including encoded
metadata and a response-envelope allowance. Oversized responses return
`BUDGET_REFUSED` without spending a credit; request a smaller span with a new UUID
if remaining room permits. Invalid ranges return `INVALID_REQUEST` without
spending a credit. Identical transport retries return the prior response
without another spend while repeating live authorization and availability checks.
`cairn expand-evidence` is the local operator form. The existing `cairn evidence ID`
remains separate local inspection and does not consume this retrieval budget.

New body-pull responses describe their reason as
`indexed record; current eligibility revalidated`. The recheck does not have the
original query, so it does not report a new lexical match count. Original ranking
features remain in the protected retrieval explanation. Previously committed
pull responses retain their original text when returned for the same request UUID.

Every pull rechecks current version, body digest, eligibility, scope pins and
mandatory bootstrap before returning bytes. New mandatory instructions, revoked
authority, expired sessions and changed records require a fresh index. Transport
retries do not spend another credit, but still pass those live checks before
returning the earlier committed response. A receipt retry is not a permanent
right to disclose old content.

The use report retains `exposure_kind: index` for the original pointer. A later
pull appends an instrumented `expanded` observation with method
`authorized-body-pull/1`, `authorized-advisory-group-pull/1` (for competing
advisory groups), `authorized-evidence-pull/1`, or
`authorized-evidence-span-pull/1`. Note excerpts use
`authorized-body-span-pull/1`, or `authorized-body-span-opening-pull/1` when
paired with a source opening; none rewrites the earlier exposure as though a
full body had been present originally. Pull observations invalidate earlier
retraction previews. They establish that a body or supporting object was requested and made available,
not that a model read it or that the task improved. HTTP response loss can still
leave an observed committed pull; a same-request retry recovers that result.

Forgetting the exposing record excludes and purges its cached evidence-pull
responses alongside other retained copies. The independently captured evidence
object remains a separately retained deletion residual. Recovery inspection
checks the response exclusion too.

Before admitting traffic to a restored database, follow the
[restore-session procedure](restore-admission.md). `begin-restore` pauses ordinary
work and fences previous delivery; explicit verified resume requires fresh
compilation. Standalone `invalidate-handles` expires only index sessions and
cannot establish restore admission.

The existing local `get` command/API remains advisory inspection, and full
`compile` remains available. The new credits govern index expansion, not every
possible source of context. No adapter can yet attest to H1 model tool routing,
mid-run refresh, or a global task budget.

## Reserve allowance for a source pull

`agent search --memory-budget-bytes 7800 --min-pull-bytes 3500 QUERY` requests
at least 3,500 charged receipt expansion bytes after search within the same
7,800-byte cap. The JSON index field is `min_pull_bytes`. It requires
`memory_budget_bytes`, and its range is 1 through the smaller of 24,000 or that
cap. Keep the actual input-context/policy room in `--tokens`; the reserve does
not raise it. Complete optional preview groups may be omitted to fit. Required
context remains whole; impossible requests fail with `BUDGET_REFUSED`.

The response seals `cairn.memory-budget/2` with `min_pull_bytes` and reports
actual `bytes_remaining`. Omission preserves the v1/default request and replay
behavior. This is a charged expansion allowance, not a count of plain body
bytes or proof that a source pull will succeed or be relevant. Repeat it on
pages and retries; changed intent needs a new request UUID. Do not silently drop
`min_pull_bytes` on retry if a peer rejects it. Account for
other receipts, hook context, retries and errors separately at the task level.

The minimum applies when a receipt is issued. Pulls spend its allowance; an
identical search retry reports the remaining amount without replenishing it.
The CLI and MCP also check the final serialized search response against the
cap minus the requested reserve. Repeated exposure still counts toward the
caller's aggregate task budget.

## Derive the source inspection allowance

Use `--inspection-policy first-fitting-whole/1` with an explicit memory cap
when the source cost is unknown. This opt-in mode reserves a whole source/group
without caller byte estimates; see [inspection allocation](inspection-allocation.md)
for affordability omissions, status, replay and native-output limits.
