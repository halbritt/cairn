# Swarm view

The swarm view opens on Plant, a census of online sessions in the collection.
Choose **Present page** for the campaign and collection views. They show who
is working on what, who is talking to whom and what is pending, what the owner
can advance, and which agents are running low on context room. The
[design](plans/swarm-view-design.md) and
[decision 0022](decisions/0022-kernel-boundary-and-swarm-view.md) give the
reasons. This page describes the running surface.

Cairn stores and delivers; it does not act. The view reads state the store
already holds and the Herdr panes of this host. It does not start, stop or
focus a session, send keys to a pane, manage a worktree, trigger compaction or
choose a model. It sends an event to an agent only when the owner uses an
action on the page.

## Run it

```sh
cairn swarm serve --collection "$HOME/git/cairn"
cairn swarm url
```

`swarm serve` listens on `127.0.0.1` (default port 8087) until it is
interrupted. `swarm url` prints the page address with the login token in the
URL fragment. A fragment is not sent to the server; the page reads it, signs
in and removes it from the address bar.

| Flag | Meaning |
| --- | --- |
| `--collection REPO` | The collection to show. Required. |
| `--port PORT` | Loopback port. Default 8087; `0` picks a free port. |
| `--token-file PATH` | Login token file. Default `swarm-view.token` in the Cairn state directory. |
| `--bindings DIR` | Coordination bindings directory for the Herdr read. Default `coordination/bindings` in the Cairn state directory. |
| `--plane-url TEMPLATE` | Address of a tracker item, with `{id}` for the identifier. Optional. |
| `--prompt-lines=false` | Do not read the clients' prompt histories for [what a session was asked](#what-a-session-was-asked). Default: read them. |
| `--tailnet-socket PATH` | Unix socket of the [tailnet address](#tailnet-address). Optional; needs the three flags below. |
| `--tailnet-origin URL` | The page's `https` address on the tailnet, with no path. |
| `--tailnet-login LOGIN` | The one tailnet login that may open the page at that address. |
| `--tailnet-clients PATH` | File that lists the tailnet addresses of the devices that may open it. |

The server opens the store with the local operator channel, as other operator
commands do. It needs schema version 96 or later.

## Access

- The listener is loopback only. A request whose `Host` is not
  `127.0.0.1:PORT` or `localhost:PORT` is refused, and so is an `Origin` other
  than the page's own. The optional [tailnet address](#tailnet-address) is a
  second door with its own rules.
- A browser signs in by presenting the token from the token file. The server
  creates a missing token file with mode 0600 and refuses a file that another
  user can read. The token is compared in constant time.
- A signed-in browser holds a session cookie named `cairn_swarm_PORT`
  (`HttpOnly`, `SameSite=Strict`). Loopback cookies are shared across ports,
  so the name carries the port.
- Every request that changes state carries the session's CSRF token in
  `X-CSRF-Token`.
- Every API route refuses a request whose `Sec-Fetch-Site` is present and is
  not `same-origin`. The stream is a `GET` with no `Origin` header, so this is
  the check that keeps another local page from opening it.

### Tailnet address

Exposure beyond loopback is an owner decision. One form is provided: an
address on the owner's tailnet behind Tailscale Serve, by the owner's decision
of 2026-11-28. The server itself still listens on no network address. It
opens a second door, a Unix socket, and Tailscale Serve proxies to it.

```sh
cairn swarm serve --collection "$HOME/git/cairn" \
  --tailnet-socket "$XDG_RUNTIME_DIR/cairn-swarm/tailnet.sock" \
  --tailnet-origin https://HOST.TAILNET.ts.net:8087 \
  --tailnet-login OWNER_LOGIN \
  --tailnet-clients "$HOME/.config/cairn/swarm-tailnet-clients"
sudo tailscale serve --bg --https=8087 "unix:$XDG_RUNTIME_DIR/cairn-swarm/tailnet.sock"
```

The four flags come together. The page is then at the `--tailnet-origin`
address and needs no token. It opens for the named login from the listed
devices only. The loopback door and its token do not change.

- The socket has mode 0600. Its directory must exist, belong to this user and
  be closed to everyone else (mode 0700), or the server does not start,
  loopback door included. In a user unit, `RuntimeDirectory=` with
  `RuntimeDirectoryMode=0700` makes it. Only this user and root can connect.
  Tailscale Serve, which runs as root, is the intended client. A lock file
  beside the socket allows one server for each socket.
- tailscaled states the tailnet login of the caller in `Tailscale-User-Login`
  on each request that it proxies. The door admits a request only when that
  header is there exactly once and equals `--tailnet-login`. A request with no
  such header or with another login is refused. On Tailscale 1.104.7,
  tailscaled replaced a value that the client had sent in that header.
- The login is not enough. tailscaled states the same login for every device
  of that user. That includes the serving host itself: any local user or
  container that calls the tailnet address gets the login of the host's
  owner. So the door also needs the device. tailscaled states the tailnet
  address of the caller's device in `X-Forwarded-For` and replaces a value
  that the client sent (measured on Tailscale 1.104.7, IPv4). The door admits
  a request only when that header is there exactly once, holds one address and
  no list, and the address is in the `--tailnet-clients` file. The server does
  not start with a list that names an address of the serving host. Do not
  list other servers either.
- The clients file has one tailnet address per line; `#` starts a comment. A
  device has an IPv4 and an IPv6 address: list both. The file must belong to
  this user and be closed to writes by anyone else, and it must name at least
  one address. It is read at start.
- These headers are trusted at this door only. The loopback listener ignores
  them, because any local process can write them there. This door trusts more
  than the token file does: this user's processes and root on this host,
  tailscaled and the control plane of the tailnet, and every process on a
  listed device.
- The request must have been addressed to the tailnet address. For a socket
  target tailscaled sends `Host: localhost` and states the address that the
  browser asked for in `X-Forwarded-Host`; the door reads that header, which
  must be there exactly once. `Origin`, when present, must be that page; a
  request that can change state must state it. The `Sec-Fetch-Site` check and
  the CSRF token apply as on loopback.
- The page's first question (`GET /api/auth/session`) signs it in, when the
  browser marks the request as the page's own (`Sec-Fetch-Site: same-origin`).
  Another client on a listed device gets no session that way; it can sign in
  with the token. Signing out ends the session; the next visit starts a new
  one.
- A session is good only at the door that issued it, and each door has its
  own limit of 64 sessions, so sign-ins at one door never end a session of
  the other. The tailnet session cookie is `__Host-cairn_swarm_PORT` (`Secure`, `HttpOnly`,
  `SameSite=Strict`). A browser sends it to every `https` service under the
  same host name, whatever the port. Such a service cannot use it at the
  loopback listener, and cannot reach the socket unless it runs as this user.
- The server sends no `Strict-Transport-Security`, because services on other
  ports share the host name.

To turn the tailnet address off, run `sudo tailscale serve --https=8087 off`
and remove the four flags.

## Plant

At `/`, each online session counts once. A session in several active campaigns
counts in the newest by campaign creation time, with the campaign name breaking
a tie. The other campaign names the overlap in its line detail. Sessions outside
a campaign group by project, with a separate line for sessions without a
project. Only online sessions form project lines. Each campaign counts its
active members who are offline and sums the queues of all its active members,
including overlaps. A project line sums only its online sessions’ queues.
When all sessions are offline, campaign lines retain their offline and queue counts.
Each line name opens its Line screen.

The store supplies an independent distinct-session count, campaign memberships,
open gates and queue evidence in a read-only transaction. Plant checks raw
session identities and both sets of subtotals. A mismatch hides the current
total and the bar and names the failed check. An Antigravity helper counts as a
session. The helper count uses the existing pane reader’s watcher evidence for
the same execution. When any online Antigravity session lacks that evidence,
the page explains that full helper coverage is unknown.

A signed-in client can read `GET /api/swarm/plant` or follow
`GET /api/swarm/stream` without a campaign. Clients share one five-second
store read and the existing pane reader. The stream sends a census when the
projection changes and a dated store observation after every successful read.
A keep-alive only confirms the connection. **Sources** gives the last reading
of the store and panes separately. A failed pane read falls back to reported
busy or idle and store-derived stalls. A failed store read dates the last good
census. Plant starts no transcript, prompt, quota or token reader.

Each client resumes from its own cursor, up to 300 revisions within a store
generation. A full client queue closes its stream. The browser acknowledges
keep-alives; the server drops an unresponsive browser after 30 seconds and
cancels its scope two seconds after the last subscriber leaves. The existing
20-second hold on `/api/swarm/panes` still applies to the present page.

### Line

Choose a campaign or project on Plant to see its agents. The existing
`/?campaign=NAME` bookmark opens that campaign's Line. The earlier campaign
view is available at `/classic?campaign=NAME`.

Campaign lines show the ledger's assignment counts and open gates. An owner
gate links to its row in **Needs you**. Expand the offline count for roles and
last-seen times. Project lines group online sessions outside active campaigns.

**Works on** shows the agent's open assignment in this campaign, reported task,
first eligible prompt line, held request summary or last sent message summary,
in that order. Generated ledger counts are skipped. Agent-origin starts carry
the label **Started by an agent message**. Context measurements older than a
day are marked historic.

The inbox, outstanding replies and registered waits appear separately. A
group lists its admitted recipients who have yet to reply, including cancelled
deliveries. Late, duplicate and unmatched replies have separate counts.
Below the agents, the message pane shows the newest 30 envelopes. The request
list includes open requests and the latest 20 other response groups.

The Line snapshot and stream use `GET /api/swarm/line?id=ID` and
`GET /api/swarm/line/stream?id=ID`. The ID comes from the Plant census.
Tabs on the same line share a read-only store snapshot and host observations.

### Station

Choose an agent on a Line to open its Station at `/agent/agent-N`. The page
shows the source of its task, its held and queued deliveries, outstanding
requests, registered waits, context measurement and recent message envelopes.
Choose **Read this message** to open one body. Closing the reader, losing the
stream or signing out clears the body. When Herdr supplies both numbers,
Station names the workspace and tab alongside their labels.

An active campaign member can receive a request or notice. Each notice sent
from Station gets its own replacement key. **Replace my earlier notice**
selects a pending notice you sent to this agent. Cancellation requires a
preview of the exact delivery or an owned wait. A changed delivery preview
requires a new confirmation. Writes require a fresh stream for that Station
in the same signed-in browser session. Agents outside campaigns have read-only
Stations.

### Needs you

Plant shows the first four current rows, or two on a phone. The link below
them names any hidden gates. Open **Needs you** at `/needs` for the full
list. A board question or an open owner decision stays at the top until
its cause clears. Other rows move to **Standing rows** after 24 hours unless
an online agent waits on them. Work for a stopped agent moves there immediately
when nobody waits. Every folded row still opens its detail.

Each row counts distinct online sessions with evidence for that particular
event. A registered wait must belong to the session's current execution.
A direct request needs a causal reply from its recipient to its sender with
the same correlation. The response-group membership records supply the
counted replies for a group. The **Unanswered requests** section on Plant
shows the five oldest outstanding pairs and the total.

Failed deliveries with the same code, waits on the same dependency, stalls
of the same kind on a line, checkpoints on a line, and stopped-session
inboxes each group by their own type. Choose a group to inspect its members.
On a phone the detail opens as a dialog. Escape or **Close** returns to the
row. When the cause clears during an update, the detail says it has cleared.

Board questions name the board as the place to answer. With a checked
`--board-url` template containing `{id}` in its path, a question with a
known card ID links there. The fallback reads “Answer on the board at home.”
Remove the flag to use this fallback for every question.

**Read message** reads one open delivery in the signed-in operator's inbox.
The browser discards its body on close, sign-out and session loss.
**Acknowledge** completes only the oldest eligible delivery. A live lease
skips that delivery until the lease ends. Sending a reply leaves the original
delivery in place. Acknowledging requires a healthy store read in the current
Needs you connection, even when the census or pane reader has failed.

The Plant and Needs you streams share the store observation. The list is at
`GET /api/swarm/needs`, its stream at `GET /api/swarm/needs/stream`, and
its selected row at `GET /api/swarm/needs/detail?key=TYPE:ID`. A message
body is read separately at `GET /api/swarm/needs/message?key=sent:DELIVERY_ID`.
The single write uses `POST /api/swarm/needs/acknowledge` with the session's
CSRF token, row key, request UUID, stream ID and window. The transaction
checks the restore generation, operator principal and expected inbox head.
The present campaign and landing pages remain available at `/classic`.

### Checking Plant on a disposable store

`scripts/check_swarm_plant.py` builds its own PostgreSQL database. Supply the
observed counts of direct, digest and failed delivery-attempt associations
from the same collection, with failed deliveries counted only in the third
group. For example, this runs the browser checks with the development sample.

```sh
uv run --project "$HOME/git/uipass" --frozen python -B scripts/check_swarm_plant.py \
  --output "$HOME/.cache/plant-browser-check" --attempt-mix 14190 68 151
```

Use a fresh output directory for each run. With `--plans`, the fixture checks
executed SQL plans at three and thirty campaigns, then times the 368-delivery
backlog. With `--performance`, it runs the six Plant traffic cases. PostgreSQL
needs `pg_stat_statements` and `pg_stat_kcache`. The fixture isolates the page
in its own database role with application name `cairn-swarm-plant` and counts
HTTP bytes on each browser's server connections.

## Live updates

The page holds one server-sent event stream:
`GET /api/swarm/stream?campaign=NAME`. The stream carries two things with
different rules.

**Events are a log.** Each `agent_event` row of the campaign is sent once, in
commit order, as a `log` event whose stream ID is a cursor. A client that
reconnects sends the last ID it received (`Last-Event-ID`, or `?cursor=`) and
continues after it. Every insert into `agent_event` takes the collection's
advisory lock and holds it to commit, so positions become visible in order
and "position above the cursor" skips nothing.

**State is a level.** Roster, deliveries, waits, ledger items, owner attention
and context room are sent whole as a `snapshot` event when they differ from
the last snapshot sent on the connection. A client that reconnects gets the
current snapshot. No transition is replayed.

The server reads the store every 2 seconds in one read-only `REPEATABLE READ`
transaction, and only while a browser is connected. It takes no lock.

### Which events belong to a campaign

Member details and coordinator totals include all open ledger items held by
the relevant members. The log links events to the first 500 ledger items in
kind and key order and labels the links incomplete when that list is capped.

An event is in the campaign's log when it was created after the campaign and
one of these holds:

- its publisher is a campaign principal;
- it is addressed to a campaign principal;
- its routing information names the campaign;
- it is a topic event that was published to a campaign principal (it has a
  delivery to one, or a queued next-turn notice for one).

The landing page lists the newest messages that no active campaign claims.
It uses the same rule, negated over every active campaign, so a message is on
a campaign page or on the landing page, never on both and never on neither.

The log carries envelopes: sender, recipient, kind and the one-line summary.
A ledger item's summary can repeat a short message text, so do not treat the
page as free of message content.

Campaign principals are the members, active or not, every coordinator in the
handoff lineage, and the campaign's role addresses. Each fact is fixed when
the event commits. The journal link from an event to a ledger item is written
in a later transaction, so it is never a filter; it appears in the snapshot as
`ledger[].event_id`. A pool request gets its delivery at assignment, so a pool
delivery is not used either.

One of these facts can change after the commit. A coordinator handoff moves
the old coordinator's pending deliveries and queued notices to its successor,
so a topic event can enter or leave the log of any campaign that either of
them is a principal of.

The server therefore keeps a membership epoch for each campaign: the set of
its principals, and every handoff in the collection that moves work from or to
one of them. When the epoch changes, events behind the cursor may have entered
or left the campaign. The server then sends a `resync` event and a new log
window, and the page replaces its log. "Exactly once" holds within one window
and its continuation; a new window repeats events on purpose. Making a member
inactive or changing its role does not change the epoch.

### Stream events

| Event | Stream ID | Data |
| --- | --- | --- |
| `hello` | | `schema`, `collection`, `campaign`, `operator_principal`, `tick_ms`, `log_window`, `plane_url`, `server_time`. |
| `resync` | | `reason` (`new_window` or `membership_changed`), `membership_epoch`. The page clears its log; the `log` events that follow are the new window, oldest first. |
| `log` | cursor | One event envelope (`SwarmEvent`). No record body. |
| `snapshot` | cursor | The whole snapshot (`cairn.swarm-snapshot/1`). |
| `herdr` | | The pane observation: `observed_at`, `status` (`ok`, `unavailable`, `pending`), `error`, `stale`, `sessions`, `panes` by agent UUID. Sent when it changes. |
| `window` | | The context-window observation read from the harness transcripts of this host: `observed_at`, `status`, `error`, `stale`, `sessions`, `near_limit_rule`, `windows` by agent UUID (`used_tokens`, `window_tokens`, `model`, `measured_at`, `compactions`, `compactions_partial`, `last_compaction_at`, `source`, `near_limit`) and `unknown` by agent UUID with the reason. Sent when it changes. |
| `prompt` | | The prompt observation read from the clients' prompt histories on this host ([what a session was asked](#what-a-session-was-asked)): `observed_at`, `status`, `error`, `stale`, `sessions`, `prompts` by agent UUID (`text`, `at`, `more`, `kind` (`typed` or `agent message`), `from`, `source`, and `earlier` with `text`, `at`, `more`) and `unknown` by agent UUID with the reason. Sent when it changes. |
| `tick` | cursor | `db_observed_at`, and `panes`, `window` and `prompt` (`observed_at`, `status`, `error`, `stale` each). Sent after each successful store read. |
| `host` | | `panes`, `window` and `prompt` observation times and status. Sent each tick while a store read is still pending. The previous database observation ages until the read completes. |
| `fault` | | `code`, `error`, `at`. The store read failed. The server keeps its cursor, retries, and includes the latest `panes`, `window` and `prompt` observation times and status as in `tick`. |
| `reset` | | `code`, `error`. The stream cannot continue and the server closes it. |

A stream request from a signed-in session is always answered as an event
stream, also when the first read is refused or fails. A browser's
`EventSource` gives up for good on any other answer and cannot read its status,
so an error status would leave the page stuck until a manual reload. What the
page does on `reset` depends on the code:

| `reset` code | Meaning | The page |
| --- | --- | --- |
| `STALE_CURSOR`, `INVALID_REQUEST` | The cursor cannot continue. | Starts a new stream without a cursor. |
| `NOT_FOUND` | No such campaign. | Says so and offers the landing page. |
| `UNAUTHENTICATED` | The session ended. | Asks the owner to sign in again. |
| any other | The store refuses the read. | Shows the store's reason. |

A stream lives no longer than the session that opened it. It ends at logout,
at the session's lifetime and when the session limit evicts the session, and
the store is not read for it afterwards.

A cursor is bound to the collection, the campaign, the restore generation, the
identity of the restore fence and the membership epoch. A cursor for another
collection or campaign is refused with `INVALID_REQUEST`. A cursor from before
a restore, or from another restore of the same backup, is refused with
`STALE_CURSOR`. The fence identity matters because the generation is a counter
stored in the database: two restores of one backup reach the same number.

The page keeps the newest 300 log events. The snapshot holds every open
delivery of the campaign and every delivery of the newest 300 campaign events.

### Each observation has its own age

The database snapshot, the Herdr read, the transcript read, the prompt read
and the session counters are separate observations. `tick.db_observed_at`,
`herdr.observed_at`, `window.observed_at`, `prompt.observed_at` and
`snapshot.context_room.observed_at` carry their times. The page shows the age
of each and marks one stale without hiding the others. The Herdr read, the
transcript read and the prompt read each run on their own loop, so a slow or
failed one leaves delivery data current.

## Length of a campaign page

A campaign page stays of bounded length. The message flow scrolls inside its
own pane, a description longer than 320 characters shows its start and unfolds
on a click, and the row of a member whose session is not online is drawn
quiet and tighter than the row of a member at work.

## Landing page

The present landing page (`/classic`, with no campaign) answers for the whole collection.
What is live comes first.

- **Five figures** at the top: the sessions outside a campaign that work now,
  with the number that wait for the owner in a pane and the number that are
  idle; the rows that need the owner, with the number that are older than 7
  days; the sessions that are low on context room, with the number whose fill
  is measured; the messages of the last hour outside a campaign; and the
  active campaigns, with their members that are online. Each figure links to
  its rows.
- **Agents**: every online session outside a campaign has the detail that a
  campaign page shows for a member, with no campaign record: its state, what
  it works on, its inbox and waits, its context room and its pane.
  - *State* is the status that Herdr reports for the pane (working, waiting
    for you, done, idle). A session with no pane on this host shows the state
    that it reported itself.
  - *Working on* is the task text that the session reported; else the request
    that it holds now; else the first line of the newest prompt that was
    typed into it, or of the agent message that started it
    ([what a session was asked](#what-a-session-was-asked)); else the newest
    message that it sent. Each stand-in is marked as what it
    is.
  - *Inbox and waits* lists the oldest pending delivery, the counts of leased,
    held and failed deliveries, the waits that the session owns and the waits
    of others on it. Only what exists is listed.
  - *Context room* is the fill at the session's last request, read from the
    harness's own record (a Claude transcript, a Codex rollout or an
    Antigravity conversation store), with the number of compactions when
    there are any, and what Cairn itself added. Why a fill is unknown is said
    once below the table, with the number of sessions.
  - The sessions that wait for the owner in a pane and the ones that work are
    listed. Idle sessions that are low on context room are listed too. The
    other idle sessions are counted in one line and unfold by project to the
    same rows. Members of a campaign are on the page of their campaign.
- **Needs you**: the rows that opened in the last 7 days, in groups of one
  type. What every row of a group says in the same words, its detail and its
  action, is said once above the group. Rows that have been open for more
  than 7 days are counted and folded away; the fold shows them in the same
  groups. The command line that resolves a row is behind a fold in the row,
  and a long detail shows its start.
- **Active campaigns**: one card each. A campaign with no member online says
  so.
- **Messages**: beside the rest on a wide screen. Each shows sender,
  recipient, age and summary. The newest 12 are listed; earlier ones are
  behind a fold.

The page asks for a new answer every 5 seconds. An answer that differs only
in its read time is not drawn again, so a fold that the owner opened stays
open. On a narrow screen the figures are two to a line and each session is a
block.

The detail comes from one more read in the landing answer (`agents`, `flow`,
`context_room` and `last_sent`, for the sessions outside every active
campaign) and from the host observations. The page asks for the observations
(`GET /api/swarm/panes`) every 5 seconds too. Each request keeps the Herdr
reader, the transcript reader and the prompt reader running for 20 seconds and
waits up to 5 seconds for an observation that is current, so the readers run
while a page is open and stop soon after it is closed. If the detail read fails, the rows stay
and the page says that inbox, waits and context room are unavailable. The
landing page offers no Send and no cancellation: those need a campaign.

## Herdr pane state

The server reads Herdr about every 5 seconds while a browser is connected.
It finds the Herdr socket from the environment of a live session process and
matches panes with the wake path's own resolver, so Codex and Agy panes match.
The page shows the pane's status, ID and terminal title, with a copy control
for `herdr agent focus PANE`. A session with no match shows "no pane on this
host". Nothing read from Herdr is written to the store.

## Message flow

The campaign log shows requests, responses and notices newest first, with the
sender, recipient, summary and delivery state. Selecting an agent filters the
log. The snapshot includes deliveries for the newest 300 campaign events and
open deliveries from older campaign events or to campaign members. It keeps up
to 2,000 deliveries, giving priority to each member's oldest eligible delivery
and other open deliveries when the list is truncated. Agent details show open
deliveries in and out of that inbox.

Event and delivery envelopes identify how Cairn published a message with the
same optional `system` field. A delivery carries the field even after its
event leaves the log window, including when a member's oldest pending item
points to that delivery. `wait_notice` marks a registered wait notification,
`stopped_delivery_notice` a notice to the original publisher about work in a
stopped session's inbox, `overdue_checkpoint` an overdue deadline or checkpoint
notice, and `scheduled_event` a message the scheduler sent from an operator's
one-shot schedule. Direct sends by the operator or an agent omit this field.

A delivery can be pending, leased, held, settled, superseded, ignored, failed,
cancelled or expired. Held means an unfinished wake or native attempt owns the
delivery. Settled means the recipient handled it. An ignored delivery with code
`superseded` appears as superseded. Failed deliveries with operator cancellation,
release or consumer retirement codes appear as cancelled. Admission expiry and
task deadlines appear as expired. Seen means the delivery has been claimed at
least once. A request shows replied when a response from that recipient names
the request as its cause.

Each agent row shows its oldest eligible inbox item and the registered waits
that depend on its reply. An old notice can be first in the inbox while a peer
waits on a newer request. The view shows the waits each agent owns and lists
the recipients still awaited. It joins each wait to its exact dependency event
and labels direct replies and response-group closure separately. The snapshot
includes all scoped waiting waits and the 300 most recently resolved ones. A
wait belongs to the campaign through its owner or its dependency event. A peer
outside the campaign can also appear while its wait is open and an active
member has a pending, leased or held delivery of the dependency. After the
wait resolves, its owner or dependency event must belong to the campaign for
the wait to appear in history.
The waits feature status appears even when registration is disabled, and
existing waits remain visible.

## What needs the owner

The Needs you list shows work the owner can advance. Campaign
pages use the event log's campaign principal set, which includes former
members. The landing page shows items whose subjects belong to no active
campaign. Rows with more distinct sessions waiting directly on their events
come first, then older rows. If a source read fails, the page shows the reason
and keeps items from the sources it can read. Copy commands use the local
operator CLI.

When an action involves contacting someone, `refs.principal` identifies
the recipient. The page checks current campaign membership before offering to
send. A handoff row includes `since`, the first moment the handoff was due
under the campaign's current limits, only when Cairn can date every limit that
is reached: the age limit from the session start, and a compaction limit of
one from the recorded first compaction. It is absent when a later compaction
counts toward the limit or when that timestamp is unavailable, because the
undated crossing may have come first. The view derives `since` on each read
and stores nothing: while the limits stay as they are it does not move, and
reaching a second limit does not move it, but changing a limit dates the
handoff again from the new limit. The snapshot's `handoff.age_reached_at`
gives the time the current age limit was reached on its own.

Board questions follow the publisher's campaign affiliation regardless of
when the campaign was created. Both pages read the last 72 hours of requests.
Cairn reads the first fenced `board-card` block and keeps a question at least
as long as the board could keep it within the read horizon. Its three outcomes
are based on Fernside's parser at agent-board commit
`5ccacf9768ff872ad7f6c822d96967b09b153fb7`.

- A certainly valid card uses its absolute expiry, its TTL from publication,
  or 24 hours from publication. A default is declared when the card names a
  verb without a snooze duration.
- A question with no card or a certainly invalid card has a 24-hour lifetime
  from publication.
- An uncertain card stays for at least 24 hours, or its longer readable
  lifetime. When its lifetime fields or JSON block cannot be read reliably,
  it stays for 72 hours. The row says “Expiry not known exactly” and carries
  neither a timestamp nor a default.

Numeric timestamps are certain for zero or plain epoch seconds from 1 up to
the start of 2100 with at most six decimal places. An expiry at epoch zero,
whether numeric or an ISO timestamp, falls back to the TTL.

If a source is withdrawn or unavailable, Cairn keeps an envelope-only row
with a source-unavailable reason until the question is answered or reaches
the 72-hour cap.

A later board event from the same publisher replaces an earlier question only
when both cards are certainly valid and match by normalized slot. For senders
with an unanswered request in the 72-hour horizon, Cairn reads the first
fenced block of later answered requests in that horizon in the same read-only
transaction. Those answered requests contribute only a slot to the comparison.
They supply no snapshot rows or metadata. No note or card text reaches the
snapshot. Scheduled board questions carry their event's system origin.

Cairn measures the 72-hour maximum from publication. The board measures its
cap from the time it reads the event, which the Cairn store does not record.

To regenerate the card conformance fixture, run
`python3 -B scripts/generate_swarm_board_corpus.py ~/git/agent-board`.

Every pending or leased operator delivery has one owner page. If the event's
routing names an active campaign, that campaign owns the delivery. Otherwise
ownership follows the active campaign where the publisher is currently the
root or an active member. Landing owns the delivery when neither rule assigns
a campaign. A closed campaign can retain the event in its historical log. The
delivery's Needs You row appears only on its current owner page.

An operator-delivery row carries the optional `system` value when its event
was published by Cairn. A missed-checkpoint row carries the source event's
`system` value when it shows the publisher of a request or notice. Workstream
checkpoints identify their workstream owner.

| Row | When it appears | Owner action |
| --- | --- | --- |
| Board question | An unanswered request on `agent-board` within its lifetime. The event summary supplies the title when present. The card supplies its lifetime and whether a default was declared. A response with the request as its cause, including the board's recorded default, clears the row. | Open the event for context and answer on the Fernside board. |
| Operator delivery | A pending or leased delivery addressed to the operator, shown on its owner page. Only the collection's oldest eligible delivery has `inbox_head: true`. | Open the event from Needs You to read the delivery. Acknowledge it when it reaches the head. |
| Decision | An open ledger decision owned by the coordinator or operator. A lead's decision appears on the lead's row. | Make the decision and record the outcome in the campaign ledger. |
| Escalation | A ledger blocker marked escalated. | Review the campaign ledger and resolve the escalation with its owner. |
| Workstream decision | The workstream has a nonempty `decision_needed` field. | Give the workstream owner a decision and clear the request. |
| Handoff due | The coordinator reached the campaign's age or compaction limit. | Review the ledger and arrange a handoff with the coordinator. |
| Owner turn | The session has eligible inbox work and the host reported `owner_turn_required` for its current execution within the existing 120-second freshness window. | Find the session in Herdr and take a turn. |
| Failed delivery | Unresolved failed deliveries, grouped by their recorded code. The title names the oldest failed event and its recipient. Operator cancellations, releases, and consumer retirements are excluded. A reissue clears its original failure from the list. | Inspect the individual deliveries and review prior effects before choosing recovery. |
| Stalled agent | A current session meets `pending_starved` or `hold_stalled`. | Inspect the session and its oldest affected delivery before intervening. |
| Stopped session backlog | A stopped session still has eligible pending or leased work. | Review the stranded deliveries before deciding whether to notify the publishers or recover the work. |
| Timed-out wait | A registered wait timed out within the last 24 hours in the current restore generation. | Inspect the wait and follow up with its owner. |
| Missed checkpoint | Cairn emitted an overdue notice and the source still meets the existing unsatisfied checkpoint check. | Open the overdue notice and follow up with the checkpoint sender. |

“Stopped making progress” uses Cairn's existing starvation checks. `pending_starved`
uses 1,800 seconds for a busy session and 600 seconds for an idle session, with
the existing checks for idle host conditions and recent inbox handling.
`hold_stalled` uses 3,600 seconds on a hold with no open tool call recorded.

## Context room

Live observation rows identify the collection, harness and native session ID.
They carry no binding, agent or execution ID. When two registrations with the
same identity have overlapping lifetimes, both sessions show unknown. An
explicit stop closes a registration's interval. Losing the presence heartbeat
leaves the interval open because the registration can resume.

The session start time gives its age. The last observed compaction time
comes from the newest `PreCompact` capture row, or the session's first
compaction timestamp when its counter records exactly one compaction and
there is no `PreCompact` row. The compaction count is the larger of the
number of `PreCompact` reports and the session counter, since both can
record the same compaction. An unreported count or time is unknown.
`PreCompact` is best-effort telemetry. The native post-compaction hook
updates the session counter for active campaign coordinators on bindings
that report a compacted session start.

**Cairn-injected since compaction** is a proxy for context growth. It adds
measured UTF-8 bytes from successful startup and per-prompt recall, rendered
inbox-recall output (including any control text it carried), and measured
delivery rows. When both sources measure a matching delivery ID, the
delivery measurement takes precedence. The delivery count includes reported
full, compact and digest deliveries, or linked inbox-recall output that
carried content. A digest claim alone, an auto-settlement and a superseded
delivery do not establish injection. The recall count includes ordinary
recall invocations that emitted bytes. Unmetered inbox output, standalone
coordination cues and native memory reads are outside the proxy.

With no recorded compaction, the proxy starts at session registration.
With a recorded compaction, it counts rows after the last observed
compaction. If the store records several compactions but has no timestamp
after the first, the current interval is unknown. A value without a
measurement in the interval is unknown. The source timestamp is the newest
counter observation among the campaign's sessions. The proxy flags a session
at 64 KiB of measured Cairn output in the current interval, a fixed
threshold for accumulated output across multiple hooks. When the transcript gives
both usage and capacity, its fill determines the near-limit warning. Otherwise
the page labels high Cairn injection separately and shows the fill as unknown.

The transcript reader inspects up to the last 2 MiB. For a longer transcript,
`compactions_partial` is true and the count covers only markers in that tail.
The page also shows the store’s recorded compaction count and time when available.

### Antigravity sessions

An Agy session has no transcript file. Its client keeps one SQLite file per
conversation, `conversations/CONVERSATION.db` below the binding's `agy_home`,
or below `$HOME/.gemini/antigravity-cli` when the binding names none. The
conversation ID is the session's native session ID. The source is shown as
`agy conversation store`.

| Value | Where it comes from |
| --- | --- |
| Used tokens | The newest row of `gen_metadata` that the model counted: `input_tokens` + `cache_read_tokens` + `cache_write_tokens` of its usage record. These are the model's own counts for that request. |
| Window | `max_context_tokens` of the same row. This is the limit at which the client compacts, and it is the client's setting for the model, not the model's published size. A row without it gives tokens and no percentage. |
| Model | `response_model` of the same row. |
| Measured | The creation time of the first step that the request produced, from `steps`. |
| Compactions | The checkpoint steps (step type 23) in the index on `steps.step_type`, and the creation time of the newest one. The count covers the whole conversation. |

The client compacts on its own estimate of the context
(`estimated_tokens_used`, in the same row), which the reader does not show.
On the owner's host on 2026-11-28 the model's count was between 0.73 and 1.21
times that estimate for 98% of 65,912 requests, and the largest request was
122% of its window. A session can therefore pass 100% before the client
compacts.

A failed request leaves a row without usage. The reader goes back up to 128
rows for the newest counted request and reports its time, so the page shows
how old the reading is.

The reader has no SQLite library. It takes no lock and creates no file beside
the store, which SQLite's own client does even to read. It decodes the pages
it needs from the store file and, when the client has saved without a
checkpoint, from the write-ahead log beside it. It accepts a reading only
when both files have the same size and times before and after the read, and
tries three times. One try fetches at most 4 MiB in at most 65,536 reads. A
typical store needs about 200 KiB in about 400 reads, whatever its size. The
reader fetches the b-tree pages on the way to a row, which hold the first
part of the rows on them. Past that, where most of a prompt lies, it fetches
field tags and lengths and no text. For an unchanged store the reader opens
the file, reads its status and fetches nothing.

A frame of the write-ahead log counts when it carries the salts of the log
header and belongs to a finished save. The reader does not recompute the
checksum that SQLite chains over every frame, because that needs the whole
log on each read. After a crash a torn frame can therefore be read. It then
fails the checks on pages and records and the session shows unknown, or it
holds an older state of the same store.

A store that the reader cannot decode shows unknown with the reason: a file
that is not SQLite, a schema with other tables or column order, a page or a
record in another encoding, a b-tree page that is reached twice or lies more
than 16 pages below its root, no counted request, a write-ahead log with more
than 4,096 frames in use, a rollback journal that is not finished, or a
store that changed during all three tries. SQLite starts a log again at the
top of its file and keeps the file's length, so the frames that an earlier
log left in the file do not count for that limit. Work on pages that a
reading already holds is charged to the 4 MiB like a fetch.

The name of a store or of a log must be the regular file itself. A link in
that place is refused, also one that leads to another file in the same
directory. The same holds for a Claude transcript and a Codex rollout.

A defect in a reader does not stop the server. If the reader of one session
fails, that session shows unknown with the reason "Context reader failed on
this session" and the other sessions are still read. A fault that the Go
runtime raised is named in the reason (for example an index that is out of
range); it holds numbers and type names only. Any other failure value stays
unread, so no transcript text can leave through it. This applies to the
readers of all three harnesses.

## What a session was asked

A session that reports no task text still has a prompt. On 2026-11-29 the
owner allowed the page to show its first line. The landing page shows it
under "Working on" when the session reported no task text and holds no
request. A campaign page shows it in the member's row, as "Newest typed
prompt" or "Started by an agent message", when the session reported no task
text.

Claude Code, Codex and Antigravity each keep a history file of the prompts
that were typed into them, one JSON record per line, with the client's own
session ID. The server reads these files. It reads no transcript for this.

| Client | File | Record |
| --- | --- | --- |
| Claude Code | `history.jsonl` in the session's configuration directory | `sessionId`, `display`, `timestamp` in milliseconds |
| Codex | `history.jsonl` in the session's configuration directory | `session_id`, `text`, `ts` in seconds |
| Antigravity | `history.jsonl` in the client's directory (`agy_home` of the binding, else `~/.gemini/antigravity-cli`) | `conversationId`, `display`, `timestamp` in milliseconds |

For each live session the reader takes the newest record of that session from
the last 4 MiB of the file. From the record it takes the first line that puts
something on the page, cut at 240 characters. A line ends at a line feed, a
carriage return, a vertical tab, a form feed, a next-line character, a line
separator or a paragraph separator. A line of white space, of marks that only
combine with another character, or of characters that are drawn as a blank is
passed over. Control and format characters are removed and a run of white
space becomes one space, so an escape sequence or a direction override in a
prompt cannot change how the row looks. The page shows the line, its time,
and a mark when the prompt goes on. When the newest line is shorter than 24
characters ("fix it"), the newest earlier line of 24 characters or more is
shown too; both lengths are those of the line as it was typed, before
anything is hidden. A slash command with no argument is passed over. The text of a
record of a session that is not live is not decoded.

Text that looks like a credential is replaced by `[hidden]` before the line
is cut:

- the fixed beginnings of common service tokens, a signed web token and a
  private key header;
- the value after a name, with `=` or `:` between them, when the name holds
  `password`, `passwd`, `passphrase`, `pwd`, `secret`, `token`, `credential`
  or `apikey`, or is or ends in `key` or `pw` (`DB_PASSWORD=`, `"token":`,
  `api_key =`);
- the value of a flag such as `--password`, `--token` or `--key`, when the
  dash begins a word; the value after `Authorization:` with the scheme
  `Basic`, `Bearer`, `Token` or `Digest`, and after `Bearer`; and the
  password after `-u user:` or `--user user:`;
- the password in an address of the form `scheme://user:password@host`, and
  a name of 16 or more characters in the user's place;
- any unbroken run of 20 or more letters and digits with at least two of
  each (a key or a hash), and any run of 32 or more base64 characters that
  holds a `+`, two digits, two capitals and two small letters. Every other
  character ends a run of the first kind, so an identifier in parts (a UUID,
  a branch name, `name=value`) stays, and so does a path.

This is a guard and not a proof. A secret in another shape is shown as it
was typed: a passphrase of several words, a short password with no name
before it, a `name=value` pair whose name is not in the list. The rules also
hide text that is no secret, such as a full commit hash, a digest, or the
word after `token:`. On the owner's host on
2026-11-29 they changed about 6 in 100 of the first lines in the history
files. Only the first 2,048 characters of a line are cleaned and searched;
what could be a piece of a credential at that limit is dropped, and nothing
after it is given.

The line is shown and not kept. It goes to the page in the `prompt`
observation (`GET /api/swarm/panes`, and the `prompt` event of a stream),
which only a signed-in page gets. The server reads the files only while a
page is open and keeps the lines only in its own memory. When the last page
has gone (its stream has ended, or 20 seconds have passed since its last
request), the server drops the observation and what the reader kept, so a
later page gets nothing that an earlier page left. The server writes a line
to no store, log or event, and no agent gets it from Cairn.

A history file is opened as a transcript is: inside the client's directory,
read-only, with no link followed, and only when it is a regular file of this
user. A reading counts when the file is the same after it as before it;
else it is taken again, up to three times. Antigravity rewrites its file in
place, so its reading also needs the file to have been at rest for 2
seconds. A reading that a client wrote under is not used. The lines of the
last reading at rest stay, and a session without one has the reason "Prompt
history changed while it was read" until the next observation.

A session with no line has a reason in `unknown`, and the page gives the
reason as the title of "nothing reported":

- "No typed prompt in the client's prompt history": nobody typed a prompt
  into this session, or its newest record is older than the last 4 MiB
  (Antigravity keeps only its newest 2,000 records). For an Antigravity
  session this also means that no agent message began its conversation.
- "Harness keeps no prompt history that this reader reads": Hermes and
  OpenCode.
- "Session does not name its client's directory", "The client has no prompt
  history file", "Prompt history could not be opened read-only", "Prompt
  history is not a regular file of this user", "Prompt history could not be
  read", "Prompt history changed while it was read", "Prompt read canceled".
- "Prompt reader failed on this history file": a defect in the reader. It is
  contained as a defect in a window reader is, and the sessions of the other
  clients are still read.

A session that does not run on this host has no line and no reason.

### Antigravity conversations that an agent started

An Antigravity agent can start other conversations and give each its work in
an agent message. Cairn registers each such conversation as a session. Nobody
types into it, so no history file has a record of it. For an Antigravity
session with no typed prompt the reader takes how the conversation began from
its conversation store, the SQLite file that also gives the context fill
([Antigravity sessions](#antigravity-sessions)). It reads the store in the
same way: read-only, with no lock, inside the 4 MiB limit of a reading, and
only as a state that did not change during the read.

The reader looks at the rows 0 to 3 of the `steps` table and stops at a step
that a user typed. From the first system-message step that carries an agent
message (in `step_payload`: member 114 `system_message`, field 4
`agent_message`) it takes three things: the sender (field 3, a conversation
ID), the content up to its first line break (field 4, at most 1,024 bytes),
and the time of the step. SQLite keeps the first part of a row on the page
of the rows around it, so a reading fetches that page with what it holds of
the rows 0 to 3, text included; the reader decodes only the three things
named here from it and keeps nothing else. Past that first part, on overflow
pages, it fetches only chain pointers, field tags, lengths, the sender and at
most 1,024 bytes of the content. A message that begins with empty lines gives
its first line with something in it. The line is cleaned, searched for
credentials and cut like a typed line.

The page shows the line as "started by an agent message", with the time of
the step, and with the sender's label when the sending conversation is a live
session of this host (`from`). The store of a session that has a typed prompt
is not opened for this. A start that was read is kept in the server's memory
for that store file, because later saves do not change the first rows; a
store that gave no start is read again when it or its log changes.

When the store cannot be read, the session's reason is one of the reasons of
the fill reading, or "Antigravity step record has an unsupported encoding",
or "Conversation start reader failed on this session" (a defect in the
reader, contained like the others).

`cairn swarm serve --prompt-lines=false` turns the reading off. A campaign
page then marks "Prompt history" as unavailable in its status line, and every
page shows what it showed before.

## Plane

Plane stays the tracker of record. The page shows no Plane status. An
identifier such as `CAIRN-829` in a ledger item or a task summary becomes a
link when the server is started with `--plane-url`, for example
`--plane-url 'https://plane.example/WORKSPACE/browse/{id}/'`. Without the
flag the identifier is plain text.

## Other routes

All routes answer JSON. An error is `{"error": "...", "code": "..."}` with the
store's refusal code.

| Route | Purpose |
| --- | --- |
| `GET /api/auth/session` | `{"authenticated": bool, "csrf_token": "...", "collection": "...", "plane_url": "..."}`. The last three only when signed in. |
| `POST /api/auth/login` | Body `{"token": "..."}`. Sets the session cookie. |
| `POST /api/auth/logout` | Ends the session. |
| `GET /api/swarm/plant` | Shared census and latest store and pane observations. |
| `GET /api/swarm/plant/heartbeat?stream=KEY` | Acknowledges the Plant stream for the signed-in browser session. |
| `GET /api/swarm/landing` | Active campaigns, online sessions in no campaign with the detail of a member (`agents`, `flow`, `context_room`, `last_sent`), the newest messages that no active campaign claims, and the owner attention rows that belong to no campaign (`cairn.swarm-landing/1`). |
| `GET /api/swarm/campaign?campaign=NAME` | One snapshot, without a stream. |
| `GET /api/swarm/panes` | The current pane observation, context-window observation and prompt observation (`{"herdr": ..., "window": ..., "prompt": ...}`), for a page with no stream open. Each request keeps the readers running for 20 seconds and waits up to 5 seconds for an observation that is not stale. |
| `GET /api/swarm/event?campaign=NAME&event_id=UUID` | One event with its deliveries and note body, read when the owner opens it. |

## Operator actions

The signed-in browser uses the listener's local operator channel. The listener
sets the collection at startup, and its Store channel supplies the operator
principal. Every
`POST` carries the session's CSRF token and a JSON object with `campaign` and
a canonical `request_id` UUID. A retry of a committed request uses the same
UUID and the same fields. Reusing that UUID with a different intent returns
`IDEMPOTENCY_CONFLICT`. The server rejects unknown fields.
Acknowledge and Event detail accept an empty `campaign`, which selects the
landing page. Send, Cancel delivery, Cancel wait and Cancel preview require a
campaign name.
An unknown campaign returns HTTP 404 with `NOT_FOUND` and the message
“team campaign not found” on every route. The server resolves the campaign
before looking up the requested target.

| Route | Other request fields | Successful reply |
| --- | --- | --- |
| `POST /api/swarm/action/send` | `to` (current campaign principal), `kind` (`request` or `notice`), `summary`, `body`. Notices require `action` (`none`, `review` or `decide`) and may carry a `supersedes` key. | `{event, deliveries}`. The store commits one shareable source with the event. |
| `POST /api/swarm/action/acknowledge` | `delivery_id` (the operator's expected delivery). | `{delivery}`, with `delivery: null` when the inbox is empty. The server claims and completes the oldest eligible delivery in one transaction. |
| `GET /api/swarm/action/cancel-preview` | Query `campaign`, `delivery_id`. | `SwarmCancelPreview` (`cairn.swarm-cancel-preview/1`), with an opaque `preview_token` for confirmation. It gives the recipient, sibling deliveries, refusal if any, direct-reply waits and, for a grouped request, the group state, reply count, whether this delivery's reply counts and closure waits. Waits appear while their state is `waiting`. Each lookup reports `found`, `empty` or `unavailable`. For an unavailable lookup the browser receives a fixed message and the server log records the diagnostic. |
| `POST /api/swarm/action/cancel-delivery` | `delivery_id`, `reason` (8–4000 characters), `preview_token` from the preview. | `{outcome, delivery, detail?}`. The outcome is `cancelled`, `cancel_pending` while a supported native turn still has an open delivery, or `already_terminal` when the delivery reached another terminal outcome first. The reply includes the current delivery. |
| `POST /api/swarm/action/cancel-wait` | `wait_id`, `expected_owner` (the wait owner shown in the view). | `{outcome: "cancelled", wait}` with the resolved wait. |
| `GET /api/swarm/event` | Query `campaign`, `event_id`. | `{event, deliveries, body?, body_truncated?, body_unavailable?}`. Returns the exact referenced version up to 16 KiB of UTF-8, with `body_truncated: true` when cut. Every reply has either `body` or `body_unavailable`. |

Event detail uses the same read rule on campaign pages and landing. The event
must be in the page's log or have a pending or leased operator delivery owned
by that page. Log attribution can make an event readable on a second page.
An event outside both parts of the page's scope returns the same `NOT_FOUND`
as an unknown event ID.

Sending requires an active campaign. Both the chosen address and the
resolved destination must be its current root, an active member, or a role
address of that campaign. Historic principals remain in the log. A
supersession replaces eligible notices from the same publisher and recipient
only when every affected notice belongs to a campaign event. Otherwise the
whole send is refused with `AUTHORITY_DENIED` and the message “this notice
cannot replace an earlier one from this page”.

Delivery cancellation and preview require a campaign consumer. The delivery
must belong to a campaign event or be live for an active member. Siblings in
a preview give context about a shared event. Wait cancellation requires a
waiting state and a campaign owner. A wait can be visible through its
dependency even when that owner is outside the campaign. The flow marks
scope on each delivery and waiting wait so the page offers cancellation
only where this campaign can act. The preview rechecks current state. An out-of-scope
target and an unknown ID both return `NOT_FOUND` before confirmation fields
are checked. A matching committed cancellation receipt can read back its
terminal result if the recipient or wait owner still passes campaign scope.

Acknowledge uses collection-wide claim order and the same owner-page rule as
`inbox_head` in Needs You. An active campaign named by
routing takes priority over the publisher's current active campaign. With
neither, the owner is landing (`campaign: ""`). Closed campaigns cannot
acknowledge operator deliveries. A wrong inbox head or a request from the
wrong page returns HTTP 409 with
`{error, code: "VERSION_CONFLICT", expected, oldest}`. The oldest delivery
is unchanged. `oldest` is null on landing or when the expected delivery or
inbox head belongs to another page. A live manual lease is refused
with `UNSUPPORTED_CONTROL`. The preview token binds
the recipient, siblings, group reply counts, wait lookup statuses, and the
ID, owner, predicate and dependency of each listed wait. When those facts
change, HTTP 409 returns
`{error, code: "VERSION_CONFLICT", preview}` with a fresh token. If the
eligible wait's owner changed, HTTP 409 returns
`{error, code: "VERSION_CONFLICT", wait}`. A conflict leaves the target
untouched, and the browser asks for confirmation again.

A delivery cancellation changes one delivery. Siblings and replies that
already count in a response group keep their stored state. A wait on the
request or group keeps its own deadline. The next live snapshot reflects the
action. A published delivery appears as sent and not yet seen until the
recipient claims it.

## Run it as a user unit

The view is meant to be up without a manual start. Install the unit from
`integrations/systemd/cairn-swarm.service`:

```sh
install -m 0644 integrations/systemd/cairn-swarm.service "$HOME/.config/systemd/user/cairn-swarm.service"
systemctl --user daemon-reload
systemctl --user enable --now cairn-swarm.service
systemctl --user status cairn-swarm.service
cairn swarm url
```

The unit serves the collection `%h/git/cairn` on port 8087. To change a flag,
for example to add `--plane-url`, put a drop-in beside it that clears and
replaces `ExecStart`:

```sh
mkdir -p "$HOME/.config/systemd/user/cairn-swarm.service.d"
printf '%s\n' '[Service]' 'ExecStart=' \
  "ExecStart=%h/.local/bin/cairn swarm serve --collection %h/git/cairn --plane-url https://plane.example/WORKSPACE/browse/{id}/" \
  > "$HOME/.config/systemd/user/cairn-swarm.service.d/flags.conf"
systemctl --user daemon-reload
systemctl --user restart cairn-swarm.service
```

A unit that reads the store needs the same `CAIRN_DATABASE_URL` as the API
unit when the store is not at the default socket.

The unit starts after `cairn-store.service`, the managed local store. A host
whose store is a system PostgreSQL has no such unit, and systemd refuses to
start a unit that requires a missing one. A drop-in cannot remove a
dependency, so on such a host install the unit without those two lines and
give it the database in a drop-in:

```sh
sed -e '/^Requires=cairn-store\.service$/d' -e '/^After=cairn-store\.service$/d' \
  integrations/systemd/cairn-swarm.service > "$HOME/.config/systemd/user/cairn-swarm.service"
mkdir -p "$HOME/.config/systemd/user/cairn-swarm.service.d"
printf '%s\n' '[Service]' \
  'Environment="CAIRN_DATABASE_URL=host=/var/run/postgresql port=5432 dbname=cairn sslmode=disable"' \
  > "$HOME/.config/systemd/user/cairn-swarm.service.d/50-managed-database.conf"
systemctl --user daemon-reload
```

## Turn it off

```sh
systemctl --user disable --now cairn-swarm.service
```

Stopping the server changes nothing in the store and nothing for any agent.
To turn off only the prompt line, add `--prompt-lines=false` to `ExecStart`
in a drop-in as shown above and restart the unit.
Delete the token file to make every earlier login link useless; the next
start creates a new token:

```sh
rm "$HOME/.local/share/cairn/swarm-view.token"
```
