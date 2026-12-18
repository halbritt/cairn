# Multiple machines

One central Cairn API owns the PostgreSQL store. Each joining machine runs a
small relay service that exposes the usual `~/.local/share/cairn/api.sock` and
forwards calls to the central API over HTTPS. Agents, hooks and the CLI on the
joining machine keep using the socket and token files they already use; they
never hold database credentials.

Use this setup to share one collection and agent directory across machines.
The relay supports memory access and session inbox coordination. It does not
provide remote worker pools, conversation migration, offline memory, repository
synchronization, or automatic task placement.

## What joining installs

A single enrollment file carries the central address, the canonical collection
and one token per role. `cairn machine enroll` installs:

| Path on the joining machine | Contents |
| --- | --- |
| `~/.local/share/cairn/hosted-agent.token` | ordinary agent profile `machine:ID/agent` |
| `~/.local/share/cairn/hosted-observer.token` | host observer profile, only when provisioned with `--observer`; it has no remote authority beyond `version` |
| `~/.local/share/cairn/machine.json` | machine ID, upstream, collection and principals; no secrets |
| `~/.config/systemd/user/cairn-relay.service` | `cairn relay --socket ~/.local/share/cairn/api.sock --upstream URL` |

The relay and `cairn serve` hold a lock on `api.sock.lock` for as long as they
listen. After a crash, SIGKILL or power loss, the next start takes the lock and
removes the socket if it is a stale one owned by you (nothing answers). It never
removes a socket that answers, a non-socket, or a link. Leave the lock file in
place.

The file names match the central host's, so existing skills, `AGENTS.md`
instructions and coordination bindings work unchanged. On an enrolled machine,
`cairn agent ...` and `cairn watch` default to `hosted-agent.token`. Agent routes
default `--repo` to the enrolled collection instead of the working directory, so
commands run from any checkout address the shared collection. The collection is
an identity string, not a local path: equal paths on two machines do not mean
shared files. Operator commands that open a local database are unaffected.

## Prerequisites

- Cairn builds where the central API supports the
  [API protocol](api-compatibility.md) each joining host declares. A host
  declares its current protocol, so overlapping ranges alone are not enough.
  Enrollment and every later request check the protocol, not the VCS build.
  Build identity is diagnostic, not protocol negotiation. Install a clean build
  on each machine and inspect both CLI and API identity with the
  [build identity commands](build-identity.md).
- An HTTPS route from each joining machine to the central API, verified with the
  system's ordinary certificate roots. On a tailnet, keep the API listener on
  loopback and let Tailscale terminate TLS:

  ```sh
  # central host: add these flags to cairn-api.service's ExecStart
  cairn serve --listen 127.0.0.1:8787 --tls-terminated-proxy
  tailscale serve --bg --https=8443 http://127.0.0.1:8787
  tailscale serve status
  ```

  Without a proxy, `--listen ADDR --tls-cert FILE --tls-key FILE` serves TLS
  directly. Plain HTTP is accepted only on a literal loopback address with
  `--tls-terminated-proxy`. `--machine-id` (default: the short hostname) names
  the central host's own sessions in the directory. The upstream is then
  `https://HOST.TAILNET.ts.net:8443`. Any local account on
  the central host can reach the loopback port, but every call still needs a
  bearer token, and the network listener admits only remote profiles.
- systemd user services on the joining machine. Enable lingering
  (`loginctl enable-linger`) so the relay keeps running after logout; enrollment
  reports the current setting.

## Join a machine

On the central host, provision the machine. `--collection` must match an
existing identity's repository unless `--allow-new-collection` is given, which
catches typos that would silently create a separate memory collection.
Replace the example collection, machine name, and HTTPS hostname with your
configuration.

```sh
cairn machine provision --machine worker-1 \
  --upstream https://central.TAILNET.ts.net:8443 \
  --collection "/projects/shared-memory" --out ~/worker-1.enroll --restart
```

This adds `machine:worker-1/agent` (and `machine:worker-1/observer` with
`--observer`) to `identities.json` under the same lock
`scripts/provision-event-profiles.py` uses. Existing entries are preserved
exactly, and a timestamped owner-only backup is written first. The enrollment
file is created owner-only and exclusively before the configuration changes.
The API loads identities only at startup. `--restart` restarts
`cairn-api.service`, waits for it, and proves each new token over the local
socket. Without `--restart`, the result says a restart is required. Restarting
interrupts in-flight calls from every machine. Their relays report them as
uncertain (see below).

Copy the file privately and enroll:

```sh
scp -p ~/worker-1.enroll worker-1:worker-1.enroll && rm ~/worker-1.enroll
ssh worker-1 'chmod 600 worker-1.enroll && cairn machine enroll --file worker-1.enroll'
```

Enrollment checks every target before its first write. It refuses:

- a file that is not a regular 0600 file owned by you, has unknown fields, or
  names principals other than `machine:ID/ROLE`;
- a central host (one with `identities.json`);
- a live local API on the socket;
- a token file that holds a different token when this host is not already
  enrolled as that machine;
- symlinked or non-regular targets;
- an existing relay unit on a host that is not enrolled.

It then writes tokens, `machine.json` and the unit, enables and restarts the
relay, and calls `version` through the socket with each token. A failed
connectivity or protocol check reports `INSTALL_FAILED` with the step reached and
keeps the enrollment file. A different or unstamped build is only noted. Fix the cause and rerun the same command; files that
already match are left unchanged. On success the enrollment file is deleted
unless `--keep-file` is given. Nothing is registered: agent sessions register
themselves as they do on the central host.

With `--no-service`, enrollment writes only the tokens and `machine.json`.
Start `cairn relay --socket ... --upstream ...` yourself (for example in an
isolated trial), then run `cairn machine status` to check connectivity. The
unit is written to the invoking user's `$XDG_CONFIG_HOME/systemd/user`. That
directory must be the one the user's systemd manager reads.

`cairn machine status` shows the enrollment, relay state and lingering. It
reports:

- a per-role connectivity check with the central API's protocol range;
- `protocol`: `compatible`, `incompatible` (disjoint ranges or a
  `PROTOCOL_UNSUPPORTED` refusal) or `unknown`;
- `build`, which is diagnostic only: `compatible` (the same clean revision),
  `incompatible` (different or modified revisions) or `unknown` (unstamped).

It exits nonzero on an enrolled host unless every role connects and the protocol
is compatible. A build difference alone does not fail it. It never prints
tokens. The central API also checks the protocol on every request, so an
upgrade that drops this host's protocol is refused at the next call before
anything executes, whether or not status has been run.

## Connect agents on the joining machine

Configure harnesses as on the central host, passing the canonical collection:

```sh
cairn claude-config --socket ~/.local/share/cairn/api.sock \
  --token-file ~/.local/share/cairn/hosted-agent.token \
  --repo /projects/shared-memory --task TASK --run RUN --client-harness claude
```

Remote profiles use the hosted destination and can read eligible notes in
authorized collections. The central API refuses operations outside the remote allowlist:
operator commands (including collection-wide event-admission and closure
views/configuration), `wait-*` operations, quiet-notice native turn claim/advance,
worker and wake operations, managed-context registration, remote process
wrapping, cancellation capture, exclusive turns, and runner/protected recording
or report operations (`delivery`, `outcome`, `assess-run`, `use-report`,
`telemetry-report`, `run-report`). Those recording and report calls therefore
get `AUTHORITY_DENIED` on a joining machine, whereas `usage`, `usage-coverage`,
and `*-observation` operations remain allowed remotely. Memory
search, notes, the directory, native inbox delivery, draining your own session
inbox (`event-next` with that session's agent and execution IDs; `cairn inbox
next --agent-id ... --execution-id ...` and lifecycle `inbox drain`),
completion, replies,
self-scoped pressure/fanout/admission-preview (`event-pressure`, `event-fanout`,
`event-admission-preview`), inbox closure inspection and explicit reply closing
(`closures`, `close-replies`), and quiet-notice queue inspection/flush
(`notice-pending`, `notice-flush`) work.

The harness must permit calls to the local Unix socket. A sandbox that blocks
socket creation can prevent in-turn CLI access even when MCP and hooks run
outside that sandbox. Check the actual tool path in your client. With the
standard Cairn MCP configuration, `cairn_history` can read the exact `record_id`
and `version` from native inbox context without an in-turn CLI socket call.
Do not substitute a search preview or a different record version.

Directory output attributes each session to its server-configured
machine. Use `cairn agents list --machine-id ID` or `agents resolve --machine-id
ID` to select agents on one host.

## Rotate, revoke, leave

| Task | Command |
| --- | --- |
| Replace a machine's tokens | central: `cairn machine rotate --machine ID --upstream URL --out FILE --restart`; machine: `cairn machine enroll --file FILE` |
| Remove a machine's access | central: `cairn machine revoke --machine ID --restart` |
| Remove a machine's local setup | machine: `cairn machine unenroll` |
| Inspect configured machines | central: `cairn machine list` |

Rotation keeps the machine's principals, so its registered sessions,
inbox address and history are unchanged. Old tokens stop working at the
restart. The machine then enrolls the new file, which replaces its own tokens
without extra flags. A rotated file that changes the machine ID or its roles is
refused. To change those, run `unenroll`, then enroll the new file.

Revocation removes every profile with that machine ID. It does not stop
processes that are already running there. Their next API call is refused, and
their session rows remain in the directory until presence expires. `unenroll`
removes local files only. Revoke centrally as well.

The API accepts at most 32 identities. Each machine uses one or two, and
provisioning refuses before writing when the limit would be exceeded.

## Failed restart and rollback

When `--restart` cannot bring the API back, or a new token is not accepted, the
error names the backup and the exact rollback:

```sh
install -m 600 ~/.local/share/cairn/identities.json.before-provision-worker-1-TIMESTAMP \
  ~/.local/share/cairn/identities.json
systemctl --user restart cairn-api.service
```

Rolling back after provisioning leaves an unused enrollment file. Delete it.

To disable a deployed remote endpoint, stop the remote relay, remove only that
endpoint's Tailscale Serve route, restore the saved identity configuration and
remove the added listener flags while retaining existing API flags. Restart the
API once. Removing a network endpoint does not require restoring the database;
doing so would discard later writes. Before rolling back a binary, check that it
supports the installed schema and protocols. A migration command refuses a
store newer than its supported migration set.

## Errors through the relay

| Status | Meaning | Action |
| --- | --- | --- |
| `UPSTREAM_UNAVAILABLE` | The relay could not connect or complete TLS; nothing was sent | Retry when the central API is reachable |
| `UPSTREAM_UNCERTAIN` | The call may have been sent; its outcome is unknown | Retry only with the same request ID and arguments, or inspect state (`event-status`, `history`) |
| `AUTHORITY_DENIED` | Token revoked, rotated away, or operation outside the remote allowlist | Check `cairn machine status`; enroll a rotated file |
| `EVENT_ADMISSION_REFUSED`, `CLOSURE_RESERVE_FULL` | Enforced event-admission or closure limit refused publication (HTTP 429) | When `admission.retryable` is `true`, read backoff guidance from JSON `admission.retry_after_seconds` and retry the same `request_id` and intent (if `false`, change the workload or central policy); `cairn relay` forwards `Content-Type`, HTTP status, and response body bytes, not the central server's `Retry-After` HTTP header |
| `CLOSURE_UNRECONCILED` | Current restore generation awaits operator closure reconciliation on the central host (HTTP 409) | Wait for central `event-closure-reconcile` to complete, then retry the same `request_id` and intent |
| `RATE_UNRECONCILED` | Retained rate bucket `restore_generation` does not match the store's current generation (HTTP 409) | Report to the central operator for investigation; neither waiting, policy edits, nor `event-closure-reconcile` repairs a rate-bucket generation mismatch (no rate-reconcile RPC exists) |
| `STALE_SESSION`, `STALE_LEASE` | Same meanings as on the central host | See [native inbox](native-inbox.md) and [agent sessions](agent-sessions.md) |

Transport reconnection never replays work. A disconnected machine's presence
expires, and explicit offline mail waits centrally. A lost completion is
reconciled through the recovery contract, never by registering a replacement
execution.

## Relay connection policy

The [relay implementation](../localapi/relay.go) allows up to 16 idle connections
and 32 total connections per origin. Idle connections expire after 45 seconds;
closing the relay closes its idle connections. TLS certificate validation,
authentication, operation checks, and request/response limits apply on reused
connections too. Redirects are refused.

Connection reuse does not permit automatic replay. The relay constructs
non-rewindable POST bodies, including empty requests. If it cannot establish a
connection, it returns `UPSTREAM_UNAVAILABLE`. Once a connection has been assigned,
a failed exchange returns `UPSTREAM_UNCERTAIN`, because the upstream may have
received the request. Reconcile the result or retry with the exact same request
ID and arguments. Do not create a new mutation request to recover a lost reply.

The local Unix client also disables body replay. These transport rules preserve
Cairn's application-level retry contract; connection pooling does not establish
that a request completed.
