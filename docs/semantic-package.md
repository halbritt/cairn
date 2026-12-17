# Offline Rust semantic package

`scripts/install-semantic.sh --stage-rust` stages an explicit offline package in
an owned disposable directory. It does not select a service command, edit
configuration or restart a service. The installer has no other mode: the
Python CPU worker is retired, and invoking it without `--stage-rust` exits 2.

Run package builds and focused tests inside the campaign's unchanged
`scripts/test_hybrid_runtime_operations.py` wrapper. Native acceptance uses the
dedicated minimal root described below. Each namespace must expose
only selected read-only inputs and tools, with private HOME/cache, no external
network, no production sockets and no host process view. The ordinary Go
`make check`, `make test` and `make test-integration` gates are separate.

## Build inputs

The caller supplies an installed Rust/C toolchain, an offline Cargo source and
all five model files and four native libraries. The build never downloads a
model or library. For example, inside the isolated wrapper (using a non-existent
placeholder output path):

```sh
make semantic-rust-build SEMANTIC_BUILD_DIR=/path/to/semantic-build
```

The output directory must not exist. The helper uses Cargo `--locked --offline
--release --bins --target x86_64-unknown-linux-gnu`, retains verbose per-unit
output, the release artifact profiles, binary hashes, Cargo.lock hash, local
source hashes, rustc output, target cfg and selected tool hashes. Set
`CAIRN_CARGO_DIRECTORY_SOURCE` to the already configured read-only directory
source to retain its complete file-hash inventory. This variable records inputs;
Cargo's source configuration must separately select that directory.

Build receipts distinguish observed compiler commands and source snapshots from
a complete linked-input attestation. Unknown linkage, CPU and native-dispatch
observations remain explicitly unobserved. Neither a Cargo artifact nor a
runtime source snapshot certifies every linked input. These dynamically linked
workers are not described as static executables.

## Staging

Create a fresh owned `0700` directory outside the checkout, selected build/model
inputs and installed Python semantic tree. Supply a JSON provenance object with
exactly these keys: `model_optimized.onnx`, `config.json`, `tokenizer.json`,
`special_tokens_map.json`, `tokenizer_config.json`, `ort`, `openblas`, `gfortran`
and `quadmath`. Each value contains a nonempty `source` description and the
selected file's `sha256`. Provenance records where bytes came from; the helper
independently checks their hashes. It does not infer trusted provenance from a
filename or version label.

```sh
mkdir -m 700 /path/to/semantic-stage
bash scripts/install-semantic.sh --stage-rust \
  --destination /path/to/semantic-stage --source-root /work \
  --build /path/to/semantic-build --model-dir /opt/model \
  --ort /opt/runtime/ort/libonnxruntime.so.1.29.0 \
  --openblas /opt/runtime/numpy.libs/libscipy_openblas64_-32a4b2a6.so \
  --gfortran /opt/runtime/numpy.libs/libgfortran-040039e1-0352e75f.so.5.0.0 \
  --quadmath /opt/runtime/numpy.libs/libquadmath-96973f99-934c22de.so.0.0.0 \
  --provenance /opt/inputs/provenance.json \
  --abi-prerequisites /opt/inputs/abi-prerequisites.json
```

ABI prerequisites are an array of absolute resolved `path` and `sha256` pairs.
They describe required host loader/system-library bytes, rather than claiming
the native runtime is self-contained. The local real-package fixture derives
its initial closure from ELF dependencies and separately records actual worker
mappings. It does not prove that list is the complete future dependency closure.
An omitted prerequisite list is null and named unobserved.

Staging refuses symlinked selected paths, mismatched source/build/binary/log
inputs, incomplete provenance, an untagged nonempty destination and the existing
Python semantic tree. The stage marker identifies only this disposable package
root. It grants no production activation authority.

The stage command reports a refusal on stderr and exits with a status that
callers such as the release installer use:

| Status | Meaning | Message prefix |
| --- | --- | --- |
| 1 | Any other refusal, such as a destination that is not an owned `0700` directory, a symlinked path or a failed qualification | `semantic package refused:` |
| 2 | Invalid arguments | argparse usage text |
| 3 | Integrity failure: a build receipt, source, binary, build log, provenance or ABI digest differs from its record, or a published immutable tree changed | `semantic package integrity check failed:` |
| 4 | Activation would change the embed identity of an existing index without `--allow-reindex` | `semantic package refused: refusing semantic cutover:` |

An uncaught qualification error, such as a worker exchange deadline, exits 1
with a Python traceback.

Three independent addresses avoid a circular hash:

- `payloads/<sha256>` contains binary, model, native runtime, source-identity
  data, build receipt and logs. Its address hashes the canonical payload record;
  `payload.json` contains that record and is excluded from its own file list.
- `launchers/<sha256>/{rank,stream,embed}` hashes the rendered launcher bytes,
  which contain the selected absolute payload path. A different installation
  root retains the payload address and changes the launcher address.
- `manifests/<sha256>/manifest.json` contains
  `cairn.semantic-worker-manifest/1`. Its address hashes its canonical content,
  excluding its own address. Later observations produce a new manifest path.
- `configs/<sha256>/semantic-rust-{rank,stream,embed}.json` contains immutable
  `RustWorkerConfig` objects bound to the staged payload.

Passing `--qualify` runs isolated Rule C qualification across the frozen
19 ranking cases, stream cache restore, 15 positive embedding cases, and typed
refusal cases inside the network-isolated disposable-HOME sandbox, then
publishes a new `manifests/<sha256>/manifest.json` with observed `derivations`
and `qualification.state = "qualified-rule-c"`. Each embedding case gets the
API's exchange limit: 25 seconds for a query and 10 minutes for a document, the
time the indexer allows one note. The two 65,536-byte documents are the
slowest cases: about a minute each on a 2021 desktop CPU and up to 100 seconds
on a 2.2 GHz AVX2 cloud VM such as a Google Cloud e2-standard-4.

Passing `--activate` writes owner-only `<destination>/active-embed.json` and
`<destination>/active-selection.json` after verifying that any existing semantic
index (`--protect-model-sha256`, `<destination>/active-selection.json`, or
`--check-api-socket`) matches the candidate `embed` `model_sha256` unless
`--allow-reindex` is supplied. Activation requires `--qualify` in the same
invocation; it refuses a manifest that has not been qualified.

At startup, `cairn serve` reads only `$CAIRN_HOME/semantic-rust/active-embed.json`
(by default under `~/.local/share/cairn`). Pass that directory as
`--destination` when the activation should take effect; an activation written to
another destination selects nothing. Serve loads the file when it is present
unless `--no-semantic-rust`, `--semantic-command`, `--semantic-stream-command`,
`--embedding-command` or `--semantic-rust-config` is given;
`--semantic-idle-timeout` does not disable it. Passing `--deactivate` with the
same destination removes `active-embed.json`; adding `--restore-previous`
restores the configuration that the last activation replaced, or removes the
file when that activation replaced nothing. Restart the API for either change
to take effect. Removing a serve flag alone does not disable an active selection;
see [configure and verify](persistent-semantic-retrieval.md#configure-and-verify).

Addresses use compact sorted-key JSON without a final newline. Stored
`payload.json` and `manifest.json` append a newline, so their whole-file hashes
differ from the generation addresses. The stage result's `sha256` is the
whole-manifest-file hash. A launcher-set address hashes the canonical mapping
from mode names to rendered launcher byte hashes.

Every generation is published by a same-parent rename. Generation files and
directories are read-only. Staging verifies an existing generation's exact
bytes, modes and tree; a discrepancy refuses without repairing it. This is an
owned-filesystem immutability convention, not protection against the owner or
root changing the filesystem. Staging creates no `current` symlink or mutable
selection. `--activate` is the only step that writes the mutable
`active-embed.json` and `active-selection.json` pair; otherwise select one exact
staged configuration explicitly with `cairn serve --semantic-rust-config`.

Updating a listed host library makes the old launcher refuse on its next start.
Re-stage the new bytes and select the new generation again, by activation or an
explicit configuration; the old immutable generation is retained rather than
repaired.

Each launcher takes zero arguments, checks the selected payload and ABI hashes,
refuses inherited loader overrides, then executes one fixed mode with an empty
environment plus explicit paths, HOME/cache locations, thread caps and
`ORT_DISABLE_TELEMETRY=1`. It requires the host's `/bin/sh`, `/usr/bin/env`,
`/usr/bin/find` and `/usr/bin/sha256sum`; it invokes no Python, compiler or
download client. The worker uses its existing pinned native loader and runtime
telemetry-disable facility. A launcher does not add a production network sandbox.

## Package fixtures and evidence

`make test-semantic-package` exercises actual filesystem publication and a small
C process fixture. That process is not the model. The tests cover stable reuse,
changed immutable bytes, missing/mismatched inputs, fixed argv/environment,
source/build binding, root relocation and preservation of the Python installer
boundary.

`scripts/check_semantic_offline_package.py` is a host orchestration entrypoint.
It enters the unchanged wrapper to build the native fixture and Go supervisor
driver. For a new package, further
sequential wrapper entries prepare the package and baseline observations. The
host extracts their archives as data with `tarfile`'s `filter='data'`. It then
starts one direct `bwrap` entry per acceptance case, outside those preparation
namespaces. The shared wrapper is unchanged; no nested namespace is attempted.
Model execution stays confined. The host transports data and observes the
confined process tree.

For an exact retained Rust package and its six captured route outputs:

```sh
python3 -I -B scripts/check_semantic_offline_package.py \
  --artifact-dir /absolute/new-artifact-directory \
  --retained-fixtures /absolute/retained/fixtures \
  --rank-request /absolute/retained/standalone/inputs/rank-request.json
```

The retained fixture directory contains `stage-result.json`, its unchanged
`stage` tree and `direct-{rank,stream,embed}.stdout` and
`go-{rank,stream,embed}.stdout`. Absolute launcher and payload paths remain
exactly those in the retained stage result. Workers, launchers and model/native
payloads are not rebuilt or re-rendered. The two test tools are built from the
current source inside the wrapper; `tools/build-binding.json` retains their
Go input hashes, compiler version, commands, binary hashes and ELF/build info.

With an existing offline directory source and the selected inputs above:

```sh
python3 -I -B scripts/check_semantic_offline_package.py \
  --artifact-dir /absolute/new-artifact-directory \
  --directory-source /absolute/offline-cargo-directory \
  --model-dir /absolute/model-files \
  --ort /absolute/libonnxruntime.so.1.29.0 \
  --openblas /absolute/libscipy_openblas64_-32a4b2a6.so \
  --gfortran /absolute/libgfortran-040039e1-0352e75f.so.5.0.0 \
  --quadmath /absolute/libquadmath-96973f99-934c22de.so.0.0.0 \
  --provenance /absolute/provenance.json \
  --rank-request /absolute/frozen-rank-request.json
```

`make test-semantic-package-real SEMANTIC_PACKAGE_ARGS='...'` invokes the same
entrypoint. The artifact directory must not exist. To reuse exact retained
builds, replace `--directory-source` with `--reuse-build`; `--reuse-tools` also
requires `--reuse-tool-binding`, containing the fixture source and binary
hashes. Source, binary and log bindings are checked inside the wrapper before
use. A different source refuses reuse. No replacement credentials or downloads
are part of this workflow.

Preparation builds a test-only Go driver using the production
`Command`, `StreamCommandWithIdleTimeout` and `EmbeddingCommand` supervisors,
plus a native fixture entry. New-package preparation also builds a public
`NativeFactory` observation probe and runs `scripts/test_semantic_package_real.py`
to retain its baseline observations. These helpers stay outside the installed
worker. Retained-fixture acceptance reuses the existing observations directly.

The probe's running-image digest belongs to the probe. The fixture derives each
worker's input manifest by replacing only that digest, then requires the
canonical manifest hash to match the actual worker protocol identity on both
direct and Go routes. It retains all other observed fields and named unknowns.
This explicit derivation is not represented as an observation made inside the
worker. Rank and stream share the rank binary identity; embedding has its own.

The native runtime binds individual package members at their retained absolute
paths, the exact retained host ABI objects and loader aliases, and the two native
test tools. Its shell launchers require `/bin/sh` and the individual native
`env`, `find` and `sha256sum` files at their fixed `/usr/bin` paths. No whole
`/usr`, `/usr/bin`, home, checkout or toolchain directory is mounted. `/tmp` and
the initially empty `/nonexistent` HOME/cache are separate private writable
tmpfs mounts; the remaining root is read-only. `--unshare-all` supplies private
process and network namespaces with a fresh `/proc`, no external interface or
route, no production processes and no production sockets.

Before starting any command, the native entry lists and hashes every ordinary
runtime file against the explicit selected file inventory. It rejects Python
and libpython names, development checkout markers, unexpected bytes, symlinks
and special files outside the private `/dev` and `/proc` mounts. It also probes
known Python/checkout/home paths for `ENOENT`, checks process roots and open
directory descriptors, and checks the namespace and socket/route tables.
A separate control binds the real host Python executable into this root: the
entry must refuse before starting a worker. Unit controls also cover libpython,
checkout markers and renamed/unlisted runtime bytes. PATH is not the absence
proof. The native entry then requires each of the six direct/Go replies to match
the exact retained JSON, including identities, integer scores and stream cache.
This is bounded evidence for this runtime boundary, not a repeated full corpus.

Three deliberately wrong copies replace existing system BLAS/Fortran/quadmath
objects only in the native runtime. Every successful worker must still map
the exact four selected native images and must not map a shadow object.
Missing/wrong library, missing/wrong asset and binary-digest cases refuse all
three launchers with exit 1 and empty stdout. These cases omit or overlay files
only in disposable runtime roots; the retained package files remain read-only
and unchanged. The existing preparation fixtures separately cover inherited
loader overrides and a disposable Go stream service retaining its selected
launcher inode, timestamp and hash across staging, idle release and forced
worker failure/respawn.

For actual loaded native bytes, the fixture correlates `/proc/PID/maps` with
the worker's sealed memfd descriptors and hashes those descriptors. It also
checks system-library file identities before hashing their mapped files.
`ldd`, ELF declarations and selected paths alone do not establish loaded bytes.
An outer observer scopes mapping samples to this entry's child tree. Syscall
traces cover the entire entry and its descendants, including failed `connect`
calls and telemetry store mutation. A separate disposable control root must
produce both detections; it shares no HOME/cache with subsequent worker roots.
Each successful native worker run checks its initially empty HOME/cache again
through the complete file inventory. Production home paths are absent, rather
than being represented as inspected contents of masked homes. Store names in
protocol output are not counted as filesystem writes. Raw outputs,
binary packages, manifests and private paths stay outside Git.

The initial manifest labels mode derivations and qualification unobserved.
Local observation creates a new manifest containing verified mode identities
and complete derivation inputs with their existing named unknown fields.
Local positives alone never set fleet qualification to complete. Release's
nonempty inventory must cover every managed active/restartable semantic host;
the acceptance matrix requires `6*N` positive runs for `N >= 1` supported CPU
classes, plus named negative cases and a live-staging/respawn fixture per class.
Unknown effective CPU/library classes and unreachable hosts remain gaps.
