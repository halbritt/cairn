# Currentness and historical recompilation

An ordinary record may include `draft.pins`: `revision` (immutable Git object ID),
`workspace_sha256`, `task_class`, `task_phase`, `binding_id`, `capability_id`, `valid_from` and
`valid_until`. Unspecified constraints are unpinned. Ordinary edits and B
corrections cannot remove or change these constraints; explicit
[scope authorization](scope-authorization.md) can expand applicability through a
separate C decision. A validity interval is half-open.

Compile requests supply matching `context` labels. Missing context, mismatch and
outside-validity omissions have fixed census buckets. A mandatory applicable C
instruction cannot be skipped by omitting required context. These are declared
constraints; matching them does not certify physical workspace state. `search`
and `run` accept revision/workspace/task-class/task-phase/binding/capability flags. The wrapper
uses one consistent tuple for compilation and run metadata.

Pins are conjunctive: any known mismatch makes a record inapplicable, even when
another pin is missing. For example, a record pinned to revision A and task class
`build` does not apply to a declared `review` task with no revision supplied.
If the task class matches and the revision is missing, applicability remains
unknown; a mandatory instruction still refuses. Validity exclusions take
precedence. Private inapplicable instructions stay outside hosted bodies,
omission counts and candidate explanations.

Historical recompilation retains the
original omission reason and seal. If a fresh compile would now produce a
different package for an old request ID, it returns `STALE_PACKAGE`; use a new
request ID to retrieve under the corrected rule.

Hosted compilation checks applicability before refusing delivery of a private
mandatory instruction. An expired, not-yet-effective or context-mismatched
instruction does not block that run. Matching, unconstrained or unknown
applicability still refuses when the destination cannot receive the instruction.
Private candidates remain absent from hosted packages, omission counts and
candidate explanations.

Context pins first appeared in semantic schema `cairn.semantic/3`. Optional JSON/CBOR
fields preserve old v1/v2 decoding and seals. Legacy receipts remain historical;
a current request after compiler-version changes needs a new request identity.

## Declared task phases

`task_phase` narrows guidance within a task class. For example, a procedure with
`draft.pins` set to `{"task_class":"repair","task_phase":"validation"}` applies
to the validation phase of a repair. A request declaring `implementation` omits
it; a request without phase context cannot establish applicability. Omitting phase
cannot bypass a mandatory instruction. Different known phases do not create an
applicability overlap for otherwise conflicting instructions.

The phase is an exact, case-sensitive label, at most 256 bytes. Empty means no
constraint on a record and unspecified context on a request; `*` is refused.
`implementation` and `validation` are examples, not an enum. The host supplies the
label; Cairn neither advances a workflow nor certifies its actual phase. Retrieval
`purpose` retains its separate authority/read-gate meaning.

```sh
cairn agent --token-file ~/.local/share/cairn/hosted-agent.token search \
  --repo "$PWD" --task repair-task --run validation-run \
  --task-class repair --task-phase validation 'storage checks'
```

The same `--task-phase` declaration is available on local `search`/`run`,
authenticated `agent run`, compact `agent start`, `mcp` and the Codex, OpenCode
and Claude configuration generators. `opencode-install` writes it as
`context.task_phase`. Configured MCP pins stay fixed for that server instance.
A search may supply
[per-call context](search-context.md) for fields the host left unset; changing a
workflow phase requires a new declaration, not a fabricated observation.
Retained execution refuses a changed or omitted phase before binding or launch.
Existing handles retain their original declared context and normal freshness
checks; they do not observe later workflow changes.

Ordinary edits cannot remove or change phase pins. Derived guidance must preserve
its source's phase restriction; authorized scope expansion uses the existing
explicit review path. No new authority grant or promotion rule is introduced.

Requests with a nonempty phase use `cairn.semantic/10`, including body, index,
browse, kind-filtered and semantic-discovery retrieval. Requests without a phase
keep their previous schema and retry representation. The optional CBOR field is
omitted when empty, preserving old receipt seals and historical recompilation.

Direct database readers and API binaries must support `cairn.semantic/10` and
`task_phase` constraints to evaluate, execute, or recompile phase-pinned
records and receipts.

Legacy unquoted lexical retrievals use `lexical-scope-recency/4`, which also filters fixed question
framing words from lexical matches. New ordinary context index queries use the
[binary-IDF ranking](index-and-pull.md#ordinary-lexical-ranking).
Historical recompilation uses the ranking
version retained in each receipt. Same-request-ID retries of ordinary IDF receipts retain the sealed ranking
version and still check current eligibility, intent and source state. A changed
source package returns `STALE_PACKAGE`; use a new ID for current context and the
current ranking policy. Older non-IDF ranking upgrades retain their previous
retry behavior.

[Quoted search](quoted-search.md) adds a soft exact-text preference for known
identifiers, paths and error messages. It changes optional relevance after
eligibility, without adding applicability pins.

## Saving guidance with explicit applicability

Ordinary `cairn_remember` accepts an optional `pins` object in MCP and the native
OpenCode tools. Both `cairn remember` and `cairn agent ... remember` accept the
same object as `--pins` JSON. For example:

```sh
cairn agent --token-file "$HOME/.local/share/cairn/hosted-agent.token" remember \
  --repo /path/to/collection --kind procedure \
  --pins '{"task_phase":"validation"}' \
  'When validating applicability changes, check matching, missing and mismatched context.'
```

Supply only restrictions needed for the selected guidance. Supported fields are
`revision`, `workspace_sha256`, `task_class`, `task_phase`, `binding_id`,
`capability_id`, `valid_from` and `valid_until`. Time values use RFC 3339 timestamps.
All supplied restrictions apply together and use the existing store validation;
unknown fields and invalid values are refused. These are applicability declarations,
not evidence that a physical workspace matches them.

Omitted pins remain absent even when the harness has declared a phase or revision
for search. Native capture retains repository-wide task/run scope; CLI callers
can select narrower `--task` and `--run` scope separately. Hosted agents can read
notes in their authorized scope even when you omit `--shareable`.
An explicitly empty CLI value (`--pins ''` or `--pins=`) is invalid JSON and refuses
before capture. Omit the option to save unpinned guidance.

Retry with the same request UUID and identical pins and body. Changing pins under
the same UUID is an idempotency conflict. Ordinary edits preserve pins, including
body-only revisions; a differently applicable note requires a new selected capture.

## Recompile a retained read set

`cairn recompile` accepts:

```json
{"receipt_id":"RECEIPT_UUID","query":"the original query"}
```

The query is transient and must reproduce the retained intent digest. If the
original search supplied entity hints, also repeat its `entities` array; see
[entity search](entity-search.md). Scope, context, policy, purpose, budgets, ranking
and advisory-conflict intent come from the retained receipt and cannot be
redefined by this request. A missing original query cannot be recovered from its
digest; saved-byte replay can still be available.

The command loads the original considered versions and frozen eligibility facts, reads their
retained bytes, recomputes lexical ranking and budget packing, and checks the
result against the original seal. It writes no new exposure record and cannot authorize
fresh delivery. Its cutoff is the named retrieval's actual read set, not an
arbitrary timestamp or a reusable PostgreSQL transaction handle.

For ordinary index receipts in semantic format v17, reconstruction checks the
IDF cohort and term frequencies against retained versions and eligibility facts,
then ranks with the sealed integer weights. It does not recompute floating-point
logarithms or consult the live corpus for those weights. Construction quantizes
`ln(N/df)` to millionths, rounded half away from zero; this does not promise
identical floating-point construction on every platform. The full scoring
snapshot stays in canonical CBOR and is omitted from public JSON package views.
The returned seal refers to the retained canonical package, not to the JSON
projection alone.

For [filtered lexical receipts](index-and-pull.md#filtering-before-evaluation)
in format v22, the protected `idf-ln-micro/2` snapshot also seals the number
of eligible ordinary notes proven to match no query term in SQL. The cohort
digest covers retained members. Replay checks the retained versions,
frequencies and scores and adds the sealed nonmatch count to the population.
It cannot identify those individual nonmatches or independently reconstruct
that count. Replaying a v17 receipt continues to require its full original
cohort.

Format v23 also seals per-term frequencies for ordinary notes aggregated
after scoring. It records their omission counts by rank interval, so a
recompile can restore page positions and inspection costs at the original
point in packing. Each retained identity, version, body digest and score
is still checked. An aggregate cannot identify its omitted sources or
independently establish their contributions. An edit to an omitted source
can leave a retry unchanged when all retained facts, counts and output
stay identical. The original seal protects the aggregate itself.

Receipt ownership still applies. The local CLI can recompile its own receipts;
another channel's receipt returns `AUTHORITY_DENIED`. Authenticated callers use
their original agent or observer profile:

```sh
cairn agent --token-file /path/to/original-profile.token recompile < replay-request.json
```

`replay-request.json` contains the request above. The API returns
`{"historical":true,"package":{...}}`, preserving the original package and seal.
It requires the same destination as the retained receipt and checks current
record privacy and repository access for every returned body or index preview.
Restricted or forgotten content refuses the whole result; the server does not
silently filter a sealed historical package. Corrections, expired handles and
revoked execution authority do not themselves rewrite historical eligibility.
Inspection returns no expansion handles or renewed credits. Query text remains
transient, and the operation creates no new receipt, delivery or outcome row.

The API's `run-package` operation still checks eligibility for current execution;
historical inspection does not make an obsolete package launchable.

Explanation version 2 retains body digests and the evidence/authority/attribution
facts needed for eligible candidates. This avoids duplicating their bodies while
preserving earlier gate decisions when evidence or grants change later. Body
corruption or a changed result fails integrity verification. Missing retained
versions or older explanation formats return `REPLAY_INCOMPLETE`; `replay` can
still inspect saved bytes where they remain intact. Neither command can recreate
purged material from a digest.

Candidate detail has an operator-selected lifetime. After
[retention](candidate-retention.md) expires a receipt's detail, `recompile`,
`explain` and `explain-page` refuse with `CANDIDATE_DETAIL_EXPIRED`; `replay` still
returns the saved bytes and seal.

This implements historical recompilation for read sets captured by this compiler.
It does not invent the missing past observation history of older receipts or
establish measured usefulness on real incidents.

## Inspect retained candidate decisions

Use [`cairn agent explain`](reference/receipt-explain.md) to summarize one
receipt or compare two that you own. The command reads every page and
reports recorded ranks, omission reasons and packing costs without running
the search again.

`cairn agent ... explain-page` reads bounded diagnostic metadata for a receipt
owned by the authenticated profile. Save the JSON below as
`candidate-request.json`, replacing `RECEIPT_UUID` with that receipt's ID:

```sh
cairn agent --token-file "$HOME/.local/share/cairn/hosted-agent.token" explain-page \
  < candidate-request.json
```

```json
{"receipt_id":"RECEIPT_UUID","limit":20}
```

The result identifies original record versions, pre-packing ranks, omission
reasons and retained scoring features. It returns no bodies, previews, evidence,
authority objects, query text, expansion handles or credits. A zero rank means
unranked. Nullable scores and costs remain unknown when not recorded; a packing
cost is not the cost of a later source pull.

The default limit is 20, including an omitted or zero `limit`; the maximum is
100. Pages contain whole entries within a 30 KiB result cap and a 32 KiB API
success-envelope cap. When `more` is true, pass `next_after_record_id` and
`next_after_version` back as `after_record_id` and `after_version`, keeping the
same receipt. Both cursor fields are required together and must name a candidate
from that receipt. Entries sort by record ID and version, not by rank. New notes
do not enter this retained set.

Every page checks the original caller, repository and destination. It also checks
current disclosure and exact-version availability for **every** retained
candidate, including omitted candidates and entries outside that page. If one
candidate has become private, forgotten or otherwise unavailable, the entire
inspection refuses with a generic `PAYLOAD_UNAVAILABLE` response. No partial
rows, offending identity, counts or continuation cursor accompany that refusal.
Do not switch profiles to bypass it. Restore admission also applies.

`coverage: retained_evaluated_set` names the evaluations kept individually.
It excludes records skipped before evaluation, including inactive and
out-of-scope records and ordinary nonmatches counted in `SQL_NONMATCH`.
It also excludes ordinary omissions aggregated in format v23. Ranks can
therefore have gaps. A full inspection requires starting without a
cursor and following every page successfully. It is not a census of all memory
or proof that no relevant guidance existed. Read selected historical sources
separately before judging their content. Current delivery and permission to act
remain separate from historical eligibility.

The returned seal identifies the original package; this operation does not verify
it or reconstruct ranking. Use `recompile` with the original query for that
separate check. Unsupported explanation formats refuse with `REPLAY_INCOMPLETE`
and [expired detail](candidate-retention.md) refuses with
`CANDIDATE_DETAIL_EXPIRED`, rather than an empty result. This read creates no retrieval, delivery, use or
outcome record and does not replenish an earlier receipt's budget.

## Historical ranking profiles

Lexical ranker v2 removes a fixed set of English function words. Domain tokens
and negation are preserved. A nonempty query containing only those function words
selects no optional advice and generates no blocked promotion demand. An explicitly
empty query remains an unfiltered scoped browse.

Historical ranker v3 recognizes nonempty words separated by
underscores: `CAIRN_HOME` matches `cairn home` or `home`, while retaining the whole
identifier as an additional exact-match term. Partial identifier matches can
return more notes. Versions 1 and 2 retain their original behavior for historical
recompilation.
