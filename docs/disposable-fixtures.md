# Disposable fixture hosts

Integration fixtures under `scripts/check_*.py` need a private PostgreSQL
database, an owner-only home with agent identities, a running local API, one
way to read CLI envelopes, and clean teardown. `scripts/disposable_host.py`
owns that implementation. A fixture keeps its scenario and assertions; the
module's interface is the fixture's test surface.

## Interface

- `ProvidedCluster.from_environment()` selects the cluster that
  `scripts/test-postgres.sh` provisioned (`CAIRN_DISPOSABLE_TEST_ROOT`): an
  owner-only `cairn-postgres.*` directory with an initialised data directory
  and a verified private socket directory (either `socket/` directly when short
  and whitespace-free, or an owner-only `/tmp/cairn-sock.*` root recorded in
  `socket_root`). Anything else is refused. `cluster.binary()` is the binary
  built beside it.
- `OwnedCluster.start(root)` initialises and starts a cluster for a fixture that
  runs outside the runner. `stop()` reports whether the server was observed
  stopped; `remove()` deletes the directory only then.
- `ProvidedDatabase.from_environment()` names an already migrated disposable
  database through `CAIRN_TEST_DATABASE_URL` and `CAIRN_DATABASE_URL`, which
  must be equal. Equality is a configuration check, not proof of database
  ownership or disposability; provision that database before calling it.
  Shared-database fixtures and `scripts/test-local-lifecycle.sh` use it.
- `DisposableHost.start(source, repo=..., ...)` creates and migrates the
  database (`cairn_<fixture label>` unless named), sets both DSNs and a private
  `CAIRN_HOME` in `host.env`, stages one owner-only token
  per role with `identities.json`, starts `cairn serve` and waits until the
  socket accepts. `host.agent(role, operation, body)`,
  `host.operator(command, body)` and `host.command(argv, body)` read one
  `cairn.response/1` envelope: bounded, one JSON value without duplicate keys,
  `ok`, `status` and the exit code in agreement, and the expected status.
  `expected` names a refusal to receive the whole envelope; `expected=None`
  accepts any status. `host.sql(statement)` runs one bounded psql statement and
  `host.require_fresh(table, ...)` refuses a reused database.
  `host.restart_server()` and `host.close()` touch only the processes the host
  started; `close()` returns the server's exit code.
- `HookOwner.start(script, config, env)` runs lifecycle hooks in one long-lived
  synthetic owner process, one event per line (`send`, `hook`, `compact`).
- Startup failures carry the fixed classes `classify_pg_start_failure` and
  `classify_api_start_output`.

## Runner

`scripts/test-postgres.sh` places its active disposable run root (PGDATA,
candidate binaries, artifacts, and per-job logs) on the selected filesystem in
precedence order: `CAIRN_TEST_TMPDIR`, `$XDG_CACHE_HOME/cairn/test-runs`, or
`$HOME/.cache/cairn/test-runs`. It caches an initialized PGDATA directory under
`CAIRN_PGDATA_CACHE_DIR` (default `${XDG_CACHE_HOME:-$HOME/.cache}/cairn/pgdata-cache`;
set `CAIRN_PGDATA_CACHE=0` to run `initdb` directly), copies it into the
owner-only `cairn-postgres.*` run root, and allocates a private owner-only
`/tmp/cairn-sock.*` socket root whenever the run root is long or contains
whitespace so PostgreSQL and fixture-owned Unix sockets stay within `sun_path`
limits (cleaned up strictly for this run). It builds the candidate `cairn`
binaries once, and migrates one `cairn_template` database.
DB-free Go packages run together in one race-enabled batch; DB-consuming Go
packages and Python fixtures each receive an isolated database cloned from
`cairn_template` (except cross-version upgrade/restore probes that require an
empty database) and execute in parallel bounded by `CAIRN_TEST_JOBS` (default
up to 4). `DisposableHost.start` detects the runner's owner-only `template_db`
marker and clones `cairn_template` under `template.lock` rather than rerunning
migrations from scratch; explicit `cluster.create_database(name)` calls default
to an empty database for `pg_restore` targets.
`CAIRN_TEST_ONLY='<glob> ...'` matches script stems without `.py` and runs only
the matching fixtures, skipping Go suites while a fixture is being developed.
For example, use `CAIRN_TEST_ONLY='check_inbox_resume_disposable' make test-integration`.

## Boundaries

Provided and owned clusters are restricted to fixture-owned state. A
`ProvidedDatabase` instead trusts the caller's explicit pair of equal DSNs;
never supply an operational database. Keep CLI and child processes on
`host.env`, and do not override its DSNs or `CAIRN_HOME` with installed defaults.
The Go CLI suite's independent guard and manual-probe requirements are described
in [testing](developer/testing.md#keep-cli-and-fixture-defaults-isolated).

Fixtures that drive several services (`check_multi_machine.py`)
use `ProvidedCluster.from_environment()` and `checked` from
`scripts/disposable_host.py` while keeping their own multi-service helpers;
`check_protocol_skew.py` drives its own multi-binary HTTPS setup against a
provisioned database.
