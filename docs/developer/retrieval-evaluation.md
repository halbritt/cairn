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
| `score` | Rank, score and compare setups |

Run `cairn-retrieval-eval COMMAND -h` for the flags of one command.

### Take a snapshot

The snapshot reads in a repeatable-read, read-only transaction and copies the
stored passage vectors in small batches with a pause between them.

```sh
cairn-retrieval-eval snapshot --dsn "$CAIRN_DATABASE_URL" --collection "$HOME/git/your-repo"
```

### Embed with an OpenAI-style endpoint

`embed` posts note passages and questions to `/v1/embeddings` and saves the
vectors under a label. Start the embedding server yourself. Configure it so an
input longer than its batch size fails instead of being truncated; the client
then splits that passage in two and counts the split, so no text is dropped
silently.

```sh
cairn-retrieval-eval embed --label qwen3-q8 --endpoint http://127.0.0.1:8090/v1 --preset qwen3-0.6b
```

A preset sets the query and document templates, the passage window and the
vector width:

| Preset | Query template | Window / stride | Width |
| --- | --- | --- | --- |
| `bge-small` | BGE retrieval prefix | 480 / 360 bytes | 384 |
| `qwen3-0.6b` | `Instruct: <task>` then `Query:` on the next line | 1600 / 1200 bytes | 1024 |

`--query-template`, `--document-template`, `--window-bytes` and
`--stride-bytes` override the preset. Use a new label for each variant. `embed`
saves progress every two minutes; run the same command again to resume.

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
matches a repository-scope index search over the same notes.

## Metrics and verdicts

Labels grade each judged note for a question: 2 answers it, 1 is related, 0 is
not relevant. Notes without a label count as not relevant.

| Metric | Meaning |
| --- | --- |
| `ndcg@10` | Graded ranking quality of the first 10 results, gain `2^grade - 1` |
| `success@10` | An answering note is in the first 10 |
| `recall@10` | Share of answering notes in the first 10, out of at most 10 |
| `mrr@10` | Reciprocal rank of the first answering note |
| `target@10` | For known-item questions, the source note is in the first 10 |
| `judged@10` | Share of the first 10 that carry a label (coverage, not quality) |

Each mean has a 95% percentile bootstrap interval over questions. Each paired
comparison reports the mean difference with its interval, a two-sided paired
sign-flip randomization p-value and the minimum detectable difference (MDE):
`2.8 × sd(paired differences) / sqrt(n)`, the smallest true difference this set
detects with 80% power at alpha 0.05. The verdict is one of:

- `A better` or `B better`: the randomization test gives p < 0.05.
- `equivalent within the margin`: the whole interval lies inside
  `±--margin` (default 0.03).
- `not separable with this set`: neither; the set is too small or too noisy
  to tell the setups apart at this difference.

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
search, one embedding setup's dense and hybrid rankings), it removes the
relevant notes only that family found and rescores. The drop for the
family's own system estimates how much a setup that was not in the pool loses
to unjudged notes.

When a new setup ranks notes that were never judged, its `judged@10` falls.
Judge those notes with the same protocol before you trust a difference:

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
