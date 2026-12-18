# Retrieval evaluation

`cairn-retrieval-eval` measures whether one retrieval setup finds the right
notes better than another. It scores Cairn keyword search, an embedding model
on its own (dense) and Cairn's semantic search, which interleaves keyword and
dense results (hybrid). It works offline from a snapshot of your shareable
notes, a question set and relevance labels, so it does not load the live
service or database while it ranks.

Use it before you change the embedding model, its input format or the passage
windows. A result tells you which setup ranks known answers higher, with an
uncertainty interval, and whether the question set is large enough to tell the
two setups apart.

## What stays private

The snapshot, the questions and the labels contain the text of your notes.
They live in a private data directory, by default
`$XDG_DATA_HOME/cairn-embeddings-eval` (`$HOME/.local/share/...`), mode 0700.
Set `CAIRN_EVAL_DIR` or pass `--data` to use another directory. Do not commit
that directory. The results JSON contains only setup names, model identities,
counts and scores.

The snapshot reads only active `shareable` notes in repository scope, with the
same eligibility filters as a repository-scope search. It counts the private
and task-scoped notes it leaves out and records the counts in
`snapshot/snapshot.json`.

## Build

```sh
go build -o "$HOME/.local/bin/cairn-retrieval-eval" ./cmd/cairn-retrieval-eval
```

Build from a checkout so Go stamps the commit into the binary. Every results
JSON and assessment report records that revision and whether the tree had
uncommitted changes (`tool`). Go does not stamp a build in a linked git
worktree; there, pass the commit yourself:

```sh
go build -ldflags "-X github.com/halbritt/cairn/internal/retrievaleval.Revision=$(git rev-parse HEAD)$(git diff --quiet HEAD || echo -modified)" \
  -o "$HOME/.local/bin/cairn-retrieval-eval" ./cmd/cairn-retrieval-eval
```

## Commands

| Command | Purpose |
| --- | --- |
| `snapshot` | Copy shareable notes and today's stored worker vectors from PostgreSQL in one read-only transaction |
| `embed` | Embed every note and question with an endpoint or with today's worker |
| `pool` | Collect candidate notes for judging from several rankers |
| `packets` | Write blind judging packets for a pool or a list of pairs |
| `ingest` | Validate judge answers and add them to the labels |
| `unjudged` | List top-ranked notes of new setups that have no label |
| `agree` | Measure agreement between two judging passes and record adjudicated labels |
| `rerank` | Score ranked notes with a `/v1/rerank` server and cache the scores |
| `score` | Rank, score and compare setups |
| `assess` | Judge a setup's new results with a hosted model, compare it with the current setup and write a verdict, unattended |

Run `cairn-retrieval-eval COMMAND -h` for the flags of one command.

### Take a snapshot

The snapshot reads in a repeatable-read, read-only transaction and copies the
stored passage vectors in small batches with a pause between them.

```sh
cairn-retrieval-eval snapshot --dsn "$CAIRN_DATABASE_URL" --collection "$HOME/git/your-repo"
```

Every note records its sensitivity and scope, and the snapshot refuses to
write a note that is not shareable or is limited to a task or run, even
though its query already selects only those. A snapshot taken before notes
recorded their sensitivity is refused by `assess` until
`snapshot --check-scope --dsn ...` has read the current sensitivity and
scope of each of its note versions from the database. That check rewrites
the note file with the fields added and leaves the snapshot ID unchanged; a
note that is no longer shareable, or no longer exists, makes it fail.

### Embed with an OpenAI-style endpoint

`embed` posts note passages and questions to `/v1/embeddings` and saves the
vectors under a label. Start the embedding server yourself. Configure it so an
input longer than its batch size fails instead of being truncated; the client
then splits that passage in two and counts the split, so no text is dropped
silently.

```sh
cairn-retrieval-eval embed --label qwen3-q8 --endpoint http://127.0.0.1:8090/v1 --preset qwen3-0.6b
```

The endpoint must be an explicit loopback IP address (`127.0.0.1` or
`[::1]`); host names, including `localhost`, are refused. To use a server on
another of your own machines, name its exact address with
`--allow-host IP:PORT`; every other address stays refused. The flag applies
to one command line only: `score`, `pool`, `unjudged` and `rerank` need it
again before they send text to that address. The client ignores proxy
settings, connects only to loopback addresses and the named ones, and does
not follow redirects. A cached endpoint is checked the same way when `score`
adds missing question vectors.

One label holds vectors from one model and one setting. When a set is
started, `embed` records the requested model's own entry in the server's
`/models` list (its id and metadata such as file size and width; other
listed models and their order do not matter), the model name the server
reports in its responses, and the vectors of fixed probe texts. Every request
carries a probe. A run or a resume stops, and keeps no vector from that
server, when a probe vector differs (cosine below 0.99), the width differs,
a response reports another model name or the model's metadata changes. The
0.99 limit lies between the prototype measurements: correct setups on other
batch sizes and GPUs scored at least 0.99896, every misconfiguration at most
0.953. `score` gives no verdict for a set without this pin, such as one
embedded by an earlier version.

A preset sets the query and document templates, the passage window and the
vector width:

| Preset | Query template | Window / stride | Width |
| --- | --- | --- | --- |
| `bge-small` | BGE retrieval prefix | 480 / 360 bytes | 384 |
| `qwen3-0.6b` | `Instruct: <task>` then `Query:` on the next line | 1600 / 1200 bytes | 1024 |

`--query-template`, `--document-template`, `--window-bytes` and
`--stride-bytes` override the preset. Use a new label for each variant. `embed`
saves progress every two minutes; run the same command again to resume.
Byte windows overlap, and every byte of text falls in at least one passage.
Cairn's own worker splits in model tokens with overlapping windows and has
no gap either.

To score today's worker, embed with its configuration. It copies the stored
passage vectors from the snapshot, embeds the questions with the worker and
re-embeds a sample of notes to check that the stored vectors match the worker:

```sh
cairn-retrieval-eval embed --label bge-small-worker --worker-config "$WORKER_CONFIG"
```

### Score

```sh
cairn-retrieval-eval score --setup bge-small-worker --setup qwen3-q8 --setup qwen3-q8@512
```

`LABEL@512` scores the first 512 dimensions of a Matryoshka model,
renormalized, without a second embedding run. Each setup is scored as dense
and as hybrid; keyword search is always included. Keyword and hybrid ranking
use the same Go ranking code as the store (`core.RankOffline`), so the ranking
matches a repository-scope index search over the same notes, with two
differences:

- The ranking is Cairn's candidate order before the response budget step.
  An agent's results page can leave out entries that do not fit its size
  budget; the evaluation scores the order, not the page.
- Dense search is exact, over every passage, in memory: a float32 dot
  product of unit vectors. Production computes pgvector cosine distance.
  Both round scores to millionths and break ties by record ID, so only
  near-ties can order differently.
- Hybrid ranking receives, as in production, the 100 closest records from
  the dense channel (`semantic/index.go`), copies of a body included; Cairn's
  ranking then shows each body once. The standalone dense ranking and the
  pool drop copies before their 100-record and pool cutoffs, so copies of one
  body cannot crowd other notes out.

A setup that has not embedded every snapshot note is scored, but its
comparisons get no verdict.

### Rerank

`rerank` scores, with a cross-encoder served at `/v1/rerank`, every note
that keyword search and the named setups put in their first `--depth`
results (default 50), and caches the scores in the data directory.
`score --rerank LABEL` then adds, for every system, the ranking whose first
20 and first 50 results (`--rerank-depth`) are reordered by those scores,
and compares each with the ranking it reorders. Scoring reads only the
cache; it needs no server.

```sh
cairn-retrieval-eval rerank --label qwen3-rerank --endpoint http://127.0.0.1:8087/v1 \
  --model Qwen3-Reranker-0.6B --setup bge-small-worker
cairn-retrieval-eval score --setup bge-small-worker --rerank qwen3-rerank
```

The reranker reads a query and one piece of a note at a time. A note that
fits its input is sent whole. A longer note is cut into overlapping windows
of 6000 bytes, 5000 bytes apart (`--window-bytes`, `--stride-bytes`), and
the note takes the score of its best window: the passage that matches the
query best, as judged by the reranker itself. 6000 bytes is about 1500
tokens of prose and about 3000 of dense identifiers, inside a 4096-token
budget for query and passage together. A window the server refuses as too
long (HTTP 400) is split in two and both halves are scored, so no text is
truncated. Equal scores keep the original order. A note with an empty body
is not sent and ranks last among the reranked notes.

`--passages` sends less than the whole note, chosen only from what a live
search has: the passages stored for the note in one embedding setup (their
spans and vectors, `--setup` given exactly once) and that setup's vector of
the question, at the setup's width. Each stored passage is ranked by its
dot product with the question vector, highest first; equal products keep
the passage stored earlier. The first passage is therefore the span the
dense channel reports for the note.

| Mode | What is sent for a note |
|---|---|
| `windows` (default) | The whole note in windows, as above. |
| `best:N` | The note's N best stored passages (all, if it has fewer), each as its own document, byte for byte as stored. The note's score is the highest of them. |
| `head+best` | One document: the note's first `--head-bytes` bytes (default 300), cut back to just after whitespace within a fifth of that, else to a UTF-8 boundary; then a newline, `…` and a newline; then the best stored passage. When the best passage starts inside the head, the body from its start to the later of the head's and the passage's end. When that document would not be shorter than the note, the whole note. |

The query is the same `--query-template` text in every mode. A note or
question without a vector in the setup stops the run (embed first). A
document the server refuses is split in two, as in window mode. The label
pins the mode, N, the head size, the setup's name and its model identity;
another mode or setup needs another label. `score --rerank` and
`assess --rerank` use the cached scores as before.

```sh
cairn-retrieval-eval rerank --label qwen3-rr-best1 --endpoint http://127.0.0.1:8087/v1 \
  --model Qwen3-Reranker-0.6B --setup qwen3-q8 --passages best:1
```

A reranker label is pinned like an embedding label: its model name,
template and windows, the requested model's `/models` entry, the model name
the server reports and the scores of a fixed synthetic probe are recorded
when it starts. Every response must report that model name. The probe is
checked again after every question (scores within 5%, same order), and a
question's scores are kept only if it still matches. Run `rerank` again to
resume; it scores only the notes it lacks and keeps the recorded pin.
Reranked rankings bring notes from deeper in the first-stage ranking into
the first 10, so run `unjudged --rerank LABEL` and judge those notes before
comparing; until then those comparisons get no verdict.

`score --compare A,B` adds a comparison between two scored systems, for
example a reranked setup against the current setup's plain ranking.

### Assess a setup unattended

`assess` replaces the manual `unjudged`, `packets`, judging, `ingest` and
`score` steps for one question: is this setup better than the current one?

```sh
cairn-retrieval-eval assess --setup qwen3-q8 --baseline bge-small-worker
cairn-retrieval-eval assess --setup qwen3-q8 --rerank qwen3-rerank --rerank-depth 20
cairn-retrieval-eval assess --setup qwen3-q8 --rerank qwen3-rerank --rerank-depth 50 \
  --baseline qwen3-q8 --baseline-rerank qwen3-rerank --baseline-rerank-depth 20
```

The third command compares two depths using one cache. Use a different
`--baseline-rerank` label to compare two rerankers. Both caches must cover
the requested depths. The baseline reranker cannot be combined with a
stored reference.

The report repeats each comparison after dropping the relevant bodies that
only one source family contributed to the judging pool. As in `score`, the
two depths of one reranker share a family. A sign or verdict change indicates
sensitivity to those labels. This check leaves the main verdict intact.
Without the original pool, the report says the check is unavailable.

The command runs unattended.

1. Refuses to start unless every note of the snapshot is recorded as
   shareable and repository-scoped (see [Take a snapshot](#take-a-snapshot)).
   Checks that both setups have a model pin and cover every note. If not,
   it stops before any other step and reports no verdict.
2. Ranks every question with the deciding ranking of both setups:
   hybrid (what agents get) by default, or `--channel dense`. With
   `--channel both`, one run judges and scores the two together; hybrid
   decides and the dense comparison is reported below it. With
   `--rerank`, the candidate's ranking is reranked from cached scores (run
   `rerank` first).
3. Lists the notes in either first 10 that have no label and grades them
   with a hosted judge, at most `--batch-pairs` (100) pairs per call. Each
   call also carries `--known` (6) pairs that already have labels, mixed in
   blind. A call whose reply misses a candidate, or grades a known pair two
   grades away from its label, is rejected. The judge's grades are saved
   after each accepted call as the labels of judge `assess:NAME`.
4. Scores the comparison by a rule fixed before the run and writes a
   short report.

The verdict is one of `better`, `worse`, `no meaningful difference` and
`not enough evidence`, with the nDCG@10 difference, its 95% interval, the
p-value and the smallest detectable difference. The rule is the one in
[Metrics and verdicts](#metrics-and-verdicts) applied to the deciding
comparison. The report gives `no verdict` and the reason when a setup lacks
a pin or full coverage, when a note in either first 10 is still unjudged,
or when judging stopped.

Judges come from `judges.json` in the data directory, in order of
preference. The file stays private because its commands depend on your
machine and subscriptions:

```json
{"judges": [
  {"name": "claude-judge", "vendor": "anthropic", "stdin": true,
   "argv": ["claude", "-p", "--model", "MODEL", "--tools", "", "--strict-mcp-config",
            "--setting-sources", "", "--no-session-persistence", "--output-format", "text"]}
]}
```

`argv` may use `{prompt_file}`, `{output_file}` (the answer is then read
from that file instead of standard output) and `{workdir}`. Each call runs
in a new empty directory; the prompt and output files are in a private
temporary directory that is removed when the call ends, and each run
first removes any that an interrupted call left. Note text is fenced with
a random tag per call, so a note cannot close its fence. A judge gets only
`PATH`, `HOME`, `USER`, `LOGNAME`, `SHELL`, `LANG`, `LANGUAGE`, `LC_*`,
`TERM`, `TZ`, `TMPDIR` and `XDG_*` from the environment, plus the names in
an optional `"pass_env"` list (a trailing `*` is a prefix). Names that hold
credentials or database settings, or start with `CAIRN` or `MCP`, are never
passed. A judge therefore uses its subscription sign-in under `HOME`,
cannot use a paid API key, and cannot act as the calling agent. Configure every judge without tools, memory or MCP
servers where its command allows it: a judge must not be able to search
your notes. Leave out a command that cannot run without them.

The judge that starts a comparison grades all of it. When it is out of
quota (its output mentions quota or rate limits and holds no answers;
a JSON object with an `error` member is not an answer) or
fails twice, `assess` continues with the next judge and the report says
so. The report lists every hosted judge whose grades score the
comparison's questions, from this run or any earlier one, with its
agreement on the known pairs of all its accepted calls in every run: exact
agreement, mean difference, and the share it graded lower (of pairs
labelled above 0) and higher (of pairs labelled below 2) than the existing
label. Each call's known pairs include a pair that could show each
direction, borrowing one labelled question when the call's own questions
cannot. A direction that no known pair could show is estimated from the
judge's disagreement over all its known pairs, and the report says so; a
judge with no known pairs at all is reported as unmeasured and is not
shifted. The comparison is then rescored with the grades of each judge
whose shares are above 0 moved one grade up on its lower share or down on
its higher share, in every combination of judges and directions. A verdict
that changes in any of them becomes `not enough evidence`: it depends on
how strict a judge is, for example when a stricter judge graded one
setup's new notes. With more than four such judges the report gives no
verdict, because the combinations double with each judge. When every judge is out of quota, `assess` stops,
keeps the grades it has, and reports no verdict; the same command later
continues where it stopped. It stops the same way after `--max-calls`
model calls in one run, writing and judging together (default 24; 0 for
no limit), so an unattended run cannot use up the subscriptions; the
report gives the count.

Every report says which labels it was scored with (time, count and the
SHA-256 of `qrels.jsonl`). Labels that later runs add change the numbers of
an older report, for example when another setup's run finds relevant notes
that raise the ideal ranking; run the same command again for current
numbers (it judges nothing new). `assess --check-judges` sends each judge a
made-up question with one candidate and no note text, to confirm that its
sign-in works.

`--plan` counts the pairs to judge and stops before any call. `assess`
waits while the 1-minute load average is above `--max-load` (default:
twice the number of CPUs; run it under `nice -n 19` as well), holds a lock so that two runs do not overlap, and only
reads the snapshot and vector files in offline mode. The optional
`--live-settings` mode also reads the database and calls the configured
servers. Neither mode changes the live search setup. The report goes to
`assess/CANDIDATE--vs--BASELINE/report.md` and `report.json` (no note or
question text), each judge call to `calls/` in that directory, and one line
per run to `assess/ledger.jsonl`. With `--rerank`, the candidate's name, and
so its directory, includes the reranker label: `SETUP/hybrid+rerank:LABEL@20`.
A directory named before that (without the label) is moved to the new
name when the pool provenance of its judged pairs shows that this reranker,
and no other, produced them; otherwise it is left as it is. A call's
record is written as pending until its grades are saved, so a run that
stops in between neither loses nor double-counts it.

#### Fresh questions

`--fresh N` writes up to N known-item questions from the most recent notes
that no question targets (at least 120 bytes, first copy of a body, no near
duplicates). It uses the two-step method of the fixed set: one call shows
the notes and asks for the situation of an agent who would need each; a
second call shows only the situations and asks for the searches. The writer
is `--writer NAME`, by default the first judge in `judges.json` from another
vendor than the first judge. A question is dropped when its note is marked
unsearchable, its search has fewer than 2 or more than 20 words, it copies
five consecutive words of its note, or it repeats another question's
search. Question IDs carry the second they were written (`fYYYYMMDDTHHMMSS-NN`,
with a `.N` suffix when a run in the same second took that ID). Fresh questions go to `fresh-questions.jsonl` with the writer's
name and vendor; `questions.jsonl` is never changed.

A fresh question's target and its other top-10 results are graded blind,
like any pair, by a judge from another vendor than its own writer, so
questions from different writers are graded in separate calls. A question
whose grader does not grade its target 2 is excluded. Confirmed fresh
questions are scored apart from the verdict: as a comparison of the two
setups, or, against a reference, as the candidate's nDCG@10 and the share
of targets in the first 10 (also in the run that records a reference).
The judge-sensitivity check covers the fixed set only. Fresh questions need query vectors in every
setup: a worker setup gets them with `--worker-config`; an endpoint setup
needs `embed` again, and until then the report says that they were left
out. There is no separate held-back set: fresh questions are written after
a setup was tuned on the fixed set, so they are the untouched check.

#### Watching the live setup

`--reference FILE` compares the candidate with rankings stored in FILE
instead of with a baseline setup. When FILE does not exist, the run judges
the candidate's top 10 and records its rankings there (record IDs only).
Later runs on a newer snapshot compare the same questions, paired, with
the current labels, by canonical body like every ranking: a result that is no longer in the snapshot keeps its
label, and an unlabelled one that is gone prevents a verdict. This answers
whether search got worse for the same questions since the reference, from
a changed model, changed stored vectors or more notes. Record the reference
again (delete FILE) after accepting a change. A scheduled check keeps its
own data directory (seeded once with `questions.jsonl`, `qrels.jsonl` and
`judges.json`), takes a new snapshot each time and reports a regression when the verdict
is `worse`. Treat an incomplete run as a separate operational failure.

For an API using embedding servers, set `CAIRN_DATABASE_URL` to the
database connection and use the same owner-only settings file as the API.

```sh
cairn-retrieval-eval assess --data "$WATCH" --live-settings "$SETTINGS" \
  --collection "$COLLECTION" --reference "$WATCH/reference.json" --fresh 10 --max-calls 12
```

This command copies the eligible notes and their current server passage
vectors in one read-only snapshot. It requires a ready generation and full
coverage. The configured embedder must reproduce the generation's probe
vectors and text preparation. It embeds every question, including fresh
ones. When reranking is configured, the first results are reranked at the
configured depth with the head and best passage of each note. A failing
phase restarts on a compatible alternative when available. Without one,
the command stops. The reference, run ledger and report record the system,
generation digest, reranker model and depth. A comparison still runs when
the setup differs or an older reference lacks this information. The report
labels those cases explicitly. Changes in the corpus can affect the result
even with the same recorded setup. This measures the ranking for the snapshot. It does not measure
interactive latency, timeouts or client fallback behavior. Even with
`--plan`, it contacts the database and configured servers. The plan skips
the question writer and graders.

For an API using the built-in worker, take a snapshot and verify the worker
configuration before scoring.

```sh
cairn-retrieval-eval snapshot --data "$WATCH" --dsn "$DSN" --collection "$COLLECTION"
cairn-retrieval-eval embed --data "$WATCH" --label live --worker-config "$WORKER_CONFIG"
cairn-retrieval-eval assess --data "$WATCH" --setup live --worker-config "$WORKER_CONFIG" \
  --reference "$WATCH/reference.json" --fresh 10
```

## Metrics and verdicts

Labels grade each judged note for a question: 2 answers it, 1 is related, 0 is
not relevant. Notes without a label count as not relevant.

Notes with identical bodies count as one note. Rankings, labels, known-item
targets, judged coverage and pool provenance are all keyed by body, and a
later copy of a body is dropped from a ranking, as Cairn drops redundant
bodies from its results. A setup is neither rewarded for showing a body twice
nor penalized for showing it once.

| Metric | Meaning |
| --- | --- |
| `ndcg@10` | Graded ranking quality of the first 10 results, gain `2^grade - 1` |
| `success@10` | An answering note is in the first 10 |
| `recall@10` | Share of answering notes in the first 10, out of at most 10 |
| `mrr@10` | Reciprocal rank of the first answering note |
| `target@10` | For known-item questions, the source note is in the first 10 |
| `judged@10` | Share of the first 10 that carry a label (coverage, not quality); undefined for an empty ranking |

Each mean has a 95% percentile bootstrap interval over questions. Each paired
comparison reports the mean difference with its interval, a two-sided paired
sign-flip randomization p-value and the minimum detectable difference (MDE).
The sign-flip test assumes questions are independent and, when two setups do
not differ, that each question's difference is as likely to be positive as
negative. The MDE is a normal approximation,
`2.8 × sd(paired differences) / sqrt(n)`, of the smallest true difference
this set detects with 80% power at alpha 0.05; it is not reported when fewer
than 10 questions differ. The verdict is one of:

- `A better` or `B better`: the randomization test gives p < 0.05.
- `equivalent within the margin`: at least 100 questions are compared, the
  bootstrap interval lies inside `±--margin` (default 0.03, at most 0.2),
  and so does the interval after adding two pseudo-questions at +1 and two
  at −1, the largest possible differences. Without the padding and the
  floor, a few tied questions were enough for "equivalent". With them, a
  true difference at the margin that comes from a few questions improving
  fully is called equivalent at most about 4.5% of the time; this was
  checked from 100 to 800 questions at margins from 0.03 to 0.2. `score`
  refuses fewer than 1000 resamples.
- `not separable with this set`: neither; the set is too small or too noisy
  to tell the setups apart at this difference.
- `no verdict: ...`: a ranking in the comparison has an unjudged note in its
  first 10 on some question, covers fewer notes than the snapshot, or has
  no model pin. Unjudged notes count as not relevant, so one unjudged note
  moved to the top can decide a comparison. The message names the count
  and the `unjudged` command that lists the notes; judge them with
  `packets` and `ingest`, then score again.

nDCG@10 is the deciding metric; the others explain where a difference comes
from. With many comparisons, an occasional p < 0.05 on a secondary metric is
expected by chance. Questions for which no judge found an answering note are
not scored. Results are also split by question source (known-item, real) and
by query style (identifiers such as ticket IDs, hashes and paths, or plain
wording).

## Questions and labels

Two kinds of questions keep the set close to real use without copying text
from the target note:

- **Known-item questions.** A sampled note is shown to one writer, who
  describes the situation in which an agent would need it, without its
  distinctive wording. A second writer, who never sees the note, writes the
  search an agent would type from that situation, plus two reformulations.
  The sampled note is the known answer; other notes can also be relevant.
- **Real questions.** Searches agents actually sent to Cairn, selected for
  variety and with noise removed. They have no known answer; judged notes
  decide.

`pool` collects candidates for each question from keyword search, each named
setup's dense and hybrid rankings, an independent BM25 ranker on the query and
on each reformulation, the known answer and its near-duplicates. Judges see
the question and candidates in a fixed random order with short opaque IDs and
no source; long notes are cut to their opening and the passages that share
the most words with the question, with a path to the full text. A second
judging pass on a sample of questions measures agreement (`agree`). A third
pass grades each disagreement, and the median of the three grades becomes
the `adjudicated` label:

```sh
cairn-retrieval-eval agree -a j1 -b j2 --disagreements "$CAIRN_EVAL_DIR/judging/disagreements.jsonl"
cairn-retrieval-eval packets --pairs "$CAIRN_EVAL_DIR/judging/disagreements.jsonl" --name adjudicate
cairn-retrieval-eval ingest --dir "$CAIRN_EVAL_DIR/judging/adjudicate" --judge j3
cairn-retrieval-eval agree -a j1 -b j2 --resolve j3
```

`score` reports a pool bias check: for each pool source family (keyword
search, one embedding setup's dense and hybrid rankings, BM25, ...), it
removes the relevant notes only that family found and rescores every system
and every nDCG@10 comparison. The drop for the family's own system estimates
how much a setup that was not in the pool loses to unjudged notes; a gain for
another system, or a comparison whose sign or verdict changes, shows how much
the labels favour whoever found them.

When a new setup ranks notes that were never judged, its `judged@10` falls.
Judge those notes with the same protocol before you trust a difference.
`unjudged` also records, in `pool-supplement.jsonl`, which systems put each
note in their first 10, so the pool bias check covers the new setup:

```sh
cairn-retrieval-eval unjudged --setup qwen3-q8
cairn-retrieval-eval packets --pairs "$CAIRN_EVAL_DIR/judging/unjudged.jsonl" --name round2
cairn-retrieval-eval ingest --dir "$CAIRN_EVAL_DIR/judging/round2" --judge j1
```

Labels resolve in this order: `final`, `adjudicated`, `j1`, then any other
pass. `ingest` refuses an answer file with a missing, repeated or invalid
grade.

## Limits

The evaluation measures ranking quality on one snapshot of one collection. It
does not measure task outcomes, latency in the live service, private or
task-scoped notes, or other collections. Questions written from sampled notes
are known-item searches; they underrepresent searches whose answer is spread
over many notes. Judges are language models; the agreement pass estimates how
much their grades can be trusted.
