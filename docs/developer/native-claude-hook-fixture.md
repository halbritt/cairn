# Native Claude hook selection fixture

`scripts/check_r04_native_claude.py` checks staged lifecycle selections in an
explicitly selected Claude executable. It runs in the existing hybrid-runtime
isolation wrapper, with disposable homes, a local scripted Messages provider
and a synthetic Cairn API. It uses no model account or production installation.

The fixture stages immutable Go-only `cairn.lifecycle-compatibility/2`
selections A and B (receipts carry no `snapshot_root`) with the R-02
compatibility stager and R-04 hook renderer. For unbound selections
(`--profile unbound`, the default), every reached memory and coordination hook
runs the receipt-checked Go binary (`implementation == "go"`), using H13 for
recall/tool observation and `memory-capture` with H150 for PreCompact and
SessionEnd. Select `--profile bound-agent-tools` to use the enabled binding with
`agent_tools` recall: SessionStart, UserPromptSubmit, PostToolUse, and
PostToolUseFailure all assert `implementation == "go"` and run checked Go
`memory` with H13 and the eight receipt-selection flags. Other bound tool modes
remain outside this fixture. The fixture covers eleven start/prompt cases and
two native Read cases per profile (`unbound` or `bound-agent-tools`): one
successful read and one missing-file failure. Coordination reaches the
receipt-checked private Go image. `strace` binds each
startup, prompt and tool hook's launcher to the program and literal argv it executes in the same PID,
and checks that process's exit status. Native settings and hook-listing
readback must match the selected generation. Unexpected generation launchers,
startup hook errors and SessionEnd failures fail the fixture.

The eleven cases cover fresh and existing A, a separate control conversation,
cached A after staging B, fresh B, resumed B, the unchanged A control, missing
and corrupt receipts, cached B before reversal, and resumed A. Receipt refusals
must leave Cairn state and API calls unchanged. A native model response can
still succeed after a hook fails; the child process's refusal is checked
separately from that response.

The five original startup controls retain empty tools and plain-text provider
responses. An additional isolated conversation offers only Read, with permission
rules for two exact synthetic workspace files. The local provider emits each
Read once and requires its matching native `tool_result` before ending the turn.
The existing strace transport additionally captures reads, writes and thread
creation for this conversation. Payload dumps are restricted to stdin, stdout
and stderr; regular binary reads retain syscall metadata without their contents.
Selected stdio hex dumps must have complete byte counts and contiguous offsets.
The joined hook process's stdin must contain
the native session, Read input, tool-use ID and success/error event; stdout,
stderr and exit status come from that process. A successful assistant message
alone cannot qualify tool execution. Native hook or context errors fail the run.

For each native `Read` callback, the fixture seeds `<session>.inbox-recall.json`
with opaque UTF-8 and integer data containing Japanese, emoji, and
`900719925474099312345`, then runs the native Read turn with Go hooks under
`strace` and `invocation-trace`. It asserts that the captured Go hook PID,
argv, and stdio match the staged launcher/program, that all ledger bytes remain
unchanged, that session hints record the read filename or bumped `error_at`,
that the Go `invocation-trace` records `entry`, `parsed`, and `exit` phases
ending in `handle`, and that zero recall API calls occur. Before each native
process starts, `before-native-<name>.json` records the staged selection pin,
the `cairn.lifecycle-compatibility/2` receipt pin (verified against binary,
binding, and config digests without `snapshot_root`), built `lifecycle`/`stager`
image pins, native client path/SHA-256, `fixture_sha256`, and `read_paths`. (No
Python Source launcher replay or closure-member census is run.)

Refresh closes and joins the target process, then invokes native `--resume`
with the same conversation UUID, account and working directory, plus the exact
selected `--settings` file. The fixture checks the conversation UUID and prior
prompt history after both refresh and reversal. Its control process stays on
A. This establishes a process restart with conversation continuity for the
selected client version. In-process settings patches, filesystem watchers,
interactive trust and MCP reconnection remain outside this check. The Go image
is unchanged between selections; this is not a code-image upgrade or a full
watcher-unit drain and activation proof.

Select an executable and its expected SHA-256, and create an evidence directory
outside the checkout. For example, with those paths in task-specific variables:

```sh
mise run host:exec -- --timeout 10m --weight 1 -- \
  python3 scripts/test_hybrid_runtime_operations.py \
  --timeout 480 \
  --receipt "$CAIRN_R04_EVIDENCE/isolation.json" \
  --ro-bind "$CAIRN_R04_CLAUDE:/opt/r04-native/claude" \
  -- python3 -B scripts/check_r04_native_claude.py \
  --claude /opt/r04-native/claude \
  --sha256 "$CAIRN_R04_CLAUDE_SHA256" \
  --profile bound-agent-tools \
  --archive-stdout > "$CAIRN_R04_EVIDENCE/run.log" 2>&1
```

With `--archive-stdout`, the output includes a JSON line containing
`archive_base64`: a gzip tar archive of selected traces, protocol events,
settings readbacks, synthetic requests and observations. Decode it outside
Git, including on failure. A successful run includes `report.json` with the
fixture hash, client version/hash, executed program hashes, selections,
refusals, refresh transitions and `cleanup_passed`. The wrapper's separate
receipt binds the command and source checkout to its isolation self-checks.
Homes, tokens, databases and executable binaries are excluded from the archive.
The native executable must be frozen before use and read-only bound into the
wrapper; its hash is checked before and after execution. The archive retains
built-image pins, selected invocation traces and separate startup observations.
Bound `agent_tools` checking and Claude grant assertions stay in the Go lifecycle
unit suites (`internal/lifecycle/memoryhost/bound_tool_checked_test.go`,
`internal/lifecycle/memoryhook/claude_grants_test.go`, and
`internal/lifecycle/coordination/shared_unit_grants_test.go`) and
`scripts/test_lifecycle_generation_install.py`; a disabled manifest does not
establish an enabled native binding.
