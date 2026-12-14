# Deploy the local API

A Cairn installation needs a PostgreSQL store, an API process, and profiles for
its agent clients. Start with the [quickstart](../quickstart.md) to verify that
capture, search, and pull work before adding persistent services or remote
machines.

The quickstart creates a disposable directory under `~/.cache`. The defaults in
this guide use `~/.local/share/cairn`. Choose the intended `CAIRN_HOME` before starting
the store, and use that same directory for profiles, clients and services. A
systemd service needs its own configuration for a nondefault directory; it does
not inherit the exports from your terminal.

## Choose a PostgreSQL setup

`cairn store` manages a dedicated cluster under `CAIRN_HOME`. It runs as an
ordinary user and uses a private Unix socket. It requires Linux, PostgreSQL 16
or newer, and the `pgvector` extension for the selected version. Building Cairn
requires Go 1.25 or newer. The existing backup script requires Python 3.11 or
newer. See [backup maintenance](maintenance.md#back-up-a-managed-local-store).

From your Cairn checkout:

```sh
make build
bin/cairn store init
bin/cairn store status
```

Alternatively, provision a dedicated database and role through your PostgreSQL
administration process, set `CAIRN_DATABASE_URL` to that connection, and run
`bin/cairn migrate`. The role must be able to apply the schema. Keep credentials
out of agent configuration and committed files. See
[configuration](configuration.md) for connection defaults.

## Install and start the API

Install the binary at a stable path so generated client configurations do not
point into a temporary build directory:

```sh
install -d "$HOME/.local/bin"
install -m 0755 bin/cairn "$HOME/.local/bin/cairn"
```

Create an agent profile, then start the API. `cairn profile create` writes the
token to an owner-only file under `CAIRN_HOME/event-profiles/` and records only
its digest in `identities.json`. The destination defaults to `hosted`, which
excludes local-only bodies; use `--destination local` for a client that may also
read eligible local content (see [configuration](configuration.md)). See the
[profile recipe](../quickstart.md#create-an-agent-profile).

```sh
"$HOME/.local/bin/cairn" profile create --name NAME --collection COLLECTION
"$HOME/.local/bin/cairn" serve
```

The default Unix socket is `~/.local/share/cairn/api.sock`, mode 0600, in a
private directory. The service still requires bearer authentication. Test an
agent request before installing it as a background service.

## Run under systemd user services

The repository ships user units in [`deploy/`](../../deploy/):

- `cairn-store.service` starts the managed cluster with
  `scripts/local-store.sh start` from a checkout at `~/git/cairn`. Each start
  also applies migrations with the binary named by `CAIRN_BINARY`
  (`%h/.local/bin/cairn`).
- `cairn-api.service` runs `%h/.local/bin/cairn serve`. It requires
  `cairn-store.service` and sets `UMask=0077` and `NoNewPrivileges=yes`.

Both units assume the default state directory `~/.local/share/cairn`. Copy them
into `~/.config/systemd/user/`, and first adjust the checkout, binary and state
paths if your layout differs. If you started the managed cluster by hand, back
it up and stop it with `bash scripts/local-store.sh stop` before you start it
under systemd. For an external PostgreSQL database, install only
`cairn-api.service`, remove its `Requires=` and `After=` lines for
`cairn-store.service`, and supply `CAIRN_DATABASE_URL` from a protected
environment file. Do not embed a password in a unit. For a nondefault state
directory, give the services the same `CAIRN_HOME` as your migration commands.
If you use the managed store, set `PIDFile=` in `cairn-store.service` to the
absolute path of `data/postmaster.pid` under that directory.

Put deployment-specific `cairn serve` options in drop-ins under
`cairn-api.service.d/`; see [background services](daemon-deployment.md).
Optional units for the scheduler, presence watcher and swarm view are in
[`integrations/systemd/`](../../integrations/systemd/); adapt their checkout,
state and collection paths before use.

Enable the units and inspect failures:

```sh
systemctl --user daemon-reload
systemctl --user enable --now cairn-api.service
systemctl --user status cairn-api.service cairn-store.service
journalctl --user -u cairn-api.service -n 50
```

Starting `cairn-api.service` also starts `cairn-store.service`. Stopping the
API leaves the store running; stopping the store service stops both.

User-service startup depends on the system's user-manager configuration. Arrange
boot persistence according to your host's service policy if the API must run
without an interactive login.

## Verify client access

In a shell using the API service's `CAIRN_HOME`, replace `NAME` with the
profile you created and query the running build:

```sh
"$HOME/.local/bin/cairn" agent --profile NAME version
```

The client reads `event-profiles/NAME.token` and connects to `api.sock` under
the selected state directory. Use `--socket PATH` if the service uses a custom
socket. Use `--token-file FILE` for a credential stored elsewhere.

`cairn version` reports the executable; `cairn agent ... version` reports the
server. Search and pull a known shareable note through a hosted profile to check
the intended delivery path. See [build identity](../build-identity.md).

## Add optional services

Semantic workers, scheduling, and agent wake supervisors are separate choices;
they are not required for ordinary lexical memory access. Follow
[background services](daemon-deployment.md) for their contracts. To serve another
machine, use [multi-machine deployment](../multi-machine.md), which configures
HTTPS, remote profiles, and a local relay on the joining host.

Before upgrades or restore drills, follow [maintenance](maintenance.md). Test
with disposable clusters, never the operational database.
