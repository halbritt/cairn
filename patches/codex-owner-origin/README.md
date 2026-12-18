# Codex owner-input patch

This historical bundle documents the retired `next-turn-notices/1` protocol.
It supplies `codex.owner-input/1` for Cairn quiet notices on a local
Codex TUI served by the coordination launcher. The pinned upstream source is
`rust-v0.166.0`, commit `6ff1e1ca3b30fc8b914720681fcf5fe62e95f856`.

- `source.json` binds the upstream source, canonical patch, and build toolchain.
- `owner-origin.patch` contains the native implementation, focused tests, and
  generated protocol artifacts.
- `contract.json` records the proof frame and native hook contract.
- `runtime.json` records the selected validation build. Each reproduction emits
  its own artifact digest and deployment manifest; identical binary bytes across
  build directories are not promised.
- `build.py` verifies and applies the patch to an explicit clean source checkout,
then emits both required executables and a manifest outside the repository.

[Native owner input](../../docs/native-owner-origin.md) explains the launcher,
connection proof, input identity, and required Cairn lifecycle binding. Public
API and ordinary queue clients cannot establish owner origin. The launcher
requires an explicit manifest and host config before it creates a proof; omitting both
retains ordinary queue service with no organic-turn capability.

## Reproduce the selected source

Use a clean clone under the cache at the exact commit above. Do not use an
installed runtime checkout. Run from the Cairn repository:

```sh
python3 patches/codex-owner-origin/build.py \
  --source "$HOME/.cache/agent-native-sources/codex-owner-origin" \
  --output "$HOME/.cache/cairn-native-builds/codex-owner-origin"
```

The helper requires Rust 1.99.1 and a new output directory. It sets
`CARGO_TARGET_DIR` to the source checkout's `codex-rs/target`, applies the patch,
and uses Cargo's locked dependencies. The selected target is
`x86_64-unknown-linux-gnu`. Before compiling, it follows the pinned upstream
`.github/actions/setup-rusty-v8/action.yml` recipe: download the Codex-built V8
152.2.0 checksum manifest, verify it against the hash committed in the pinned
source, and verify the archive and generated binding against that manifest.
The build receipt retains this checksum chain. No dependency revision fallback
is used. GNU `strip --strip-debug` removes debug
information from the packaged copy; the source build retains it. The upstream tag names workspace packages
`0.0.0` in its lockfile while its workspace version is `0.166.0`; the patch
normalizes those workspace entries and adds dependency edges to existing locked
packages. External dependency versions stay unchanged.

The resulting `codex`, `codex-code-mode-host`, `manifest.json`, and `build.json`
stay outside Cairn. The helper is required by the runtime's default code mode;
an artifact containing only `codex` is insufficient for a complete workflow.
The capability probe binds the compiled artifact to the final patch digest
supplied at compilation. The helper refuses a dirty checkout, a different
upstream commit, a changed patch receipt, or an existing output directory.
It fingerprints tracked and untracked source inputs after applying the patch
and compares them after compilation and packaged probing. The build receipt
contains the full input manifest and its digest; source or patch drift prevents
manifest publication.
It leaves the applied source available for inspection. Remove that scratch
checkout after validation and review.

## Component checks

Run the focused upstream checks from the patched source's `codex-rs` directory.
The stack setting follows upstream's test recipe:

```sh
export RUST_MIN_STACK=8388608
cargo +1.99.1 test --locked -p codex-app-server-transport --lib owner_ingress
cargo +1.99.1 test --locked -p codex-app-server-client --lib owner_ingress
cargo +1.99.1 test --locked -p codex-tui --lib chatwidget::tests::composer_submission
cargo +1.99.1 test --locked -p codex-core --lib owner_input
cargo +1.99.1 test --locked -p codex-core --test all owner_input_hook_records_fresh_replay_and_unknown_before_model_work
cargo +1.99.1 test --locked -p codex-app-server --test all owner_input_identity_cannot_be_forged_by_api_or_queue_text
cargo +1.99.1 test --locked -p codex-cli --bin codex owner_origin_descriptor_parses_for_owned_server_and_remote_tui
cargo +1.99.1 test --locked -p codex-hooks generated_hook_schemas_match_fixtures
cargo +1.99.1 test --locked -p codex-app-server-protocol --lib schema_fixtures_tests
```

| Check | Result | Behavior exercised |
| --- | --- | --- |
| Inherited proof | 4 passed | Exact frame, descriptor closure, malformed descriptor, stalled and trickled deadlines |
| Unix handshakes | 1 passed | Owned connection and reconnect, ordinary client, forged proof, successful and rejected handshake trace redaction |
| Composer submission | 67 passed | Physical Enter versus automatic same-text replay, queued identity, rejected-input separation, reconnect, existing composer behavior |
| Core admission and signing | 7 passed | Joined input stamping, duplicate recovery, saturation, serialized metadata losing trust, signed field integrity, generation acknowledgement and descriptor closure |
| Real Core hook | 1 passed | Fresh, replayed, and unknown origin signed before model work, with verified session, turn, generation, and timestamp |
| Real API and queue | 1 passed | Forged public identity and same-text automatic queue dispatch both remain unknown |
| CLI parser | 1 passed | Descriptor argument reaches private app-server and remote TUI |
| Hook schema fixture | 1 passed | Generated hook schema matches the carried fixture |
| Protocol schema fixtures | 4 passed | Stable JSON/TypeScript and precomputed stable/experimental exports match their generators |

The stable and experimental native protocol exports and Python SDK models were
regenerated with their upstream generators. From Cairn, run:

```sh
python3 -B -m unittest discover -s patches/codex-owner-origin -p 'test_build.py'
make check
```

`patches/codex-owner-origin/test_build.py` checks the build helper's pinned V8
inputs. The launcher suite `scripts/test_codex_launcher.py` and the native
workflow fixture `scripts/check_codex_organic_native.py` were retired with the
Python lifecycle engine in 2046de3a. No in-tree test currently exercises
`scripts/launch-codex-coordination.py`, so its launcher lifecycle and the
complete owner-origin workflow through a staged Cairn lifecycle adapter are
unverified. The component checks above establish only their listed seams.
