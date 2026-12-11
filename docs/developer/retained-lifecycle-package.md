# Retained installed lifecycle packages

`cairn.lifecycle-retained-package/1` describes original installed Python `/2`
associations alongside an immutable generation of byte copies. It supports
installed profile paths, renamed adjacent entrypoints, an explicit coordination
facade/delegate, multiple complete closures, and one declared shared Codex
cohort. Original binding, profile, argv and evidence files remain byte-for-byte
inputs. The generation-local retained format remains supported separately.

The Go validation rules are shared by the bootstrap association reader and
the native retained hook reader in
[`retained_package.go`](../../internal/lifecycle/coordination/retained_package.go).
Active host generations use Go-only `cairn.lifecycle-compatibility/2` staging via
`stage` in
[`stage_lifecycle_compatibility.py`](../../scripts/stage_lifecycle_compatibility.py),
while that script retains legacy `stage-retained` and `inspect --legacy`
subcommands only for original pinned `/2` retained-package selections (the
Python `integrations/lifecycle/` runtime sources were retired in `2046de3a`).
These Go readers inspect historical selection data without executing Python
source or an interpreter. Passing them does not establish native refresh, runtime
adoption, reverse custody, authenticated drain, or permission to operate a host.

## Selection and publication (legacy package handling)

For original pinned `/2` retained-package inputs, the legacy `stage-retained`
subcommand accepts a plan with exactly `id`, `package`, and `material` (active
host generations use Go-only `stage` instead).
`id` is a canonical nonzero UUID. `material` maps every declared generation data
filename to an original source pin. A pin has exactly lowercase `path` and
`sha256`: a canonical absolute path and lowercase SHA-256 of its actual bytes.
Inputs retain the existing bounded regular-file, ownership, no-follow ancestry
and stable-read checks. No credential content is a package input.
The outer generation remains inside the bootstrap plan root. Explicit original
profile and source pins can be external, retaining credential-alias exclusion,
safe ancestry and complete closure checks. Generated package/data and original
binding parents remain private `0700`; authenticated original closure members,
their selected sidecar, closure-bound runtime entry/delegate sources, and
original `0600`/`0400` profiles admit owned `0700` or `0755` immediate parents.
This does
not widen the placement of the original binding, target images or state.

```sh
python3 -I -B scripts/stage_lifecycle_compatibility.py --stager "$STAGER" stage-retained --root "$GENERATIONS" < "$PLAN"
python3 -I -B scripts/stage_lifecycle_compatibility.py --stager "$STAGER" inspect --legacy --path "$MANIFEST" --sha256 "$MANIFEST_SHA256"
```

The selected package pin names the **outer generation `manifest.json`**, not
`retained-package.json`. The existing Go generation publisher authenticates
every generation member, including `retained-package.json`. Inner `files`
describes the data members and excludes this metadata member, avoiding a
self-hash. The producer validates the proposed data before publication, then
inspects the published generation. Publication and inspection do not activate
hooks or alter the original files. A publication error requires reconciliation
of the selected immutable destination before another attempt.

The generation contains precisely the 17 lifecycle source copies, `binding.json`,
`lifecycle-bundle.json`, `retained-argv.json`, the declared profile copies, the
declared evidence, and `retained-package.json`. Extra, missing, executable,
changed, mixed `/3`, or otherwise unsupported material refuses. Naming an extra
in `files` cannot make it admissible.

## Package fields

The metadata object has exactly the following fields. Map fields are nonempty
and bounded to 128 entries. Package, binding, sidecar and evidence metadata use
duplicate-reject JSON. Original profile bodies preserve the existing
duplicate-last policy; their complete raw bytes remain pinned and copied.

| Field | Meaning |
| --- | --- |
| `schema` | Exactly `cairn.lifecycle-retained-package/1`. |
| `host` | Nonempty lowercase ASCII letters, digits and hyphens. |
| `harness` | `codex`, `claude`, `opencode`, `agy`, or `hermes`. |
| `multiplicity` | Integer `1`, or `3` for Codex only; equal to the member count. |
| `primary` | One declared member whose original vector remains in `retained-argv.json`. |
| `binding` | Pin of the original `/2` association, with matching `binding.json` copy bytes. |
| `profiles` | Generation profile-copy name to original profile pin. Each binding profile has exactly one matching copy. |
| `closures` | Absolute installed root to complete bundle descriptor plus an explicit `manifest` pin, as below. |
| `members` | Member name to exactly `config`, `argv`, and `runtime`. |
| `evidence` | Allowed evidence filename to exactly `sha256` and `members`. |
| `files` | Every generation data filename to its byte digest. |

A member name matches `[a-z][a-z0-9-]{0,63}`. `config` is exactly one original
coordination profile descriptor from the binding. Every coordinator occurs
once. `argv` maps `memory` and `coordination` to their original literal string
vectors. For an explicitly absent memory descriptor (`{"absent":true}`), only
`coordination` occurs. `runtime` has the same role keys. An absent memory role
cannot be enabled. The binding's existing profile agreement, account, state,
selector and enabled-state checks still apply in their respective consumers.

Profiles may continue to name the original installed binding. Selecting the
generation's binding copy in their place is not a relocation rule. A separately
selected disabled unbound association remains unbound; package metadata does
not install a selector into its original profiles.

Each closure has exactly `schema`, `sha256`, `files`, and `manifest`. The first
three fields are the existing `cairn.lifecycle-bundle/1` descriptor: the complete
17-file name/digest map and its canonical map digest. `manifest` separately pins
the actual adjacent `lifecycle-bundle.json` bytes at that root. Its decoded
descriptor must equal those first three fields. A derived map digest is never
the sidecar's byte digest. Unknown, missing, changed or disagreeing sidecars
refuse; a fixture-generated sidecar does not attest to an installed original.
All declared closure files are independently read and checked, including
closures used only for preserved source custody. The original engine and
bridge descriptors must select their own complete declared roots and roles.

Each runtime role has exactly `entry`, `delegate`, and `closure`. `entry` pins
the actual installed script named by that role's argv. `closure` selects a
declared root. With `delegate: null`, the entry is adjacent to that root's
loader/sidecar and its bytes equal the declared `memory.py` or
`coordination.py` role. Its filename may be an alias such as `lifecycle.py`.
Equal script bytes at a different root do not establish the same import closure.

For the existing coordination `runpy` facade, `delegate` pins that root's exact
`coordination.py`, and the facade bytes must equal the supported literal
`run_path` template naming that exact absolute delegate. Other wrappers refuse;
there is no Python evaluation or inferred fallback. Facade paths containing a
quote, backslash or newline are outside this template's grammar.

Literal vectors retain their interpreter spelling and distinct `-I`, `-S`, and
`-B` flag order. Memory ends with `--config ORIGINAL_MEMORY`; coordination ends
with `hook --config ORIGINAL_COORDINATOR`. The original `retained-argv.json`
equals the primary member's vectors; another member selects its own declared
vectors through its original configuration and `argv-MEMBER.json`.

## Evidence is checked against associations

The only evidence names are `native-representation.json`, `provenance.json`,
and one `argv-MEMBER.json` per declared member. Global evidence declarations
contain the sorted complete member names; each argv declaration contains only
its own member name. Their byte digests must match the authenticated generation
data. There is no wildcard or ignored-extra rule.

Each argv record equals its member's association vectors. Native evidence
membership is the corresponding `host/member` list; provenance membership is
the member list. Provenance's native representation equals the preserved native
record. Its four original-rewrite flags must be false, and profile correspondence
must exactly cover the declared original-path/copy-name/digest associations.
Recognized native source pins and literal or derived vectors must agree with
the selected associations, including role and member variants. Agy's existing
event suffixes remain supported. Opaque historical evidence stays byte-pinned;
it does not select execution or resolve disagreements. Any disagreement refuses.

Hermes internal-engine evidence can describe the retained in-process provider.
This schema does not introduce a Hermes hook CLI, change provider selectors,
or add Hermes to the hook-settings stager. Watcher policy and issued installed
helper/context commands are separate contracts and are not rewritten here.

## Interim watcher and required Go adoption

The initial R07 hook/binding cutover conditionally retained the raw
Python presence watcher selector and bytes; `scripts/check_r07_captured_watcher.py`
and the Python watcher were subsequently retired in `2046de3a` in favor of the
Go watcher (`cairn-lifecycle coordination watch`, covered by Go unit and census
checks in `internal/lifecycle/coordination/watch_test.go` and
`shared_unit_census_retained_test.go`). Historically, that cutover boundary
required the captured watcher to pass against a complete target `/3` selection:
real disposable API/PostgreSQL authentication and clients, eight member profiles
in six cohorts, shared Codex member distinctions, and the same watcher-lock
inode. The terminal host was scripted; the owner invoked the selected Go `/3`
hook and the captured Python `/2` hook after reverse. There was no native/model
call. The captured 17-file closure used its byte-preserved selected sidecar; its
file-table digest remained distinct from the sidecar byte digest.

Historically, step A of that cutover stopped the watcher before either
exchange; the retired `scripts/check_r07_captured_watcher.py` fixture checked stopped
forward exchange and restart on `/3`, stopped reverse and restart on the
original selection, owner wake and settlement, and refusal to exchange while
the watcher holds the lock. A held-lock refusal cannot be converted into a
positive by weakening the fence or forcing the exchange. Any named watcher
contract failure stopped the check; a partial run could not qualify that boundary.

Go watcher adoption requires selecting the supported Go unit while preserving
byte-exact reverse, the same lock identity, and mixed-unit membership.

## Issued inbox commands and final-image coverage

Issued context and compact commands validate the selected configuration through
the same profile route as hooks. An explicitly unbound profile, including a
coordination-only selection, checks the disabled manifest and every unbound
profile pin. An opted-in profile keeps the full checked-binding validation.
Disabling a manifest cannot downgrade an opted-in sibling. State-directory,
context-path, binding, receipt, client, socket and credential-selector checks
remain in force.

The issued operations are context `ack`, `complete`, `respond`, `finish-reply`,
compact `read`, `inspect`, `settle`, `advance`, and the tool-cued `drain`.
`acknowledgement` is the context field that issues `ack`, rather than another
CLI spelling. Historically, retired Python fixture scripts (removed with the
Python runtime in `2046de3a`) exercised those tails through Go and Python `/3`
frontends. Current unit verification runs in Go under
`internal/lifecycle/coordination/compatibility_test.go`, covering checked Go
launcher selection, issued inbox argv, handoff preflight, compact advance, and
reminder/deadline handling across bound, unbound-with-memory, and
coordination-only profiles without claiming final-image roster adoption:

```sh
mise run test:unit -- ./internal/lifecycle/coordination -run '^TestCompatibility(LauncherAndIssuedArgv|IssuedArgvPrefersCheckedGoLauncher|HandoffAndInboxCommandPreflight|CompactAndAdvance|ReminderCueAndDeadline)' -count=1 -v
```

## Consumer adapters and validation scope

In a `cairn.unit-bootstrap/2` association, `package` optionally selects the outer
generation pin. As with existing bootstrap pins, its keys are uppercase `Path`
and `SHA256`. The association still includes the original `binding` and its
member-specific `argv` pin. `package` and a `/3` `receipt` are mutually exclusive.
Omitting `package` keeps the generation-local retained reader. The original
five binding/profile selector comparisons are unchanged.

The hook-settings producer selects the package using `legacy: true` and the
existing `coordination_index`. Its `retained_python` proof retains the six
existing fields and adds lowercase `package` and `member`. The native reader
authenticates the whole package, original binding/configuration, exact generation
member set and member proof before reading that member's vectors. A different
primary member cannot choose its commands.

The public finite Claude census authenticates an explicit package before its
member/profile reads. Only that package's pinned original profiles and exact
selected copies use duplicate-last source JSON and the existing controlled
`0600`/`0400` profile reader with safe `0755` parents. Metadata keeps its strict
private reader. Original profile identity and ancestry are checked again at
readback. The five client/socket/token/repository/harness comparisons and
state/account agreement still apply. A package can select different complete
role closures; hook rows must match its exact installed entry, delegate,
original profile and literal argv. Standalone launch lookup independently
checks the selected generation, package membership and member proof.

This does not widen the native observation boundary. Every selected original
profile, closure and entry stays inside the finite catalog root, and hook
selections still require `disposable-fixture`. External original inputs supported
by the explicit bootstrap/package helpers do not grant native census coverage.

Historically, retired Python producer and census scripts (removed in `2046de3a`)
exercised real Go publication alongside the Python producer and `strace`-captured
Python exec/exit frames over synthetic registrations and declared settings inputs.
Current Go unit coverage lives in `internal/lifecycle/coordination`:

- `compatibility_test.go`: checked Go `/2` compatibility staging, issued inbox
  argv, Go-only receipt selection (`TestGoOnlyReceiptSelectsItsCheckedGoLauncher`),
  and refusal of Python fields/retained vectors (`TestGoOnlyReceiptRefusesPythonFieldsAndRetainedVectors`).
- `retained_package_test.go`: bootstrap selector fields and `/2` retained-package
  validation (`TestRetainedPackageBootstrapSelectorFields`).
- `shared_unit_census_retained_test.go`: retained census session and watcher
  retained-row checks (`TestR06RetainedCensusSession`,
  `TestWatchCensusRetainedPythonRow`).

These Go unit checks remain data-contract and fixture evidence, not a native
client run, supported refresh, or host admission:

```sh
mise run test:unit -- ./internal/lifecycle/coordination -run '^Test(Compatibility|GoOnlyReceipt)' -count=1 -v
mise run test:unit -- ./internal/lifecycle/coordination -run '^TestRetainedPackage' -count=1 -v
mise run test:unit -- ./internal/lifecycle/coordination -run '^Test(R06RetainedCensusSession|WatchCensusRetainedPythonRow)' -count=1 -v
```

The optional test-only `CAIRN_RETAINED_PACKAGE_SOURCE_FIXTURE` selects a pinned
three-set JSON file (`base`, `hotfix`, `other`) of complete public code-copy
descriptors. It enables parity checks over captured source bytes without
executing those bytes or reading installed originals. The optional
`CAIRN_RETAINED_PACKAGE_SIDECAR_FIXTURE` selects raw sidecar-copy pins labelled
`base`, `hotfix`, `other`, and `canonical`. It preserves their bytes, and adds a
refusal case pairing the canonical sidecar with a different captured closure.
Without it, sidecars are explicitly generated fixtures. Fixture paths remain
synthetic; the selected data ledger preserves original path/hash correspondence.
These results remain local data-contract evidence, not application/native host
qualification.

## Legacy `/1` compatibility generations

A compatibility plan that supplies `sources`, `aliases` and `python` stages a
legacy `cairn.lifecycle-compatibility/1` generation with a Python source
snapshot. This repository no longer contains those Python lifecycle sources;
use this form only to re-stage a retained selection from its original pinned
package. New installations use the Go-only plan in
[stage lifecycle selections](../operator/lifecycle-staging.md#assemble-a-compatibility-installation-offline).
A `/1` plan has the Go-only fields except `receipt_schema`, plus:

| Field | Selection |
| --- | --- |
| `sources` | Every source basename in the closure declared by the selected `lifecycle_compatibility.py` material writer, each mapped to an independent `{path, sha256}` pin. The map must equal the writer's member set. |
| `aliases` | Public alias basename to `memory.py` or `coordination.py`; aliases cannot shadow canonical members. |
| `python` | Approved absolute interpreter path, external to receipt authentication. |

Source files are bounded at 2 MiB each. The assembler probes the selected shell
with controlled `ENV` and `BASH_ENV` sentinels; reading either startup file
refuses publication. The probe requires and records an isolated, no-site
interpreter profile. Python, its stdlib, the shell and the stager remain
external trust anchors. Retain them with every still-referenced selection;
recording a version or `sys.path` does not authenticate them.

Besides the binary and generation, a `/1` assembly publishes
`snapshots/H/*`, where `H` hashes the sorted name-to-digest map of the sources
and aliases, and `launch/S/inbox`, where `S` hashes each launcher's bytes.
Launchers are bounded at 64 KiB. The generation adds `retained-argv.json`.
Inspection verifies the snapshot members and binary against the receipt, reads
back each launcher's byte count, digest, parsed argv and verifier digest, and
compares the retained argv with the selection.

When the hook renderer receives a `/1` generation, rows that the Go-only
routing covers run a checked Go launcher derived from the retained 21-element
vector. Every other row keeps the generation's retained Python launcher and
reports `implementation: python`. Each row records the original launcher as
`retained_launcher`; keep it with the complete selection for reverse selection.
