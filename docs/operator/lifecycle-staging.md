# Stage lifecycle selections

The Linux `cairn-stage-lifecycle` tool copies independently pinned files into
private, immutable release directories. Its default binary-staging mode copies
one executable into an existing private release directory and prints its
`{path, sha256}` descriptor as JSON. This mode does not install a binding,
configure a hook, validate the `/3` lifecycle interface or execute the staged
program.

Build the tool from the selected source with
`go build -o cairn-stage-lifecycle ./cmd/cairn-stage-lifecycle`. Invoke it with
`--root ABSOLUTE_RELEASE_DIRECTORY --binary ABSOLUTE_EXECUTABLE --sha256 SHA256`,
using the expected lowercase SHA-256 from the accepted build selection.
The root must be an absolute UTF-8 path, already exist, have mode `0700`, and
belong to the invoking UID.
Use a persistent directory for an installed release; tests use disposable homes
inside the isolation wrapper.

Publication creates `ROOT/SHA256/cairn`, with directory mode `0700` and file mode
`0500`. The tool checks ownership and safe ancestors without following symlinks,
copies and hashes through the opened source descriptor, syncs the completed
artifact, and publishes without replacing an existing directory.
An existing selection is reused only after its mode, ownership, contents and
digest pass verification; tampered or incomplete selections refuse unchanged.
Other files in the release root, including retained legacy selections, stay put.

A failure prints a diagnostic and emits no success descriptor. Verification or
root-sync failure after publication identifies the path that already exists.
Retain that state for reconciliation rather than assuming no write occurred.
Staging alone does not authorize activation, live replacement or removal of a legacy runtime.
The compatibility assembler below joins this descriptor to the lifecycle
binding and receipt. Build its private lifecycle image from
**`./cmd/cairn-lifecycle`**. The ordinary `./cmd/cairn` image remains the
API/store CLI and has no public `cairn lifecycle` command. Configuration field
`cairn` continues to select that ordinary API CLI; the private image does not
replace it.

## Versioned configuration generations

`cairn-stage-lifecycle generation --root ABSOLUTE_RELEASE_DIRECTORY` reads a
plan from stdin and publishes `ROOT/selection-ID/manifest.json` with every
selected file in that private directory. Select a canonical nonzero UUID `ID`
before rendering versioned paths into configurations. The JSON plan contains
exactly `id` and `files`; each file has `name`, `path`, `sha256` and an optional
boolean `executable`. Use an independently selected lowercase SHA-256 for each
source file. Names are single UTF-8 basenames; `manifest.json` is reserved.
The input plan and generated manifest each have a 1 MiB limit.

Configuration and launch-argv files are copied byte for byte. This command
does not rewrite their contents, discover credentials or interpret a binding.
Render configurations and their paths before staging, and include any launch
argv that reverse selection needs as an installation member. Selectors remain
paths to existing credentials; credential contents are not installation inputs.
Files become mode `0400`, or `0500` when explicitly selected as executable;
generation directories use `0700`. Old generations and unrelated files remain
in place. Reusing an ID with different contents, modes or membership refuses
without replacing it.

The command prints only the generation manifest's `{path, sha256}` pin. Retain
that external pin. `cairn-stage-lifecycle inspect-generation --path MANIFEST
--sha256 SHA256` verifies it and every installed member before returning the
exact immutable file selections. To prepare reverse selection, inspect the
retained previous pin and use its original configurations and launch argv;
do not rewrite a `/2` binding into `/3` or point an old issued command at new
code. This readback is not a global active-config switch or proof that cached
hooks refreshed.

The install lock is an exclusive, nonblocking `flock` on the opened release-root
directory. Every generation publisher using this root shares that lock; a
conflicting installer refuses. It protects publication only. Legacy hooks,
claims and watchers do not acquire it, so it cannot establish quiescence.
The durable order is: copy and pin each member, seal its mode and sync it;
write and sync the manifest; sync the private generation directory; publish
with a no-replace rename; verify every published member; sync the release-root
directory and check its pathname identity. A failure can leave a published
generation: reconcile the intended ID rather than inferring no write from an
error, including a deferred-close error. A killed publisher may leave an unselected
`.stage-*` directory, which is retained for reconciliation, never selected or
automatically pruned. Exact published generations are verified before reuse.

Validation and activation run in the selected private lifecycle image. File
readback does not replace that consumer or validate an arbitrary binary on its
behalf. Supported refresh, drain and the full watcher unit remain required
before a live transition; see
[whole-unit cutover](#whole-unit-cutover-and-previous-generation-rollback).

## Hash-named component directories

`cairn-stage-lifecycle directory --root ROOT` reads exactly `identity` and
`files` from stdin. `identity` is a selected lowercase SHA-256 directory name;
the consumer defines what it hashes. The file descriptors have the generation
plan's shape. The result is `{path, identity}` for `ROOT/identity`, containing
only those files. There is no added manifest, so a compatibility alias named
`manifest.json` remains legal. The files are sealed as `0400` or `0500` and
the directory as `0700`. No-replace publication, root locking, durable syncing,
readback and exact reuse have the same rules as configuration generations.

`inspect-directory --root ROOT` reads the same plan with each member's path
pointing into `ROOT/identity`. It verifies exact membership, modes and bytes
without publishing or repairing anything. It does not infer an expected digest
from the installed bytes; the independent generation selection supplies it.

## Assemble a compatibility installation offline

Use the selected `scripts/stage_lifecycle_compatibility.py` and built stager
from an offline package containing the pinned inputs. The package needs no Git
checkout or Go toolchain for installation. Invoke the assembler through the
approved isolated interpreter:

```sh
/usr/bin/python3 -I -S -B /package/stage_lifecycle_compatibility.py \
  --stager /package/cairn-stage-lifecycle stage --root /private/release < plan.json
```

The assembler stages a Go-only generation
(`cairn.lifecycle-compatibility/2`). Every hook runs the receipt-pinned Go
image, so the generation has no Python source snapshot, interpreter anchor or
retained launcher. The plan has exactly these fields:

| Field | Selection |
| --- | --- |
| `id` | A canonical nonzero UUID chosen before rendering the new configuration paths. |
| `enabled` | The explicit Boolean for this immutable binding. Publishing either value performs no activation or hook switch. |
| `source_revision` | Source provenance text; it grants no authority. |
| `binary` | `{path, sha256}` for the independently selected `cmd/cairn-lifecycle` build. |
| `memory_config` | `{path, sha256}` for already-rendered memory configuration bytes, or exactly `{"absent": true}` for an explicitly coordination-only selection. |
| `coordination_configs` | Ordered list of one to eight already-rendered `{path, sha256}` selections. |
| `shell` | Approved absolute noninteractive shell path for the generated launchers. |
| `receipt_schema` | Optional. When present, exactly `"cairn.lifecycle-compatibility/2"`. |
| `profile_mode` | Optional `"bound"` (the default) or `"unbound"`. |

A plan that supplies `sources`, `aliases` and `python` instead stages a legacy
`/1` generation with a Python source snapshot. Use that form only to re-stage a
retained selection from its original pinned package; see
[legacy compatibility generations](../developer/retained-lifecycle-package.md#legacy-1-compatibility-generations).

In the default `bound` mode, every configuration must already name
`ROOT/generations/selection-ID/binding.json` in `inbox_recall_binding`. For an
ordinary installation, set `"profile_mode": "unbound"` and `"enabled": false`.
Every supplied memory and coordination profile must then already have no
truthy `inbox_recall_binding`. The assembler copies their exact bytes,
including opaque fields and whitespace; it never adds or removes a binding.
Disabling a bound generation does not turn it into an unbound staging input.

A coordination-only selection requires `profile_mode: "unbound"` and
`enabled: false`. Its binding and receipt retain exactly
`memory_config: {"absent": true}`. No memory profile, state directory, launcher
or hook is generated, and a memory-role invocation refuses. Missing, null,
false or mixed descriptors are not absence declarations. Forward and reverse
must preserve that absence as well as the exact coordination identity and
state. All coordination credentials, admissions, drain, lock, currentness and
fence checks remain required.

Hook rendering for a coordination-only selection adds coordination rows only,
including for Codex, and refuses a memory replacement list. Unrelated callbacks
remain. For OpenCode, select only the `coordination` plugin source; no memory
plugin or memory configuration is published.

Each input is an owned, singly linked regular file, without group/other write
permission or symlink ancestors. The plan and each configuration are bounded at
1 MiB. The assembler copies the selected configuration bytes; it does not
discover or edit a live profile. Credential selectors, collection/account
fields, custom state paths and unknown configuration fields stay intact. It
never opens the credential selected by `token_file`. Configuration parsing uses
duplicate-last JSON with opaque values; the stricter unique-key rule applies to
installation plans and receipts. The copied configuration bytes are not
reserialized.

The assembler publishes:

- `bin/B/cairn`, where `B` is the SHA-256 of the selected private executable;
- `generations/selection-ID/manifest.json` with the configuration copies, the
  `/3` binding (`binding.json`), the compatibility receipt (`receipt.json`) and
  the installation selection (`selection.json`).

The receipt has exactly six fields: `schema`, `source_revision`, `binary`,
`binding`, `memory_config` and `coordination_configs`. `selection.json` keeps
one checked Go launch vector per role and timeout label, and an empty
`launchers` map. Each vector names the private image, the role and the eight
receipt-selection flags: `--receipt`, `--receipt-sha256`, `--role`,
`--entrypoint`, `--config`, `--hook-timeout`, `--launch-root` and `--shell`.
Memory has distinct 13- and 150-second selections; each coordination profile
has distinct 2- and 15-second selections. The
[hook settings renderer](#stage-codex-claude-and-agy-hook-settings) publishes
the executable launchers for these vectors under `ROOT/launch`. Issued inbox
commands retain their own command deadlines. The emitted JSON records the
generation pin and receipt pin, an empty `launchers` map and
`activation: not-performed`.

Inspect with the independent manifest pin:

```sh
/usr/bin/python3 -I -S -B /package/stage_lifecycle_compatibility.py \
  --stager /package/cairn-stage-lifecycle inspect --path MANIFEST --sha256 SHA256
```

Inspection verifies the generation and its binary component. It checks that
the receipt has exactly the six fields, that no retained launcher exists, and
that every launch vector names this receipt and its selected configuration and
timeout. The original input package is no longer needed. `inspect --legacy`
instead verifies an explicitly selected old generation that has no
`selection.json` and returns its exact retained argv. It refuses compatibility
generations, which require full inspection. It provides no automatic fallback
and never converts a `/2` descriptor into `/3`.

### Durability and transition boundary

The assembler holds an exclusive nonblocking lock on `ROOT` across composition.
Each component publisher also locks its own namespace. These are installer
locks; hooks and watchers do not participate in them.

| Order | Durable selection |
| --- | --- |
| 1 | Capture independently pinned configuration bytes. |
| 2 | Copy, seal, sync, publish and verify the private binary. |
| 3 | Finalize binding and receipt bytes and record each launch vector. |
| 4 | Copy and sync configuration, binding, receipt and selection files; sync their generation, publish without replacement, verify and sync its root. |
| 5 | Verify the generation and its referenced binary before emitting the independent generation pin. |

A failure emits no successful selection. It can leave published, unselected
immutable components or a complete generation, so reconcile the original UUID
and pins. An exact retry verifies before reuse; differing bytes never replace
the old identity. SIGTERM is deferred during the child's exec handshake; once
ownership is established, interruption kills and joins the owned child.
SIGKILL can leave unselected `.prepare-*` or `.stage-*` files. Keep them for
reconciliation; there is no automatic pruning. Existing selections remain.

Publishing a generation does not publish an active host configuration, prove
that cached callbacks refreshed, or establish a drain barrier. An old enabled
launcher remains enabled when a new disabled generation is staged. Live
watcher, configuration-directory and shared-user cutover and reverse rollout
still require the supported drain, refresh and whole-unit verification in
[whole-unit cutover](#whole-unit-cutover-and-previous-generation-rollback).
Disposable process fixtures prove file selection and installed consumers, not
those live transitions.

Run the installed process checks inside `scripts/test_hybrid_runtime_operations.py`
so production homes, sockets, network and host processes remain isolated.

## Checked Agy account/project publication

Agy account `ACCOUNT_HOME/.gemini/config/hooks.json` and project
`WORKSPACE/.agents/hooks.json` are cumulative. Identical Cairn entries in both
files still dispatch twice. The explicit `agy-layer` Go operation checks both
scoped roots and publishes only the selected layer's `cairn-coordination`
group. Its roots come from `--account-home` and `--workspace`, with
`--layer account` or `--layer project`; it does not discover another account
through `HOME` or a tool through `PATH`.

Prepare the complete desired Cairn group using the settings renderer below.
The publication plan selects its prepared settings file by independent pin:

```json
{"schema":"cairn.agy-layer-install/1","settings":{"path":"/private/prepared-hooks.json","sha256":"PREPARED_SHA256"}}
```

The optional `replace_commands` array selects exact prior command strings to
replace in the selected group. Use the renderer's selected prior coordination
commands; an empty or omitted array grants no removal by name or keyword.
The prepared group must retain every unselected hook and its relative order.
An unrelated hook does not become removable because its text contains
`cairn`. The current outer settings supply all unrelated bytes and selectors;
unrelated keys in the prepared file cannot overwrite them.

Use the explicit bridge with the independently selected Go tool digest:

```sh
/usr/bin/python3 -I -S -B /package/stage_lifecycle_hooks.py publish-agy \
  --stager /package/cairn-stage-lifecycle --stager-sha256 "$STAGER_SHA256" \
  --account-home /accounts/selected --workspace /work/selected --layer account \
  < agy-publication.json
```

The bridge verifies the tool's bytes and executes a private copy of those
bytes. The Go command consumes the paired-layer check in the actual write
path. It refuses an existing Cairn dispatch in the other layer, including an
identical command. Unknown, malformed, unreadable, aliased or changed
observations refuse. It preserves unrelated current settings and existing
file modes, and does not remove or disable the other layer or chmod shared
paths. A repeated selection is a no-op. Errors and interruptions require
reconciliation of the observed settings; do not infer that no write occurred.

Rooted reads and final readback are not an atomic transaction with legacy
writers in the other root. A write after the last observation cannot be
excluded by this installer. Supported unit drain, refresh, reverse selection
and a separately authorized host transition remain required. This
operation neither grants runtime authority nor installs an Agy memory hook.
The reserved Cairn group is detected directly; command-text suspicion outside
that group cannot establish the identity of an opaque executable or shell
indirection. That semantic attribution remains unqualified.

The selected `hooks.json` rename is the commit. Before it, a refusal withdraws
only the publisher's unchanged staged file and recovery record and leaves the
old settings or absence. After it, an error or interruption retains the complete
new selection and exact recovery correspondence for forward reconciliation;
it does not restore an old backup over a committed activation. Foreign selected
inodes remain untouched. The explicit
[`recover-agy-layer` operation](../developer/agy-layer-recovery.md) validates the
selected record/pin, new inode and old backup (or prior absence), syncs the
parent and rechecks the same correspondence. It retains the record and backup.

A checked publisher makes its own recovery record durable before its final
paired-layer check. Another publisher's in-progress record blocks its rename;
retained completed records are distinguished by actual old/new file
correspondence. Unknown records refuse. This uses the existing record format,
not a new lock. Bounded concurrency and crash-interruption coverage lives in
`scripts/test_r06_agy_layers.py` and `scripts/test_r06_agy_layer_recovery.py`,
separate from native Agy refresh and whole-unit host cutover.
Legacy writers, power loss and opaque-command attribution remain explicit
limits. A host cutover must exclude legacy installer activity and keep the
final readback refusal for duplicate dispatch or unknown unit users.

The retained `/2` installer and rollback operation remain unchanged; they do
not gain this paired-layer guarantee. Default rendering below remains
staging-only and does not apply a live configuration.

## Stage Codex, Claude and Agy hook settings

The selected `scripts/stage_lifecycle_hooks.py` renders supported shell hook
rows from a verified compatibility installation. Package it together with
`stage_lifecycle_compatibility.py` and the built stager. It requires an explicit
plan on stdin and an existing owned `0700` output directory:

```sh
/usr/bin/python3 -I -S -B /package/stage_lifecycle_hooks.py \
  --stager /package/cairn-stage-lifecycle --root /private/hook-generations < hooks-plan.json
```

The plan has exactly these fields:

| Field | Selection |
| --- | --- |
| `id` | A canonical nonzero UUID for this settings generation. |
| `selection` | Independent `{path, sha256}` pin for the compatibility installation's generation manifest. |
| `harness` | `codex`, `claude`, `opencode` or `agy`; configurations for emitted rows must have this harness. |
| `account_home` | Explicit canonical account-home path; an explicit `config_home` in either selected configuration must match it. |
| `settings` | Independent `{path, sha256}` input pin for the complete settings object to render. Use an empty object for a new profile. |
| `coordination_index` | Zero-based index into the installation's ordered coordination configurations. |
| `replace_commands` | Exactly `memory` and `coordination`, each an array of the exact owned prior command strings to replace; use empty arrays for a fresh profile. Commands must be distinct across the two lists. |
| `legacy` | Optional Boolean. `true` selects a retained installed package instead of a compatibility generation; see [retained installed lifecycle packages](../developer/retained-lifecycle-package.md#consumer-adapters-and-validation-scope). |

The input settings can be a separately staged snapshot; the renderer does not
discover or open a conventional live account settings path. The selected home
records the intended account. Absent `config_home` fields retain the original
consumer's runtime account-admission behavior. Staging does not verify a live
client's environment, native trust or loaded settings.

Each supported row selects the installation's exact role, configuration and
timeout vector. For each vector the renderer publishes an immutable launcher
under the installation's launch root, in a directory named by the SHA-256 of
its bytes. The launcher executes the pinned private image with `memory`,
`memory-capture` or `coordination`, the eight receipt-selection flags, and
`-- "$@"`. Coordination rows pass `hook --config PATH` to that launcher. Every
row records its executable launcher as `checked_launcher`; in a Go-only
generation `retained_launcher` is empty. A row that would need a Python
caller, for example any bound OpenCode memory row, refuses with
`a Go-only generation cannot select the retained Python caller`. Codex memory
keeps its 12,000-byte `additionalContextLimit` on SessionStart and
UserPromptSubmit and its asynchronous Stop row.

Agy stages only its existing coordination `PreInvocation` and `Stop` hooks,
each with a 15-second timeout and an explicit `--event` argument. It uses the
`cairn-coordination` object, whose event values are lists of command hooks.
Only the selected previous command is replaced; unrelated entries, events and
settings remain. Duplicate matching commands or malformed event lists refuse.
All profiles in the receipt must be unbound, and the plan's previous memory
command list must be empty. The output records `ordinary memory hook` in
`unsupported_operations`; it does not install an Agy memory callback or add
bound recall support.

Within each touched event, one matching owned command is replaced in place.
Its group matcher, group metadata and unrelated hooks remain. If none matches,
a new group is appended. Multiple matches refuse, rather than deleting a
possibly distinct conditional hook. The exact newly selected command is also
recognized, so rendering already-rendered settings adds no duplicate hooks.
Naming a newly selected command or launcher in the other role's
previous-command list refuses.
Unknown events and other settings remain, including commands the operator did
not select for replacement. Supply the complete owned command lists; this
tool does not identify stale lifecycle hooks by basename or remove them for you.

The stager publishes `hook-settings.json`, `hook-selection.json` and the exact
original bytes as `previous-settings.json` in a new immutable generation. Its
output contains the generation pin and the current/previous settings pins.
The declared layout targets the selected account configuration directory:
`hooks.json` for Codex and Agy, and `settings.json` for Claude. The Agy layout
names its account-wide hooks file; it does not select a workspace
`.agents/hooks.json` file.
Read the generation back with `inspect-generation` and the independent pin
before selecting its files. The input settings file and earlier generations
remain unchanged. Interrupted publication uses the generation publisher's
same no-replace, synchronization and reconciliation rules. For bounded
diagnostic tracing on a staged `selection-*` generation, create the external
state-adjacent directory `mkdir -m 0700 <state_dir>.invocation-trace`; do not
create `invocation-trace/` inside the immutable generation directory.

Both the selection metadata and CLI result state `native_trust`, `refresh` and
`activation` as `not-performed`. This command does not invoke Codex's trust
operation, apply settings, interrupt a native turn, refresh a cached callback,
or switch a watcher. Those require the supported native operation and a
separately authorized host transition. Reversing a file selection alone
does not prove that a running client returned to its previous configuration.

For Agy, use [checked account/project publication](#checked-agy-accountproject-publication)
so the publisher checks both cumulative hook layers. For a Claude, Codex or
OpenCode JSON settings target, use `publish-settings` to merge the staged
Cairn hooks with the current settings:

```sh
/usr/bin/python3 -I -S -B /package/stage_lifecycle_hooks.py publish-settings \
  --stager /package/cairn-stage-lifecycle --stager-sha256 STAGER_SHA256 \
  --target /account/settings.json < publish-plan.json
```

`publish-plan.json` supplies `schema: "cairn.hook-settings-publish/1"`, the
staged hook `selection` (`{path, sha256}`), and `replace_commands`
(`{"memory": [...], "coordination": [...]}`). OpenCode targets additionally pass
`--role memory` (`cairn-lifecycle.json`) or `--role coordination`
(`cairn-coordination.json`) with empty `replace_commands`. At publication time,
`settings-publish` snapshots the current live target, merges only the staged
Cairn rows onto those current bytes (preserving intervening edits to foreign
hooks and non-hook fields), and commits via `RENAME_EXCHANGE` after rechecking
that the target did not change mid-write. `reverse-settings` (`--stager PATH
--stager-sha256 HEX --record PATH --record-sha256 HEX`, wrapping
`cairn-stage-lifecycle settings-reverse --record PATH --record-sha256 HEX`)
restores the exchanged preimage and refuses if the target drifted after
publication.

### Staged OpenCode adapters

This section describes the deprecated OpenCode V1 hook interface. Current V2
native tool checks use the [standalone tool fixture](../opencode-tools.md#verify).

OpenCode plugins run each callback's exact argv from the `commands` field of
their configuration. With every selected profile unbound, start and prompt
recall use the receipt-checked ordinary Go consumer in `agent_tools` and
provider-selected ambient mode, including the default mode. Tool observations
use the same consumer. Unbound PreCompact and SessionEnd capture use checked
Go `memory-capture` with a 150-second timeout. Coordination callbacks use the
checked Go hook entry. A Go-only generation cannot stage a bound OpenCode
memory row. Shell transport uses the same literal argv through the selected
row's shell-quoted `hook.command`; shell is not a harness.

An OpenCode hook plan uses the fields above with these differences:

| Field | OpenCode selection |
| --- | --- |
| `settings` | Independent pin for the existing `cairn-lifecycle.json` object, or a separately staged empty object. |
| `coordination_settings` | Independent pin for the existing `cairn-coordination.json` object, or a separately staged empty object. |
| `plugins` | Paired selections require `memory` and `coordination`; coordination-only selections require only `coordination`. Each is an independent `{path, sha256}` source pin. Use controlled files in the selected installer package. |
| `replace_commands` | Exactly `{"memory": [], "coordination": []}`; plugin configurations do not contain shell hook groups. |

For example, the additions to an otherwise complete hook plan are:

```json
{
  "harness": "opencode",
  "coordination_settings": {"path": "/selected/coordination.json", "sha256": "SELECTED_SHA256"},
  "plugins": {
    "memory": {"path": "/selected/lifecycle.ts", "sha256": "SELECTED_SHA256"},
    "coordination": {"path": "/selected/coordination.ts", "sha256": "SELECTED_SHA256"}
  },
  "replace_commands": {"memory": [], "coordination": []}
}
```

The immutable output contains both plugin sources and configurations, their
exact prior configuration bytes, and `hook-selection.json`. The result's
`files` pins and `layout` map identify `cairn-lifecycle.json`,
`cairn-coordination.json`, `plugins/cairn-lifecycle.ts` and
`plugins/cairn-coordination.ts` relative to the selected account. The generation
is flat; `layout` describes a later authorized installation. It does not copy
files into that account. Configuration fields unrelated to `commands` remain,
except that a role whose rows all run Go loses its `python` and `script`
fields. A missing or malformed command for a callback refuses that callback;
the plugins have no interpreter or script fallback.

Every row records its `implementation` and `reason`. A Go-only generation
routes rows as follows:

| Cell | Route |
| --- | --- |
| Unbound SessionStart/UserPromptSubmit memory recall | Receipt-checked ordinary Go `memory` with H=13, including the configured provider pipeline. All selected profiles must be unbound. |
| Unbound Claude or OpenCode PostToolUse/PostToolUseFailure | Receipt-checked ordinary Go tool observation with H=13; it preserves tool hints without starting recall or a selector. |
| Unbound OpenCode `agent_tools` PreToolUse | Receipt-checked ordinary Go tool observation with H=13. Ambient and provider-selected OpenCode configurations install no PreToolUse row. |
| Unbound Codex PreCompact/Stop and Claude/OpenCode PreCompact/SessionEnd | Receipt-checked Go `memory-capture` with H=150. The receipt role stays `memory`, and Codex Stop stays asynchronous. |
| Bound Codex/Claude `agent_tools` SessionStart/UserPromptSubmit | Receipt-checked bound Go `memory` recall with H=13 and the actual shared activation decision. |
| Bound Claude `agent_tools` PostToolUse/PostToolUseFailure | Receipt-checked bound Go `memory` tool observation with H=13, without recall, capture or provider calls. |
| Bound Codex PreCompact/Stop and bound Claude PreCompact/SessionEnd | Receipt-checked bound Go capture with H=150, including the configured provider and selected-record writer. |
| Coordination hooks for all supported harnesses | Receipt-checked Go `/3` hook entry. Issued inbox commands (completion, acknowledgement, response, finish-reply, drain and compact read/settle/advance) name the checked Go coordination launcher for the same selection. A present launcher with other bytes or mode refuses instead of falling back. |
| Agy coordination PreInvocation/Stop | Checked Go `/3` hook with the selected event flag; all profiles in the receipt unbound. |
| Other memory rows, including bound ambient or default recall, bound Claude tool rows outside `agent_tools`, every bound OpenCode memory row, and an unbound memory profile selected with a bound coordination profile | Refused: a Go-only generation has no retained Python caller. |
| Agy ordinary memory hook | Not installed; this tool adds none. |

The [checked memory host](../../internal/lifecycle/memoryhost/bound.go) admits
only the two Claude `agent_tools` tool rows at H=13 before using the existing
activation, body and post-body check.

The selected OpenCode plugin emits PostToolUse for its existing read/edit/write
after-tool callback, and PostToolUseFailure for tool error updates. It has no
before-tool callback. The PreToolUse command is available in the eligible staged
configuration and shell row; this does not add a native plugin callback. Bound
and provider-selected configurations gain no PreToolUse row.

Bound Go rows use the actual Go argv, derived launcher and original 13- or
150-second deadline; staged event data supplies no substitute deadline or
activation decision. Capture keeps its exclusion from inbox activation before
binding-data access. That false activation decision still reaches the capture
body and does not turn a bound generation into an unbound one.

Every selected command keeps the runtime receipt checks. This output performs
no native-client trust operation, activation, cached-client refresh or
production apply.

### Bound `/2` wake cutover constraint

The direct Go entry refuses a bound `/2` wake with exit 2
(`NATIVE_PROMPT_REFUSED`) during activation, before a session lock or inbox
claim. A session reached only by those wakes receives no wake deliveries until
its selection is repinned to `/3` and it uses the receipt-checked `/3` entry.
Ordinary turn boundaries such as Stop and SessionStart continue to deliver.
Keep this distinction during host cutover and readback; staged
row generation does not repin or change a live session.

## Whole-unit cutover and previous-generation rollback

Host lifecycle rollout operates on complete cohorts (`go-rollout-<revision>`),
publishing `cairn.lifecycle-compatibility/2` generations and checked Go hook
launchers across every member sharing a binding or watcher directory:

1. Build and stage immutable `cairn-lifecycle`, `cairn-stage-lifecycle`, and
   `cairn-codex-launch` images alongside per-cohort compatibility generations
   and `watcher-bindings` copies without mutating live settings.
2. Atomically switch helper pointers only after staging verifies `bin`,
   `memory_config`, and `coordination_configs` hashes across all cohorts,
   preserving prior content-addressed executables and prior `go-rollout-*`
   directories in place for resident sessions.
3. Publish Claude, Codex and OpenCode settings with `stage_lifecycle_hooks.py publish-settings`.
   For each file it changes, retain `exchange.recovery.path` and
   `exchange.recovery.sha256` from the JSON result printed on stdout; they are
   the `--record` and `--record-sha256` values for `reverse-settings`. Publish
   Agy settings with `publish-agy`. When it changes a layer, retain the
   `recovery` record (`path`, `sha256`). If publication is interrupted,
   [`recover-agy-layer`](../developer/agy-layer-recovery.md) checks which
   settings are active. An interruption before the commit rename leaves the
   previous settings (or their absence) in effect. After the rename, recovery
   syncs the directory and preserves the new settings. Once you have verified
   the intended selection for each member, trust the
   updated Codex hooks through `codex app-server`, and restart
   `cairn-presence.service` against the new `watcher-bindings` directory.
4. Distinguish fresh sessions from already-resident processes: clients that
   snapshot hooks at startup (Codex, Claude Code) continue running their
   preserved prior generation until restart or resume, while per-invocation
   hook readers (Agy) refresh on the next turn.
5. Roll back each published settings file with `stage_lifecycle_hooks.py
   reverse-settings --stager PATH --stager-sha256 HEX --record PATH
   --record-sha256 HEX`, using its retained `exchange.recovery` values. It
   restores that file's exact previous bytes and refuses if the file changed
   after publication. `reverse-settings` does not apply to Agy layers: publish
   the previous generation's Agy selection with `publish-agy`, naming the
   current Cairn commands in `replace_commands`. `recover-agy-layer` never
   restores the old backup over a committed selection. Then re-trust the
   previous Codex hook selection, restore helper pointers, and restart
   `cairn-presence.service` against the previous `watcher-bindings` directory.
   No offline Python restoration closure is maintained.

### Disposable native OpenCode check

The historical R04 lifecycle verification targets the V1 hook interface.
`scripts/check_r04_native_opencode.py` extends those checks to an explicit,
independently pinned OpenCode executable. Run it inside
`scripts/test_hybrid_runtime_operations.py`, binding only that selected executable
as a read-only asset. For example, replace the two pin placeholders with the
selected client path and digest:

```sh
python3 scripts/test_hybrid_runtime_operations.py --timeout 420 \
  --receipt /selected-artifacts/native-isolation.json \
  --ro-bind /selected-assets/opencode:/opt/r04-native/opencode -- \
  python3 -B scripts/check_r04_native_opencode.py \
  --opencode /opt/r04-native/opencode --sha256 SELECTED_SHA256 --archive-stdout
```

The check builds the private lifecycle image and stager, assembles two real
Go-only compatibility generations with their hook settings, and loads the
staged plugins in disposable native clients.
It uses a scripted loopback model endpoint and a synthetic Cairn API. No account
credentials, live server discovery, real provider, or production settings enter
the fixture. `--archive-stdout` emits a gzip tar archive in a JSON
`archive_base64` field for retaining selected synthetic logs and pins outside the
read-only checkout; it excludes native homes, databases, tokens and binaries.
The fixture seals its configuration directories between publications. Its local
plugins use only type imports and Node builtins, so the client's native
unwritable-directory check skips dependency installation without a network
exception or replacement package. Retained capture uses a local selector that
chooses no writes; the real capture handler still runs.

The selected executable's own `/doc` must expose the directory-qualified
`instance.dispose` operation. The check records that schema rather than assuming
the current website describes an older or custom client. Refresh applies to the
whole directory instance, including its sibling conversations. Another loaded
directory is the control; this is not a single-conversation refresh claim.

The sequence checks an existing cached A selection after B publication, a fresh
B client, refresh to B, and reverse publication plus refresh to retained A. It
correlates each launcher with its exact image argv in the same kernel-observed
process, including the runtime receipt and original launch frame. Missing and
changed receipt pins must refuse before Cairn API or state effects. Ordinary
native model handling is a separate effect domain. This disposable check does
not establish a live-client trust grant, the complete watcher-unit barrier, other
harness coverage, or a supported host transition.
