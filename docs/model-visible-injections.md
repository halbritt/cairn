# Model-visible text from the lifecycle

Use this inventory to interpret [the swarm view's context measurements](swarm-view.md).
A byte count describes UTF-8 text Cairn supplied. It cannot show that a model
read the text. A limit on escaped JSON can be stricter than a limit on the
text inside it. A transport frame, a window allowance, and a model-facing
message each have different boundaries.

## Where text enters a turn

Paths in this table start under `internal/lifecycle/`. The last column
describes the original recall and delivery estimates. The separate
output counters below measure complete writes. **Partial** means the bytes may be part of a larger measured
body and cannot be isolated as a separate charge.

| Path and writer | Byte limit or current constraint | Session evidence |
| --- | --- | --- |
| Session start, resume, compaction restore and prompt recall in `memoryhook/start.go`, `ordinary.go` and `claude_recall.go` | `context_bytes` defaults to 12,000, range 1,000–65,536. The renderer fits selected memory, required guidance, reminders and restored source inventory in the grant. Prior startup output can reduce a prompt grant. | Completed recall reports injected bytes before the final harness join. |
| Bound inbox and recall in `memoryhook/inbox_delivery.go` | Remaining grant after prior output and reserved native reads. A source preview can use up to 4,096 bytes. Required material must fit whole or the hook refuses. | Partial. A linked delivery takes precedence over a recall observation for the same delivery. |
| Full, compact and digest inbox output in `coordination/compatibility.go`, `digest_cli.go` and `message_header.go` | Checked control text has a 2,048-byte cap. Compact inline and digest fit checks use 4,096 bytes. The oversized preview uses at most 1,500 bytes. These limits apply to different renderings. | Reported delivery output, including a Stop reply that puts the inbox in the decision reason. A claim or automatic settlement alone contributes no bytes. |
| Identity banner, fresh-worker reminder and handoff advisories in `coordination/hook_cli.go` | Included in the combined reply where a final limit applies. No uniform standalone limit. | Partial when carried by measured output. A banner alone has no dedicated observation. |
| Editorial context, including OpenCode TurnStart refresh, and campaign ledger delta in `coordination/documentarian.go` | Editorial limit 3,000. Ledger wake delta defaults to 2,000 in `core/campaign_delivery.go`. The inbox bridge also checks the optional addition against remaining room. | Partial. The editorial marker and ledger acknowledgment track delivery state, not byte counts. |
| Waiting-work cue in `coordination/hook_cue.go` and `display/display.go` | Checked model fallback uses the 2,048-byte control limit. Direct coordination outputs use the same cue limit. A display-only message is sanitized to 512 bytes and excluded. | No standalone model cue count. |
| Capture warning in `memoryhook/capture_problems.go` | Warning text is sanitized to 512 bytes before Codex adds its instruction and separator. | No separate count for the appended instruction. |
| Automatic wake in `coordination/watch_wake.go` and `wake/wake.go` | Fixed wording and three UUIDs. `TestModelVisibleWakeBudget` budgets 1,024 for the prompt and 1,536 with the Claude channel wrapper, including up to 256 bytes for the native session ID. | Submission state does not meter the prompt or guarantee a turn started. |
| Final reply in `harnesshook/harnesshook.go` and `installation.go` | The installed Codex route fits recall before an inbox claim, reserves 2,500 bytes for inbox handling and checks the serialized reply against 12,000. Checked Codex coordination also tests its own serialized output. All joins also enforce the outer text budget below. | The estimates predate the final join. |

The [shared hook entry](reference/harness-hook.md) joins inbox and memory
in that order for Claude-shaped replies. Antigravity uses an ephemeral
message and a nested system-message step, both model-visible. A top-level
display warning is different. The OpenCode and Hermes adapters forward
hook context through their native interfaces. Check the actual adapter
output when measuring separators or additional formatting.

Codex, OpenCode and Hermes queues, the Claude channel and the terminal
transport use the same wake text. The queue protocol can carry more bytes
than the prompt budget. The wake budget test checks the formatter with
valid registered identifiers. It does not meter a queue, an external
channel implementation or a terminal write.

## Output limits and per-session counts

`internal/injection` enforces these outer limits before a lifecycle writer
emits a reply. Smaller renderer, grant and transport limits still apply.
The cap for a join includes the two newlines between inbox and memory.

| Counter key | Maximum UTF-8 bytes | Measurement |
| --- | ---: | --- |
| `start`, `prompt`, `memory` | 66,560 | Direct memory output at session start, prompt submission or another hook. The allowance includes 1,024 bytes for a warning and instructions outside the grant. |
| `coordination`, `stop` | 81,920 | Direct coordination output, including banners and a continuation reason. Allows 16,384 bytes beyond the maximum recall grant for control text and advisories. |
| `cue` | 2,048 | Direct model-facing post-tool cue. |
| `joined` | 148,482 | The final combined reply after fitting and capture handling. |
| `wake` | 1,024 | Bound Codex or Hermes prompt, or an OpenCode queue prompt with matching text and delivery. |
| `terminal` | 1,024 | Exact terminal wake observed on a Muse prompt or the first Agy invocation of a turn. |
| `channel` | 1,536 | Bound Claude prompt including the channel wrapper. |

The writer counts decoded `hookSpecificOutput.additionalContext`, continuation
reasons, Antigravity ephemeral messages and nested system instructions.
It excludes JSON escaping, top-level display warnings and refusal diagnostics.
A short write never earns a count. The watcher checks the prompt before
transport preparation. Only a matching wake input followed by successful
coordination output supplies evidence of the prompt. The joined reply is a
separate output. The OpenCode adapter normally supplies only identifiers,
which leave the input size unknown. A count requires the complete current
or legacy prompt in the bound callback. Terminal submission alone also
leaves the size unknown. For a terminal count the hook must see a retained
target, the exact prompt for the current session and execution, and the
same delivery in its rendered inbox. Later Agy model calls in the same
turn cannot count that prompt again.

The swarm context room exposes `injection_paths` on each session.
Each key has a `count` and `bytes` since the latest observed compaction or
session start. The existing observation channel carries the marker
`cairn-injection/1`, a fixed path, the session identity and the byte count.
It receives no model text. These rows are excluded from inbox totals.
The older `injected_bytes` estimate can cover the same text. Never add the
two measures together.

Direct launchers and verified installation joins report after a successful
write. Children of a join suppress intermediate output counts, including
when capture is dropped or recall is reduced. The staged hook selection
has no verified reporting connection for its final join. It still enforces
the cap. Missing evidence, including an unavailable observation service,
is unknown. Reporting is best effort and does not retry delivery.
Either profile opting out with `delivery_observations: false` or
`recall_observations: false` suppresses the installed joined count.
Set `CAIRN_DELIVERY_OBSERVATIONS=0` to disable reporting while retaining
the limits. This also turns off existing client delivery observations.

## Reading and extending the measurements

The session view uses `core/swarm_view_context.go`. Keep [explicit memory reads](recall-window.md), user-requested
tool output and [managed files](managed-context.md) separate from automatic
lifecycle text. Writing a file does not establish that a harness injected it.

For a new writer, add its path and byte limit together in
`internal/injection/budget.go` and use `WriteReply`. Unknown paths fail before output.
Identify the final model field, include separators and
wrappers, and test multibyte input at the limit and one byte over. Check
that a failed write, a display-only warning and a suppressed message add
nothing. Count a joined delivery once. Store only bounded counts by session
and path. Do not copy prompts, message bodies, commands or token paths into
telemetry. An output budget or a successful claim alone does not fill the
gaps in the table.
