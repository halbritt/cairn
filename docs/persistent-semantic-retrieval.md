# Persistent semantic retrieval

This optional backend stores local passage embeddings in PostgreSQL. Its purpose
is to make relevant prior guidance discoverable when an agent uses different
words and the eligible collection exceeds the request-scoring worker's 64-note
limit. Deployment and improvement in real agent tasks require separate evidence.

## Data flow

```mermaid
flowchart LR
    A[Agent search] --> B[Current eligibility checks]
    B --> C[Lexical candidates and eligible source versions]
    C --> D[Query embedding and exact passage search]
    D --> E[Bounded rank fusion and source previews]
    E --> F[Versioned pull and current eligibility recheck]
    G[Source mutation] --> H[Durable index job]
    H --> I[Local document embedding worker]
    I --> J[Version-checked passage publication]
    J --> D
```

The compiler retains responsibility for scope, sensitivity, applicability,
authority, mandatory instructions and competing positions. The index receives
eligible optional source versions and returns at most 100 note matches. A match
contains a record ID, version, body hash, similarity and original byte span.
The compiler validates that entire result before using it.

The SQL search joins the eligible versions, hashes and configured model identity
before computing distances. It uses exact cosine distance across the matching
passages, selects the best passage per note, then returns at most 100 notes.
There is no approximate vector index or post-search permission filter. Its
input is the compiler's [scoped scan](index-and-pull.md#scope-size), so a scope
beyond the scan limit searches the same window of notes by meaning.

The compiler loads current sources in batches of 256 within its existing
repeatable-read transaction. It retains every scoped candidate and the same
privacy and applicability checks. Ordinary A/context notes can skip further
database reads only when that snapshot shows no scope authorization, forgotten
dependency, conflict membership or evidence reference. Other sources use the
full eligibility path. Candidate receipt details are written together; a failed
write rolls back the retrieval receipt.

## Derivation and currentness

The persistent semantic schema stores derived state in `semantic_document`,
`semantic_passage` and `semantic_job`. It requires the PostgreSQL `vector`
extension to be available to the installer, and schema initialization creates
the extension when absent. Runtime agents do not receive database credentials or
an embedding-write operation.

A source insert, version change or lifecycle change updates the job queue in
the source transaction and removes old indexed passages. Forgetting excludes
vectors when the payload is excluded; ordinary deletion cascades through the
derived rows. SQL deletion retains the existing limitations for dead tuples,
WAL and backups.

Each indexing attempt holds a 12-minute lease: the 10-minute embedding limit
plus two minutes to publish. It reads the source, embeds outside the
transaction, and locks the current record followed by the job before
publishing. It verifies the lease, active lifecycle, version, body and payload
availability. An edit supersedes unfinished work. A failed attempt is retried
after a persisted delay that increases by five seconds to a maximum of five
minutes. When shutdown interrupts embedding, the indexer takes up to three
seconds to release that job's lease and schedule a retry. A crashed attempt
or a failed cleanup becomes eligible after lease expiry.

Opening the index schedules missing current documents and documents from another
model identity. The index is rebuildable from current sources. A model change
does not make old vectors eligible for the new query encoder.

Sources without a searchable document under the selected identity are claimed
first. Refreshes of documents that are still searchable wait behind them, so an
edit made during a bulk rebuild is not queued behind the whole population.

### Full rebuild under the selected identity

To re-derive every current document without changing the selection or
restarting the API, an unscoped local operator queues the whole population for
the running indexer:

```sh
printf '{"request_id":"%s","reason":"%s"}' "$(uuidgen)" "full semantic rebuild" |
  cairn semantic-requeue
```

The command reports `eligible`, `queued` and `already_queued`. It names no model.
The indexer embeds each job with its own worker and replaces that source's
document in the transaction that publishes the successor. Existing documents
therefore stay searchable throughout, and coverage never drops. One statement
adds every absent job, so an interrupted call queues all or nothing. A repeated
call adds only the jobs that are missing and leaves pending, leased and
backed-off jobs as they are. If the API stops mid-rebuild, the jobs remain in
place. A stranded job becomes due again when its 12-minute lease expires, and
the restarted indexer finishes the queue. The rebuild is complete when no job
remains and every current document's `indexed_at` is later than the requeue.

## Model and process ownership

The local CPU model is `BAAI/bge-small-en-v1.5`, served by the staged Rust embed
worker ([package guide](semantic-package.md)). The earlier Python FastEmbed worker
is retired. The embedding worker returns 384-dimensional vectors and original UTF-8 byte
spans. It normally uses 128-token windows with a 96-token stride, including the
final shorter window. For unusually token-dense notes, the stride increases to
cover the whole source within 256 passages. Each passage is checked against the
model's input limit. The model identity is the worker-reported `model_sha256`
derivation identity, separate from the executable hash; the package records the
model, native runtime and source identities it was staged from.

The API owns separate persistent worker processes for query and document
embedding. Background work cannot occupy the query worker. A concurrent query
that finds its worker busy falls back immediately. Indexed search has a
two-second deadline. The API cancels, reaps and joins both workers on shutdown.
Workers receive a restricted environment without the database DSN and use
prepared local files.

Embedding one note may take up to 10 minutes, including a cold worker start.
The limit detects a stalled worker; it is not a speed target. The worker runs
each window through the model separately, so the time depends on the number
and size of windows and on CPU speed. The slowest notes are 65,536 bytes of
one-character tokens, such as a long run of punctuation: 256 windows of 288
tokens. Such a note takes about 100 seconds on a 2021 desktop CPU (Intel
i5-11400F) and took 163 seconds on a Google Cloud e2-standard-4 (2.2 GHz
Xeon).
[Installation qualification](semantic-package.md#staging) gives its test
documents the same limit. A separate timing check sends 65,536 ASCII
question marks and requires all 256 passages within that limit. If a note exceeds the limit on a slow host, the
indexer retries it with the usual backoff. Until it succeeds, the note is
missing from search by meaning; keyword search still finds it.

## Ranking and delivery

New ready persistent searches use `cairn.semantic/19` (or `cairn.semantic/20`
with a [separate `semantic_query`](semantic-discovery.md#separate-lexical-and-semantic-input))
and `interleaved-scope-recency/5` through `/8`. They retain up to 100 lexical candidates
and up to 100 dense matches. At each rank, lexical comes first and dense second;
a record already exposed is skipped. Membership in both lists earns no extra
position. If one list ends, the other continues. The lexical channel uses the same distinct-term integer IDF and query-specific
[adjacent-compound matching](index-and-pull.md) as ordinary lexical search.
Its document frequencies include the complete eligible optional cohort, including
zero-match notes and admitted competing positions, but exclude mandatory and
rejected sources. Dense ordering remains cosine score/record ID. Weighted lexical
scores choose positions in the lexical list; they do not become extra scores in
the interleaved list.

Existing entity, failure-signature and quoted-text preferences remain outside
this ordering. Mandatory instructions remain independent of optional ranking.
Within an ordinary tier, each channel's first `k` records is exposed within at
most `2k` positions before packing. Outer preferences, whole conflict groups,
deduplication of equal bodies and context budgets can change delivered positions.
This is candidate exposure, not an applicability or confidence judgment. It can
promote a strong one-channel hit and demote a note favored by both channels.

The four new ranking versions retain the ordinary, literal, failure-signature
and entity preference tiers, respectively, and the existing preview policies of
interleaved `/1` through `/4`. An adjacent spelling match does not satisfy an
exact quoted substring. Neither ranking nor similarity establishes currentness.

Historical `cairn.semantic/16` and `/18` packages retain interleaved `/1` through
`/4` with their original unweighted lexical channel. Historical
`cairn.semantic/15` packages with `hybrid-scope-recency/1` through `/4`
retain reciprocal-rank fusion exactly: each bounded list contributes
`floor(1,000,000 / (60 + rank))`, with ranks starting at one. Replay rejects mixed
schema/ranking contracts; it never applies the new rule to an old receipt.

`discovery.state: ready` means the indexed result passed validation. Its
`coverage.indexed` and `coverage.eligible` report coverage of the eligible source
set. New or changed notes that lack vectors can still appear through lexical
matching. During startup, with no indexed eligible notes, or after a worker or
index failure, the response is labelled `DEGRADED_NO_EMBEDDINGS` and uses lexical
selection. Invalid index output is also discarded as a whole. IDF/compound observations
are applied only after a valid ready result; unavailable, invalid and not-needed
paths retain their earlier lexical fallback contract. The older request-scoring
semantic backend is unchanged.

An entry's `summary_span` addresses the original source excerpt used in its
preview; added omission markers are outside that span.
When available, `match_span` addresses the complete scored passage and can be
used as a bounded pull span. Class C instructions and marked competing positions
require whole pulls and do not expose partial-pull hints. A similarity score or
matched passage does not establish relevance or correctness; the consuming agent
must inspect the source before relying on it.

Historical recompile uses retained passage matches and ranking features, without
calling the model or consulting today's vector index. Existing package versions
keep their earlier ranking behavior. Pull still checks current source version
and eligibility, so a formerly valid hit cannot authorize stale delivery.

## Configure and verify

Stage the Rust package, make the extension available, and apply the repository's
normal installer migration before selecting the backend:

```sh
bash scripts/install-semantic.sh --stage-rust ...   # see docs/semantic-package.md
cairn migrate
cairn serve --semantic-rust-config /absolute/path/semantic-rust-embed.json
```

Use the installation's existing database and identity configuration. Staging
does not change a running service. Choose one of `--embedding-command` (an
executable implementing the embedding protocol, such as a staged `embed`
launcher), `--semantic-command`, `--semantic-stream-command` or the explicit
[`--semantic-rust-config` selection](semantic-worker-comparison.md#rust-workers-through-go);
they cannot be combined. When none of these four flags is given, `cairn serve`
loads `$CAIRN_HOME/semantic-rust/active-embed.json` (by default
`~/.local/share/cairn/semantic-rust/active-embed.json`) if that file exists;
[package activation](semantic-package.md#staging) writes it. `--no-semantic-rust`
turns this automatic selection off. Rust mode `embed` uses the same asynchronous
index owner and separate query/document processes. With no flag and no active
configuration, no worker is selected, and no mode falls back to another worker.
A missing or invalid explicitly selected worker configuration or executable stops
`cairn serve` at startup, as does an invalid active configuration or one that is
not an owner-only regular file owned by the service user. If the selected worker
fails at run time, semantic discovery reports itself unavailable, search returns
labelled lexical results and the API logs
`semantic indexing unavailable; lexical retrieval remains available`.
`--semantic-idle-timeout` applies only to the request-scoring stream worker.

The existing search interface remains:

```sh
cairn agent --token-file "$HOME/.local/share/cairn/hosted-agent.token" search \
  --repo "/projects/shared-memory" --task retrieval-check --run retrieval-check-1 \
  --semantic 'Where should persistent storage live?'
```

Read `discovery.state` and coverage, then inspect the returned source through its
pull arguments. Model unavailability does not imply an empty collection.
To disable this backend, remove its serve flag, then either add
`--no-semantic-rust` or remove the active selection, and restart the same API
build. To remove the active selection:

```sh
bash scripts/install-semantic.sh --stage-rust \
  --destination "${CAIRN_HOME:-$HOME/.local/share/cairn}/semantic-rust" --deactivate
```

Removing the serve flag alone leaves an existing `active-embed.json` selected.
Retained receipts and lexical operation remain supported. Do not drop derivation
tables or roll back migrations as an ordinary configuration change.

`cairn.semantic/19` seals the IDF cohort, frequencies and integer scores
alongside the existing dense digest and passage observations. Recompile verifies
both without a model call. A same-request retry retains the sealed ranking and
preview policy, while recomputing current eligibility and content and checking
the original intent and exact seal. Changed sources, dense output or
availability can still return `STALE_PACKAGE`; use a new request ID for current
results. Unknown ranking versions refuse replay, and older readers cannot
replay `cairn.semantic/19` receipts.

## Use your own embedding server

`cairn embeddings use` makes search by meaning use an embedding server you
already run (an OpenAI-compatible `/v1/embeddings`) and, if you want, rerankers
(`/v1/rerank`). The built-in Rust worker stays available as a fallback, and an
installation without this setting works as before.

```sh
cairn migrate
cairn embeddings use http://127.0.0.1:8080/v1/embeddings --rerank http://127.0.0.1:8081/v1/rerank
cairn embeddings status
cairn embeddings off
```

`use` checks each server with made-up text and then saves the choice in
`embeddings.json` (owner-only) in Cairn's data directory. If `cairn-api.service`
is running, `use` restarts it, unless you give `--no-restart`. If a check fails,
nothing is changed. A server on this machine needs no permission flag. `--mine`
says the other machine is yours, so every question and note can go to it.
`--allow-private` lets questions and notes go to a server that is not yours. It
applies only to that exact URL and the address it resolves to now. Cairn refuses
any other server before it sends anything. `--model` and `--rerank-model` set
the model names to send.

Use `--backup URL` to add a second embedder. Put the nearer server first.
Cairn tries the primary first for indexing and questions, including after a
failure. The backup must return compatible vectors for three public sentences
(the same width and cosine similarity of at least 0.99 for each). Cairn checks
this before saving the setting and verifies the vector space again at runtime.
Both use the generation's text preparation. Failed requests can switch to the
backup within the search deadline. An incompatible backup cannot replace the
primary's existing index. Status lists the primary as `embedder 1`, the backup
as `embedder 2` once contacted, and the overall index as `embedder`.
To remove the backup, run `use` again without `--backup`.

The API builds one index generation for each combination of model and text
preparation (question form, document form and passage size). Vectors of any
width are kept. Indexing runs in the background and the API checks the model
regularly. If the server's model or the text preparation changes, a new
generation builds by itself. If the model changed under the same name and width,
each batch is checked before publication and suspect work since the last good check is discarded. A refused note is retried after a short delay. While a generation builds,
search uses the newest ready generation of the same model and question form. A compatible backup can also keep serving the previous generation while the
primary rebuilds. If no server can answer, search reserves time for the
built-in index (when configured), then falls back to keywords. The API keeps the current generation and the newest other ready one.
So `off` followed by `use` with the same server again does not need a full
rebuild. Only notes written or changed in the meantime are indexed. Every
deletion or exclusion removes a note's vectors from every generation in the
same transaction, also while the setting is off. Search reads only current,
eligible sources. Qwen3-Embedding models use their retrieval instruction and
1,600-byte passages with a 1,200-byte stride. Other models use 480 and 360
bytes. To override, set `query_template`, `document_template`, `window_bytes`
and `stride_bytes` in the file. A change starts a new generation.

Each fallback gives one short warning in three places. The first is
`discovery.warning` in the search result, which hook recall also carries next to
`state` and `coverage`. The second is `cairn embeddings status`. The third is
the API log, once for each change of state. Fallbacks include a server that
cannot be reached, is slow or fails, a changed model, an index that is still
building, and an address that is no longer allowed. The warning is not part of
the sealed receipt and does not count against a context budget.

Search keeps its two-second limit. Reranking is off unless you give `--rerank`.
It orders the first `--rerank-results` notes of the merged order (2 to 100,
default 20) within the existing preference tiers. It sends each note's first 300 bytes and its stored passage nearest
the question in one request. This is the document that retrieval evaluation
scored as "head+best". A note that is not indexed yet sends its first passage,
with no embedding call. You can repeat `--rerank` for servers that run the same
model. A search uses the one with the fewest of the API's requests in flight,
so scores from two servers never mix in one ranking. If that server fails, the
search tries the next one and reports the switch. A secondary reranker whose
reported model differs from the first server's last observed model is skipped.
Each reranker has its own state in `status`. The time
limit counts from the start of the search, including time spent waiting for a
reranker. If no reranker answers in time, the search keeps its original order
and gives a warning. The receipt seals the rerank identity and each note's rank,
so replay reproduces the order without calling the reranker.

Migration 118 adds tables, functions and triggers only. It does not rewrite or
scan existing tables. Until it commits, it holds SHARE ROW EXCLUSIVE locks on
`memory_record`, `record_version`, `record_relation`, `record_applicability`,
`documentarian_support` and `agent_team_campaign`. These locks block writers
but not readers, usually for less than a second. It waits up to five seconds per lock acquisition. The total wait can be longer. If the wait is longer, it fails with `TIMEOUT`, changes
nothing, and you can run it again later. As after any migration, an older
binary refuses the newer schema (`SCHEMA_MISMATCH`). To go back to an older
binary, restore a backup taken before the migration. To stop using the server,
`cairn embeddings off` is enough.
