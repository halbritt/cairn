# Testing

Run Cairn's validation locally. Database tests use disposable PostgreSQL clusters;
never set a test DSN to an operational database. The [Makefile](../../Makefile)
and test scripts define the checks that run for this checkout, and [mise.toml](../../mise.toml)
exposes them through the shared `host:exec` runner (`mise tasks ls`, `mise run check`,
`mise run test:unit -- <target>`, `mise run test:integration -- [fixture_stem ...]`).

The [GitHub CI workflow](../../.github/workflows/ci.yml) checks pushes and pull
requests. The [release workflow](../../.github/workflows/release.yml) builds
and publishes tagged release assets. Run the applicable local checks below
before landing changes.

## Choose the required checks

| Change | Checks |
| --- | --- |
| Any Go change | `make check` and relevant package tests |
| Store or database behavior | `make test-integration` and `make check` |
| Backup, restore, or lifecycle recovery | `make test-lifecycle` plus affected integration tests |
| Lifecycle hooks, coordination, or staging | `go test -race ./internal/lifecycle/... ./cmd/cairn-lifecycle ./cmd/cairn-stage-lifecycle` plus `make test-python` |
| Isolated sandboxed checks | `make test-isolated` (`scripts/test_hybrid_runtime_operations.py`) |
| OpenCode adapter | Node checks and affected integration fixtures |
| Release installer (`install.sh`) | `mise run test:installer` (`sh scripts/test-release-installer.sh`) and `shellcheck install.sh` |
| Release archives (`scripts/build-release.sh`) | `python3 -B -m unittest scripts/test_build_release.py` and `shellcheck scripts/build-release.sh` |
| Documentation | `python3 scripts/verify_docs.py` plus manual source/example review |
| Cairn skill | `python3 -B scripts/check_skill_text.py` (part of `make check`) |

`make check` runs Go vet, generated API contract comparison, Go formatting checks,
pinned design-source validation, `python3 -B scripts/verify_docs.py` (all
four documentation tiers), and `python3 -B scripts/check_skill_text.py`. It
does not run the Go or Python test suites.

### Cairn skill text

`skills/cairn` is the source of the Cairn skill for every harness and install
route, including Windows, where only the memory tools exist. Copy the folder
unchanged; do not edit a copy. `skills/cairn-coordinator` is checked with the
same neutrality, tool-name, link and reachability rules, with messaging tools
expected directly.
`check_skill_text.py` fails when:

- the front matter holds anything but one `name: cairn` and one
  double-quoted, single-line `description`;
- the Markdown names a harness, a tool-name prefix, a machine path, an address
  or another skill, or a tool Cairn does not serve;
- an inline, reference-style or angle-bracket link goes to anything but an
  https URL or a file and heading inside the folder, a reference label has no
  definition, or a definition is never used;
- a file is not reachable through links from `SKILL.md`;
- a messaging tool, a messaging command such as `cairn inbox`, or a link to a
  reference that needs them comes before the text says it needs the messaging
  tools. The guard is an explicit prose phrase such as "needs Cairn's
  messaging tools", earlier in the same section; code blocks do not count. A
  reference file with the guard in its introduction is guarded as a whole.

The check catches drift and broken references with simple rules. It does not
parse Markdown or YAML fully.

`make test` runs Go first, then runs the Python unittest files six at a
time. To run just the Python suite, use `make test-python`. For a serial
run, set `PYTHON_TEST_JOBS=1` on either command. Each file runs in its
own interpreter and prints its result and elapsed time.

### Lifecycle and memory process fixtures

Go package tests under `internal/lifecycle/{admission,binding,coordination,install,journal,memoryclient,memoryhook,memoryhost,native,transcript,wake}`
and `cmd/{cairn-lifecycle,cairn-stage-lifecycle}` verify hook admission,
receipt-checked execution, memory recall/capture, journal settlement, wake
transports, and crash/interruption boundaries against local Unix-socket and
file fixtures without invoking real model providers.
See the [capability map](../reference/lifecycle-slices.md#checked-memory-callers-and-selectors)
for the supported caller boundary.

### Optional read-only service check

`TestSelectedUnitFenceHostReadOnly` requires both
`CAIRN_SELECTED_FENCE_LIVE_READONLY=1` and `CAIRN_SELECTED_FENCE_HOST` set to
the exact hostname of the intended system. Set `CAIRN_SELECTED_FENCE_UNITS`
to a space-separated list of installed, inactive services to inspect.
The ordinary suite uses fixtures.

## Focused client checks

Run `mise run test:connect` from a clean Git checkout. It builds a stamped
and an unstamped CLI, starts a disposable practice store, and drives the
installed MCP command through synthetic Codex and Claude configurations.
It checks preview, repeat apply, evidence, refusal and undo. A scripted
pass does not qualify a live client.

On a host approved for native client tests, `mise run test:agy-stop`
runs the installed Agy CLI against a loopback provider in a disposable
profile. It checks that the decoder rejects a malformed Stop reply
before exercising replies from the Go hook. This is a separate native
probe and requires `agy` on PATH.

## Run database integration tests

```sh
make test-integration
```

The target runs `scripts/test-postgres.sh`, places the active disposable run
root (PGDATA, builds, artifacts, and per-job logs) under `CAIRN_TEST_TMPDIR`,
`$XDG_CACHE_HOME/cairn/test-runs`, or `$HOME/.cache/cairn/test-runs`, starts a
private PostgreSQL cluster from a cached PGDATA copy using a private short
socket path when required, migrates one `cairn_template` database, batches
DB-free Go packages under `-race`, and runs isolated DB-consuming Go packages
and Python fixtures on cloned databases bounded by `CAIRN_TEST_JOBS` (set
`CAIRN_PGDATA_CACHE=0` to disable PGDATA caching). The script stops background
jobs and the cluster on exit, removes its private socket root, and retains the
run root and per-job logs on failure. See [disposable fixtures](../disposable-fixtures.md)
for the fixture contract.

For one Go package and test regex, reuse that same disposable cluster runner:

```sh
mise run test:store -- ./core '^TestSessionQuiescence'
```

This focused command does not replace the full integration check for store changes.

To work on a particular Python integration fixture:

```sh
CAIRN_TEST_ONLY='check_inbox_resume_disposable' make test-integration
```

The selector matches script stems without `.py`, with space-separated shell
globs permitted. This focused mode skips the Go package suites and does not
replace the full required integration run.

`go test ./...` and `make test` skip database coverage unless
`CAIRN_TEST_DATABASE_URL` is supplied. Prefer the integration target, which
creates and cleans up its own database.

### Run a command against an empty cluster

For a PostgreSQL probe that needs no Cairn schema, `test:postgres`
starts a private cluster, runs one command, then stops the cluster.
Pass its socket explicitly. The wrapper supplies `CAIRN_TASK_EVAL_PG`
and `CAIRN_TASK_EVAL_PG_BIN` to the command and leaves ordinary client
connection defaults alone.

```sh
mise run test:postgres -- sh -c '"$CAIRN_TASK_EVAL_PG_BIN/psql" -X -h "$CAIRN_TASK_EVAL_PG" -d postgres -c "SELECT 1"'
```

### Keep CLI and fixture defaults isolated

The integration runner passes both `CAIRN_TEST_DATABASE_URL` and
`CAIRN_DATABASE_URL` with the same disposable DSN to each Go package. The first
selects integration-test stores; the second selects ordinary CLI store access.
Setting only the test variable is insufficient for standalone CLI subprocesses.

`cmd/cairn/testmain_test.go` creates a private `CAIRN_HOME` before CLI tests run,
so default sockets and tokens cannot resolve to the installed profile. It
replaces an inherited `CAIRN_DATABASE_URL` with the test DSN, or a private absent
socket when no test DSN exists. This guard is part of the test binary; it does
not protect a separately built CLI. For a manual database probe, explicitly set
both DSNs to a database you created for that probe and use a private
`CAIRN_HOME`. Do not rely on inherited credentials or the local-store default.

Python fixtures using `DisposableHost` receive the same pair of DSNs and a
private home. `ProvidedDatabase` checks DSN equality, not whether a database is
actually disposable; the caller must provision it. See the
[fixture interfaces](../disposable-fixtures.md) before adding a subprocess.

### Event admission coverage

Event admission changes require the full store checks above. The relevant
integration suites cover these boundaries:

| Boundary | Source tests |
| --- | --- |
| Scoped pressure, fanout snapshots, policy revisions | `core/event_admission_test.go` |
| Atomic admission, concurrent capacity, validated replies | `core/event_admission_enforcement_test.go` |
| Closure lifetime, visibility, reconciliation and restore generations | `core/agent_closure_reservations_test.go`, `core/agent_closure_adversarial_test.go` |
| Durable rate balances, owner identity, refill and rollback | `core/event_admission_rates_test.go` |
| Scheduler, stopped notices, quiet-notice and pool transfers | `core/event_admission_alternate_test.go`, `core/event_admission_transfers_test.go` |
| Disabled/re-enabled policy and migration barriers | `core/event_admission_disable_test.go`, `core/event_admission_migration_test.go` |
| HTTP/CLI refusal details and committed scheduler progress after diagnostic failure | `localapi/event_admission_transport_test.go`, `cmd/cairn/event_admission_transport_test.go`, `cmd/cairn/schedule_serve_admission_test.go` |

Use `nativeFixture` in `core/native_fixture_test.go` for existing-session store
scenarios. It centralizes registration, publication, native claim, operator
access and explicit time/state changes; scenario assertions remain in their
tests. It simulates store state and does not establish live harness delivery.
These suites test bounded contracts, not production throughput or better agent
outcomes. Check the [rollout guide](../operator/event-admission-rollout.md) for
upgrade requirements distinct from passing tests.

## Run unit and adapter checks

```sh
make test
```

This runs Go tests and Python unit discovery.
Node-based checks require Node.js 24 or newer. Python checks involving native
Codex queue connections need `websocket-client`. Model-report checks need
`tiktoken==0.12.0`; an isolated invocation is:

```sh
uv run --with tiktoken==0.12.0 python -m unittest discover -s scripts -p 'test_*model*.py'
```

For the OpenCode adapter:

```sh
node scripts/check_opencode_recent_files.mjs
```

The [OpenCode 2 lifecycle plugin](../opencode-lifecycle.md) runs in the real
OpenCode 2 binary through `scripts/test_opencode_plugin.py`, which is part of
the Python suite. It needs an OpenCode 2 executable on `PATH` (or
`CAIRN_OPENCODE_TEST_BINARY`), a Zod 4 package (`CAIRN_OPENCODE_ZOD_DIR`) and
`bwrap`, like the other OpenCode 2 tests.

For staged hooks in a disposable native Claude client, use the
[native Claude hook fixture](native-claude-hook-fixture.md). It checks cached
selections, receipt refusals and same-conversation resume through the existing
hybrid-runtime isolation wrapper.

For staged hooks and native trust in a disposable Codex app-server, use the
[native Codex hook fixture](native-codex-hook-fixture.md). It checks cached
selections, receipt refusals and archive/unarchive/resume with the same thread
UUID and history, while control threads keep their original selections.

For receipt-checked coordination in a disposable native Agy CLI, use the
[native Agy hook fixture](native-agy-hook-fixture.md). It checks project-layer
PreInvocation/Stop selection, same-conversation continuity, receipt refusals
and reversal with raw kernel evidence.

For [background capture](../claude-lifecycle.md#background-capture) in the real
clients, run `scripts/check_capture_background_native.py` through the
integration runner with `CAIRN_CLAUDE_BINARY`, `CAIRN_CODEX_BINARY` or both:

```sh
CAIRN_TEST_ONLY=check_capture_background_native \
  CAIRN_CLAUDE_BINARY="$(command -v claude)" CAIRN_CODEX_BINARY="$(command -v codex)" \
  make test-integration
```

It stages a bound generation, renders its hooks into a disposable account and
runs both interactive clients in a pseudo-terminal against loopback model
stand-ins and a stand-in selector. The fixture uses no real account or
credential. It submits one Claude turn and three Codex turns, then checks
Claude’s `/exit`, Codex’s `/quit` and a double Ctrl-C in each client. Each
run must store one note covering all its test turns after the client closes.
It also exercises Claude Code in print mode and Codex through its app-server.
It checks that each client exits without waiting for selection,
that the note is stored after the exit, and that the next session start after a
failed selection warns once and the start after that does not. Workers run in
the user's systemd manager, as installed workers do. Without either variable,
the check reports both clients as skipped.

### Shared Go lifecycle primitives

The Go CLI's state-file wrapper and Claude channel bridge use the shared
`internal/statefile` and `internal/procpeer` packages. The Go wake library also
uses the verified Unix client functions in `procpeer`.

| Test source | Boundary |
| --- | --- |
| `internal/statefile/file_test.go` and `crash_test.go` | State publication, propagated I/O errors and owned-child crashes at existing write boundaries; these do not simulate power loss. |
| `internal/procpeer/frame_test.go` | The retained bridge's 8192-byte request payload bound and two-second server deadlines. |
| `internal/procpeer/client_test.go` | Client credential/identity checks before payload, caller-selected timing, line bounds and a cumulative connection read budget, using Go-only private fixtures. |
| `internal/procpeer/process_test.go` | Measurement identity and zombie refusal policies across `/proc` fixtures. |
| `internal/claudechannel/claudechannel_test.go` | Retained bridge protocol, publication, ownership and refusal behavior. |
| `internal/lifecycle/binding/binary_linux_test.go` | Staged image ownership, safe paths, digest/inode identity, deleted/replaced images and descriptor metadata changes. |

Select the tests for the affected consumer explicitly when a focused Go check is
required. Socket fixtures use private temporary
paths; process-control fixtures act only on children they created. These checks
cover source behavior. Installed lifecycle selection and runtime qualification
remain separate.

Sandboxed native-client checks run under `scripts/test_hybrid_runtime_operations.py` (`make test-isolated`) to hide production homes, sockets, network and host processes. Build and vet results alone are not runtime acceptance.

Frame cases in `internal/procpeer` and `internal/claudechannel` include an independent literal
8192-byte success, valid-JSON 8193-byte refusal and an oversized open sender
without a newline; the latter must refuse by byte bound before the deadline.

Image fixtures distinguish an in-process root-owned pin refusal from executing
a root-owned image. Positive temporary staging covers `/tmp` and `/var/tmp`;
`/dev/shm` and other-writable nonsticky ancestors are negative descriptor-walk
cases. Missing host conditions remain explicit skips. The descriptor-metadata
case blocks a pipe while changing metadata; it does not mutate a live ELF.
There is no deterministic rename-during-hashing case. Foreign-owned ancestors,
temporary root-owner/sticky conditions, root invocation, real PID reuse, reboot
and X process state remain unprivileged or unexercised gaps. Inactive helper
entrypoints do not count as asserting tests.

The binary primitive does not check `/` as an ancestor or reject noncanonical
path spellings. Release requires canonical persistent production placement;
production pins never use the temporary-ancestor exception. Python credential
mismatch cases exercise the verifier directly; the killed-owned-bridge case
exercises the retained verify-before-send path.

## Exercise backup and recovery

```sh
make test-lifecycle
```

This builds the CLI and runs `scripts/test-local-lifecycle.sh` against disposable
state. It exercises startup, backup/restore, recovery expectations, replay,
recompilation, and invalidation of restored handles. Passing this test does not
validate a particular deployment's backup location or recovery catalog.

## Check documentation

```sh
python3 scripts/verify_docs.py
python3 scripts/verify_docs.py --tier 1,3
```

The checker scans links and anchors, known CLI syntax, fenced JSON and shell
syntax, and the presence of required guides. It uses heuristics; it does not
execute examples or prove their semantics. [Documentation validation](../../TEST_INFRA.md)
explains coverage and limitations.
