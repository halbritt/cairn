# Swarm view

Plant opens at `/` with a census of online sessions in the collection.
Choose a Line for assignments and messages, or a Station for one agent's
queue, context and available actions. Needs you lists work the owner can
advance. Capacity shows context room, and Shift activity shows what happened
during the selected period. [Memories](#memories) lets you read the notes
that agents saved in this collection. See
[decision 0022](decisions/0022-kernel-boundary-and-swarm-view.md) and
[decision 0025](decisions/0025-swarm-view-factory-and-host-reads.md) for the
design decisions and boundary rules.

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
| `--board-url TEMPLATE` | Address of a board question card, with `{id}` in its path. Optional. |
| `--plane-url TEMPLATE` | Address of a tracker item, with `{id}` for the identifier. Optional. |
| `--prompt-lines=false` | Do not read the clients' prompt histories for [what a session was asked](#what-a-session-was-asked). Default: read them. |
| `--usage-url URL` | Loopback address of the host's quota observations. Optional; see [Quota and tokens](#quota-and-tokens). |
| `--tokens-url URL` | Loopback address of the host's token counts. Optional. |
| `--subscriptions PATH` | File that maps each binding to a subscription. Optional. |
| `--usage-page-url URL` | Address of the host's page with the detail of quota, for a link on Capacity. Optional. |
| `--tokens-page-url URL` | Address of the host's page with the detail of token use, for a link on Capacity. Optional. |
| `--tailnet-socket PATH` | Unix socket of the [tailnet address](#tailnet-address). Optional; needs the three flags below. |
| `--tailnet-origin URL` | The page's `https` address on the tailnet, with no path. |
| `--tailnet-login LOGIN` | The one tailnet login that may open the page at that address. |
| `--tailnet-clients PATH` | File that lists the tailnet addresses of the devices that may open it. |
| `--public-socket PATH` | Unix socket of the [public address](#public-address). Optional; needs `--public-origin`. |
| `--public-origin URL` | The page's public `https` address, with no port and no path. |
| `--public-token-file PATH` | Sign-in token file of the public address. Default `swarm-public.token` in the Cairn state directory. |
| `--access-team URL` | Optional Cloudflare Access in front of the public address: the team address, `https://TEAM.cloudflareaccess.com`. Needs the two flags below. |
| `--access-aud TAG` | The Application Audience (AUD) tag of the Access application. |
| `--access-email EMAIL` | The one email address that Access must state. |

The server opens the store with the local operator channel, as other operator
commands do. It needs schema version 98 or later: Shift activity reads the
ledger's transition journal (097) and the landing notices (098).
Memories requires the current source view added in schema version 103.

## Access

- The listener is loopback only. A request whose `Host` is not
  `127.0.0.1:PORT` or `localhost:PORT` is refused, and so is an `Origin` other
  than the page's own. The optional [tailnet address](#tailnet-address) and
  [public address](#public-address) are further doors with their own rules.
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

Exposure beyond loopback is an owner decision. Two forms are provided. This
one is an address on the owner's tailnet behind Tailscale Serve, by the
owner's decision of 2026-11-28; the other is the
[public address](#public-address). The server itself still listens on no network address. It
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

### Public address

A second form of exposure, also by the owner's decision (2026-12-02): a
public host name behind a Cloudflare Tunnel.

```sh
cairn swarm serve --collection REPO \
  --public-socket "$XDG_RUNTIME_DIR/cairn-swarm/public.sock" \
  --public-origin https://swarm.example.org
cairn swarm url --public-origin https://swarm.example.org   # the sign-in link
```

cloudflared proxies the host name to the socket (`service:
unix:/run/user/UID/cairn-swarm/public.sock`).

- A browser signs in with the token of `--public-token-file`, which the
  server creates with mode 0600 on first start. The loopback token is never
  accepted there, nor the public token at the loopback door, and the server
  refuses to start when both files hold the same token. There is no sign-in
  without the token. A refused token answers after one second.
- The sign-in link carries the token in the URL fragment, which the browser
  never sends; the page removes it from the address bar. To revoke every
  device, delete the token file and restart the service; then make a new link.
- The request must be addressed to the `--public-origin` host, and a request
  with an `Origin` must come from that origin; a GET or HEAD may state none.
- The socket follows the rules of the tailnet socket: an owner-only directory,
  mode 0600, one server. cloudflared runs as root and reaches it.
- The session cookie is `__Host-cairn_swarm_PORT_public`, Secure, and is good
  only at this door. The page offers the same reads and actions as at the
  other doors.

With `--access-team`, `--access-aud` and `--access-email`, Cloudflare Access
guards the host name as well, and the door also verifies the Access token on
every request (`Cf-Access-Jwt-Assertion`): RS256 signature against the keys
that the team publishes at `/cdn-cgi/access/certs`, the issuer, the audience,
type `app`, the expiry, and the email (ASCII only, compared without case). A
missing, extra or failed token answers 403; the header alone is never
trusted. The published keys are cached for an hour and not used after 24
hours without a successful read; an unknown key reads them again at most once
a minute, or after five seconds when the last read failed. The page token is
still needed to sign in. An open stream is checked again with each heartbeat,
within 30 seconds.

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
The browser requests `windows=changes` on its stream. The first tick carries
the window source, and later ticks carry it when its status or dates change.
Clients that omit the parameter receive the full tick. A keep-alive only
confirms the connection. **Sources** gives the last reading
of the store and panes separately. A failed pane read falls back to reported
busy or idle and store-derived stalls. A failed store read dates the last good
census. Plant and Needs you share the context-window reader at a one-minute
interval. Line, Station and Capacity use its normal 15-second interval.

Each client resumes from its own cursor, up to 300 revisions within a store
generation. A full client queue closes its stream. The browser acknowledges
keep-alives; the server drops an unresponsive browser after 30 seconds and
cancels its scope two seconds after the last subscriber leaves.

### Line

Choose a campaign or project on Plant to see its agents. Both
`/?campaign=NAME` and `/classic?campaign=NAME` redirect to that campaign's
Line. A bookmark for `/classic` redirects to Plant. A sign-in token in the
fragment works at either bookmark.

Campaign lines show the ledger's assignment counts and open gates. An owner
gate links to its row in **Needs you**. Expand the offline count for roles and
last-seen times. An offline member that still has something open (a held
delivery, a pending queue or a member waiting on it) stays outside that fold,
marked offline, with its open items and no actions. The fold stays as you
left it while the page updates. Project lines group online sessions outside
active campaigns.

The campaign Line's **Campaign tickets** board groups cards by ledger status:
Planned, Dispatched, In progress, Review, and Closed. A dispatched ticket has
been sent; its holder may still need to start the work. Each card shows its
key, outcome and next owner. Expand it for acceptance criteria and available
evidence and delivery references. Closed cards show the last owner and final
disposition. The three most recently updated closed cards are visible first.
**Earlier closed** opens the rest. The lanes stack on phones.

Below the tickets, **Deliverables** lists exactly the completed assignments
whose single result was marked `deliverable` (at `ledger complete` with
`--item-result-role deliverable`, by `ledger set --result-role`, or confirmed
at `ticket close --result-role`). Unmarked results default to `evidence` and
never appear there. Each deliverable shows its title, owner (linked to its
Station) and completion time from the ledger transition journal. Use the
evidence buttons to read eligible source and result versions in the Line
reader. Expand the card for the exact record, event and delivery references.
The reader verifies that the reference still belongs to a completed
deliverable on the current campaign Line. An ineligible reference reads
**Unavailable**. Campaigns
with nothing marked show only the empty section; acceptance and status
semantics are unchanged.

Above the agents, a line names the online agents whose context room cannot
be judged: no fill is known, or a token count has no window size. Their rows
carry the mark "Context room cannot be judged", and a count without a window
size reads "N tokens used" beside "window size not known". Stopped and
offline members are not counted. The 90% rule itself is unchanged.
A window size that a stated rule gives (see [Window size](#window-size))
reads "window size assumed" on Line, with the rule as its title, and on the
risk rows of Capacity; Station states the rule, or that the size is the
session's own. A measured fill reads "N% · X of Y tokens" on Line and
Station, with the time of the measurement and the store that it came from.
A stopped member's offline row keeps the last figure that the window
reader still reports for it, plain: no meter, no mark and no count. Nothing
is read for a stopped session, and the figure goes when the reader drops it.
When the session's store keeps no compaction count (Hermes, OpenCode),
Line, Station and Capacity say "compactions unknown" rather than 0, unless
Cairn's own records hold a count. An OpenCode session has a token count but
no window size (see [OpenCode sessions](#opencode-sessions)): Line shows the
count with "window size not known" and the reader's `window_rule` as its
title, and Station states the rule. A reader refusal shows as one of a fixed
set of reasons (harness has no supported window measurement, no recent usage
record, no current session record, session store not readable); any other
text reads "Window reader unavailable".

**Works on** shows the agent's open assignment in this campaign, reported task,
first eligible prompt line, held request summary or last sent message summary,
in that order. Line and Station keep the **Reported task** beside a
**Campaign assignment** when both exist. Without either they say **No task
reported**, even if a prompt or message is available. **Campaign ledger**
shows only the counts from the last sync if it was for this campaign. Earlier
versions overwrote reports with those counts. The view skips that legacy
summary format as task text. A session can report its task again with
`cairn agents context`. Agent-origin starts carry the label **Started by an
agent message**. Context measurements older than a day are marked historic.

The inbox, outstanding replies and registered waits appear separately. A
group lists its admitted recipients who have yet to reply, including cancelled
deliveries. Late, duplicate and unmatched replies have separate counts.
Below the agents, the message pane shows the newest 30 envelopes. The request
list includes open requests and the latest 20 other response groups.

The Line snapshot and stream use `GET /api/swarm/line?id=ID` and
`GET /api/swarm/line/stream?id=ID`. The ID comes from the Plant census.
Tabs on the same line share a read-only store snapshot and host observations.

- **Campaign event attribution and cursor:** `agent_event.position` is
  commit-ordered under the `agent-events:<repo>` transaction advisory lock. An
  event belongs to a campaign's flow when its publisher or one of its delivery
  consumers is a campaign member (active or inactive) or `routing_info` names
  the campaign, created after the campaign started; the ledger journal link is
  an annotation rather than a filter. Reconnects resume from the last event
  position within the same collection, campaign, and restore generation; a
  membership change triggers a resync marker so the browser reloads the window
  (`SwarmFlowEventWindow = 300`).
- **Line message and deliverable reads, and lead send:** `GET /api/swarm/line/message` reads one
  visible envelope's body or an eligible deliverable's source/result version
  (up to 16 KiB) in the line's scope. On a campaign
  line with an online lead, `POST /api/swarm/line/action/send` sends a request
  or notice to the campaign's role address (`role/<campaign>/root` or lead)
  after re-checking the lead's online execution under the commit gate.

### Agents

Open `/agents` for the directory of online agents. Each entry names the
agent's line, model, harness, host and Herdr pane, and links to its Station,
its inbox and the message control of its Station. A value that no source
reported reads "Not reported". A pane reads "No matching pane" when the pane
reader is live and found none, and "Not readable" when the reader is not
live. The directory lists exactly the agents of the Plant census, so both
show the same count; while the census is not valid it lists nobody.

The harness on these screens is the one that the session registered in its
metadata (`metadata.harness` of the agent session, read in
`core/swarm_plant.go` and `core/swarm_view.go`). It is separate from the
harness label of a client observation, which a CLI call reports per call as
`unknown` (CAIRN-849).

The search matches the ID, line, model, harness, host, pane and state, and
the address keeps the search text. A search for the ID of an agent that is
not online offers the record of that agent.

Every agent ID that a screen shows is a link to that agent's Station. An ID
inside another link, inside a control or in the heading of the agent's own
screen stays text.

### Station

Follow [Swarm navigation](guides/swarm-navigation.md) to look up an agent by
its display name, UUID or project.

Choose an agent ID on any screen to open its Station at `/agent/agent-N`. The
page shows the source of its task, its held and queued deliveries, outstanding
requests, registered waits, context measurement and recent message envelopes.
Choose **Read this message** to open one body. Closing the reader, losing the
stream or signing out clears the body. When Herdr supplies both numbers,
Station names the workspace and tab alongside their labels. **Agent** also
names the project, model, harness, host and, when it is known, the address of
the Herdr pane. **Inspect inbox** moves to the holds and the queue, and
**Message** to the actions.

For a session that is stopped or offline, the same address shows its record:
the last identity that the session reported, when it was last seen, and its
inbox. The inbox lists held and queued deliveries and the newest 20 ended
ones with sender, state and age. Select **Read this message** to open a body. A delivery that an
online agent waits on is marked; it is what keeps the row of that inbox in
the current list of **Needs you**. A pending request also offers **Cancel this request**. **Inspect inbox** on a "Stopped" row of
Needs you opens this record.

You can cancel one pending request for any recipient, in a campaign or not,
online or stopped. The detail of a "Stopped" row lists the pending requests
of that inbox, and the record and the Station offer the same control. It is
the operator work-cancel (code `operator_cancelled`) on exactly that
delivery, after a preview that names the recipient, the other deliveries of
the request and the state of its group. Facts that changed since the
preview give a fresh preview to confirm; a delivery that a lease or a turn
holds is unavailable with that reason; an ended one reads "already ended".
Notices and the rest of the inbox are not touched: the stopped-inbox
recovery that ends every open delivery is a different operation. The
cancelled request then reads "cancelled by the owner". When it was the only
thing an online agent waited on, the inbox's row moves to Standing rows;
while two or more stopped inboxes are waited on they share one group row,
which stays current until none of them is. The routes are
`GET /api/swarm/needs/cancel-preview` and `POST /api/swarm/needs/cancel`
(row key, delivery, stream and window), and
`/api/swarm/station/action/cancel-request-preview` and `cancel-request` on
the record.

Every online agent can receive a request or notice from its Station, in a
campaign or not ([decision 0025](decisions/0025-swarm-view-factory-and-host-reads.md)). Each
notice sent from Station gets its own replacement key. **Replace my earlier
notice** selects a pending notice you sent directly to this agent; it never
replaces a notice to another agent or one from another sender. Cancellation
requires a preview of the exact delivery or an owned wait. A changed delivery
preview requires a new confirmation.

**Action freshness and projection guards:** State-changing writes and previews
require an active stream for the matching scope and cursor (`window/revision`),
a healthy live store observation at most 10 seconds old, and a stream heartbeat
within 30 seconds. Agent-targeting writes (`send`, `replace`, `cancel`,
`reply`) also require a valid Plant census; reading a single message and
acknowledging an operator inbox delivery require only a healthy live store read.
Snapshot and stream routes enforce per-route field lists: raw message bodies
are read only on demand (up to 16 KiB) via the scoped message endpoints,
private Council sessions are excluded at read, and fields containing
credential- or secret-shaped values are omitted whole as `withheld` (`Text withheld` / `Task withheld`) rather than masked in place.

For an agent in no campaign, the store scopes each write to that one session.
Under the collection lock it checks that the session is still online at the
execution the page showed, and still in no campaign. A session that stopped,
restarted or joined a campaign is refused; read the Station again. A
control the server would refuse shows as unavailable with its reason:
**Already ended** with the final state, **Held by** the agent that holds the
delivery, or the owner of a wait that is not this agent's.

**Requests to you** lists this agent's open requests in your inbox, each with
its own **Reply**. A reply is one response that names the request as its
cause and keeps its correlation, so a waiting sender resumes and a response
group counts it. It does not settle your delivery: the row reads "replied,
not yet acknowledged" until you acknowledge it in inbox order. Reply is
unavailable once the request has your reply or has closed (its delivery
ended, its group closed, or its admission or task deadline passed).

### Needs you

Plant previews up to three active decisions on desktop, or two on a phone, alongside the full unresolved count. The link below opens **Needs you** at `/needs` for the full queue, and Plant links to **Inbox and maintenance** (`/needs#desk-maintenance`) for operational rows. An open board question or owner decision remains eligible in the decision queue until its cause clears, ordered as described under [Decisions and commitments](#decisions-and-commitments). A ledger decision that you own reads "waiting on decision from owner" on Plant, Needs you, Line and the Station of the agent waiting on it. On `/needs`, **Inbox and maintenance** separates maintenance alerts from human decisions and nests **Standing rows** for items off the current maintenance list: decisions owned by a campaign root (which link to the campaign), failed deliveries, expired waits, missed checkpoints, and handoff reminders. A stalled or stopped inbox can enter the current maintenance list when it has a request the operator can cancel. A held request shows who holds it. Open the row to preview cancellation of one delivery. Other maintenance rows move to nested **Standing rows** after 24 hours unless an online agent waits on them. Work for a stopped agent moves there immediately when nobody waits. Every folded row still opens its detail.

**Hide on this browser** applies to non-human maintenance and standing alerts: it
moves the selected alert from the active maintenance or standing lists to **Hidden
on this browser** while preserving Plant's active decision preview and
unresolved count. Under **Hidden on this browser**, open the row and choose
**Restore alert** to bring it back. A different stalled delivery or a change in
group membership appears again. Hiding affects display only.
**Cancel this request** previews the effects of ending one delivery and asks
for a reason before applying the cancellation.

Each row counts distinct online sessions with evidence for that particular
event. A registered wait must belong to the session's current execution.
A direct request needs a causal reply from its recipient to its sender with
the same correlation. The response-group membership records supply the
counted replies for a group. The **Unanswered requests** section on Plant
shows up to five outstanding pairs from online senders, oldest first. The total includes requests from offline and stopped senders.

Failed deliveries with the same code, waits on the same dependency, stalls
of the same kind on a line, checkpoints on a line, and stopped-session
inboxes each group by their own type. Choose a group to inspect its members.
On a phone the detail opens as a dialog. Escape or **Close** returns to the
row. When the cause clears during an update, the detail says it has cleared.

Board questions name the board as the place to answer. With a checked
`--board-url` template containing `{id}` in its path, a question with a
known card ID links there. The fallback reads “Answer on the board at home.”
Remove the flag to use this fallback for every question.

The board reads the agent-board topic with its own position cursor. Its
72-hour cap starts when it builds a card, which Cairn cannot date from a
subscriber's delivery receipt. For a request with a known lifetime, Cairn
uses the nonzero absolute expiry or publication plus the declared TTL
(24 hours by default) as its latest possible expiry. With a lifetime over
72 hours the page omits the exact expiry. A delayed poll can therefore keep
a question visible after day three, and Cairn can keep it longer than the
board. If the source is unavailable or the lifetime has no reliable upper
bound, the row has no time cutoff. A reply clears the question. A confirmed
later card in the same sender's slot replaces a known slot even if the newer
card already expired. An invalid or uncertain card cannot replace one.
The read examines unanswered topic requests and possible later replacements
for those senders. Its cost grows with that history. The snapshot drops
expired questions and contains no card bodies.

A "Sent to you" row names its sender by label, also after the sender's
session stopped, and what the message is about: its own summary, or, for a
reply without one, the summary of your own direct request that it answers.
The summary is read only for a direct delivery whose source you may read,
never for a topic, the board or an event that this address may not show,
and never as a message body. Plant's preview leaves it out.

**Read message** reads one open delivery in the signed-in operator's inbox.
The browser discards its body on close, sign-out and session loss.
**Reply** answers a request in your inbox with one response that names it as
the cause. **Acknowledge** completes only the oldest eligible delivery. A
live lease skips that delivery until the lease ends. Sending a reply leaves
the original delivery in place; its row reads "replied, not yet acknowledged"
until it is acknowledged. Acknowledging requires a healthy store read in the current
Needs you connection, even when the census or pane reader has failed.

Background tabs release their live connections. With five Swarm views already
streaming over HTTP/1, another visible view shows a snapshot and retries until
a connection opens. Controls that need a live read become available when it
reconnects.

The Plant and Needs you streams share the store observation. The list is at
`GET /api/swarm/needs`, its stream at `GET /api/swarm/needs/stream`, and
its selected row at `GET /api/swarm/needs/detail?key=TYPE:ID`. A message
body is read separately at `GET /api/swarm/needs/message?key=sent:DELIVERY_ID`.
Acknowledging uses `POST /api/swarm/needs/acknowledge` with the session's
CSRF token, row key, request UUID, stream ID and window. The transaction
checks the restore generation, operator principal and expected inbox head.
`POST /api/swarm/needs/reply` takes the same fields plus `summary` and
`body`. A retry with the same request UUID returns the first response; a
second reply to the same request, or a reply to a closed request, is refused
with `VERSION_CONFLICT`.

#### Scoped decisions

A request in your inbox can also be answered with a decision instead of a
message. In the reply form, choose **A decision**, then `accept`, `revise` or
`defer`, and optionally a one-line reason of up to 280 characters. A
`revise` decision needs a reason. Characters are Unicode code points, so an
emoji counts once. The form shows the count as you type. It never shortens
the reason: an over-long reason is refused at review, unchanged. A reason
has no control characters and no line or paragraph separator (U+2028,
U+2029). The store applies the same rules. The reply detail's `reply.decision` names
the request event, its revision (the record version the request carries) and
the allowed choices. The page shows these values, and the store checks them
again on every send.

To send a decision, `POST /api/swarm/needs/reply` takes `decision` instead of
`summary` and `body`:
`{"choice":"accept","reason":"...","request_event_id":"...","revision":1}`.
The store accepts it only from the signed-in operator, for the delivery
named by `key`. The decision must name that delivery's request event and
revision, and the request must still be open with no reply from you. A
decision meant for another request (for example, an earlier identical
prompt) or another revision is refused with `VERSION_CONFLICT`. An
out-of-set choice, a malformed reason, missing fields, or free text sent
alongside a decision is refused with `INVALID_REQUEST`.

Retrying a send with the same request UUID returns the first result. This
covers a response lost in transit. The same request UUID with a different
choice is refused with `IDEMPOTENCY_CONFLICT`. A new request UUID is refused
because the request already has your reply.

The store writes a decision as an ordinary reply. Its summary is
`Decision: CHOICE`. Its body states the choice, the reason, the request and
revision, and that the decision starts no action and grants no authority.
Clients that read plain replies need no change. Like any reply, it names the
request as its cause and leaves your delivery in the inbox until you
acknowledge it. A recorded decision is evidence for the requester. Any
action that follows needs its own authorization.

#### Decisions and commitments

Plant's `census.needs.decisions` and Needs you's `needs.decisions` describe the
same collection snapshot. An eligible row has `human_decision: true`. Open
ledger decisions owned by the signed-in operator, open board questions with
a resolvable card, and explicit decisions addressed directly to the
operator's inbox qualify. A direct `request` can declare decision intent
with an exact source record of kind `decision` (for example,
`agent send --kind request --source-kind decision`). A direct `decide` event
or notice with action `decide` also qualifies. Routine notices, generic
requests, ended deliveries and requests with a recorded response stay in
the existing inventory as applicable.

`decisions.count` counts stable source rows across the whole snapshot,
including standing rows and rows hidden in the browser. A board question
counts by its board event even if the inbox also holds its delivery.
Ledger item keys and direct delivery keys identify the other rows. Distinct
sources stay separate until a source declares they represent the same
choice. Plant previews up to three active decisions on desktop (two on a phone) alongside the full unresolved `decisions.count`, while Needs you returns all eligible rows.
The earliest declared ledger decision cutoff comes first, followed by
undated decisions. Request reply checkpoints and board expiry describe
their own mechanisms. A decision with no declared cutoff leaves `due_at` empty.

`decisions.coverage` is `partial` when relevant source eligibility cannot
be established or a cached snapshot follows a failed store read. In a
successful partial read the count covers known eligible rows. After a
failed store read the count and rows are last known. The snapshot's
`decisions.read_at` dates its projection and the tick's `db_observed_at`
tracks the latest successful store read. The same containers have
`commitments` from up to six active campaign assignments, with dated items
first. Assignment deadlines apply to the assigned work.

Both snapshots carry the same `decisions.scope` for device-local deferrals and
review history. Its `principal` and `collection` fields are opaque identifiers.
Its `generation` is the store restore generation, including zero on a fresh store.
On `/needs`, filters (`q`, `status`, `owner`, `objective`, `cutoff`) narrow visible
rows while preserving the selected `?row=` URL parameter, device-local deferrals
stay listed under **Deferred** without reducing `decisions.count` and surface
early when a deadline tightens, the decision owner changes, or a check reopens,
and a returning session sees material changes since its saved device checkpoint.
When a refreshed snapshot changes the Plant preview or a main `/needs` list
(`#need-list`, active/standing maintenance, or hidden alerts), keyboard focus
restores to the same item by its stable row key (`data-need`) and falls back to
the queue link on Plant (or the **Needs you** heading on `/needs`) if the
focused row disappears; the **Deferred** list restores focus by `data-need` when
that row stays present and does not set a vanish fallback.
See [issue evidence](issue-evidence.md) to bind an open direct request to an
artifact revision, operation, postconditions, and independent verifier.

### Capacity

Open `/capacity` for the agents at risk and the distribution of context use.
The screen separates historic measurements and unknowns from current readings.
**Agents by context room** names the agents of each group with the age of
each measurement. An agent that is not known carries the reason, and its last
good measurement when the window reader has failed. Select an agent to see
its Station.

Below the agents at risk, one line gives the usage measure: the subscription
window with the least left, among the windows with a valid fresh reading.
**Quota of each subscription** and **Tokens** follow further down. See
[Quota and tokens](#quota-and-tokens) for what they read and how they fail.

### Shift activity

Open `/shift` for the last eight hours, 24 hours or seven days. Filter the
activity by type. Replies, starts, handoffs and owner writes have dated
sources. Stops and compactions cover reporting harnesses.

- **Completed** and **decided** come from the ledger's transition journal:
  one record for each change of a ledger item's status, written by the store
  itself (migration 097). An assignment that becomes `completed` is one
  completed entry; a decision that becomes `settled` is one decided entry.
  An edit that keeps the status writes nothing; a second real change is a
  second entry. The first record of the journal is the cutover. Before it the
  totals and the end of the list say "not available before" that time, and
  without any record "not available"; never 0.
- **Landed** comes only from the landing notices of `git-land` (see
  [landing notices](git-integration.md#landing-notices)): the project and
  short commit name (`cairn@39a53e6f`) and its first line, and the agent when its session is
  known. Before the first notice it reads "not available".

Plant links to the full list from its recent activity. Its figure counts
replies and starts, and completed, decided and landed once each has a source;
its line below names each type that is not available. The preview on Plant
leaves out ledger text and the owner's writes.

### Memories

[Start Swarm view](#run-it) with the same collection your agents use. Open the
link from `cairn swarm url`, sign in and choose **Memories**. If you're already
signed in, go straight to `/memories`.

The newest notes appear first, 25 at a time. Search for a phrase in the body
or paste an exact record ID. Text search ignores case and treats characters
like `%` and `_` literally. Choose a kind such as **Decision** to narrow the
list. **Reset** clears both filters.

Open a result to read the full text and see its version, date, writer and scope.
**Copy ID** gives you a reference to share with an agent.
If the record changed since the list loaded, choose **Refresh** and open the
new version. On a phone, use **Back to list** to return to your place.

This read-only view shows current records in the server's collection.
It excludes withdrawn notes, agent messages and delivery results. Notes once
marked local can appear on any authorized view after migration 120.
Swarm checks the full text
for sensitive content before showing a preview or counting a match.
Search terms travel in the API request URL, so keep them out of proxy logs.
Browsing does not change memory or determine which notes apply to an agent's
current task.

### Checking the screens on a disposable store

With Python Playwright and its Chromium browser installed, run
`python3 -B scripts/check_swarm_memories.py` for the Memories screen.
It creates a temporary PostgreSQL store, signs in, searches synthetic notes
and checks desktop and phone navigation. Add `--output DIRECTORY` to save
screenshots in a new directory.

`scripts/check_swarm_plant.py` builds its own PostgreSQL database and seeds
its 100-agent fixture from `tests/fixtures/swarm_ui/data.js`. Supply the
observed counts of direct, digest and failed delivery-attempt associations
from the same collection, with failed deliveries counted only in the third
group. For example, this runs the browser checks with the development sample.

```sh
uv run --project "$HOME/git/uipass" --frozen python -B scripts/check_swarm_plant.py \
  --output "$HOME/.cache/plant-browser-check" --attempt-mix 14190 68 151
```

Use a fresh output directory for each run. With `--plans`, the fixture checks
executed SQL plans at three and thirty campaigns, then times the 368-delivery
backlog. Use `--scope-budgets` for the two five-tab AC-98 cases.
With `--performance`, it also runs the Plant traffic cases. PostgreSQL
needs `pg_stat_statements` and `pg_stat_kcache`. The fixture isolates the page
in its own database role with application name `cairn-swarm-plant` and counts
HTTP bytes on each browser's server connections.

## Herdr pane state

The server matches Herdr panes to sessions using the same resolver as inbox
wakeup. Plant uses pane state in its census. Station also shows the workspace
and tab when Herdr supplies their numbers. Host observations stay in memory.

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
measurement in the interval is unknown. Station shows measured Cairn injection when the window fill is unknown.
Capacity counts a session at risk when a current measurement reaches 90%.

The transcript reader inspects up to the last 2 MiB. For a longer transcript,
`compactions_partial` is true and the count covers only markers in that tail.
The page also shows the store’s recorded compaction count and time when available.

### Window size

Each reading says where its window size came from in `window_source`, and
`window_rule` names the rule that gave it, or why no size is known.

| `window_source` | Meaning |
| --- | --- |
| `session` | The session's own record: `model_context_window` of a Codex rollout, `max_context_tokens` of an Agy request, `_context_route.context_length` of a Hermes session row, or `context_window.context_window_size` on a Claude usage record. |
| `assumed` | Claude: a stated rule over the model and the fill. |
| none | No source gives the size. The page shows tokens without a percentage, and the session is not judged. |

A Claude transcript names the model but not the window, because Claude Code
decides the window per session. The reader reads nothing else of the host
for it: no process arguments, environment or settings. The model and the
window come from the newest usage record alone; a record whose model is
missing or not a model ID leaves both unknown. When that record carries
`context_window.context_window_size`, a positive 32-bit count, that size is
the session's own and wins over every rule. Claude Code gives this field to a
status line command; no Claude Code transcript records it today, so this
support only takes effect if a later client writes it. Without it, the rules
come from
[Claude Code's model configuration](https://code.claude.com/docs/en/model-config),
read on 2026-12-18. Fable, Sonnet 5 and later, Opus 4.7 and later and Haiku 5.5
and later are assumed at 1M. Opus 4.6 and Sonnet 4.6 are assumed at 200K, and
at 1M once the fill is above 200K, which shows the `[1m]` variant. Claude 4.5
and earlier are assumed at 200K, from the API's
[context windows](https://platform.claude.com/docs/en/build-with-claude/context-windows)
page. A model that no rule names, such as one that an alias reaches after a
release, has no window. When the fill is above the window that a rule gives,
the rule does not hold for that session and the window is unknown.

The rules cannot see `CLAUDE_CODE_DISABLE_1M_CONTEXT=1`, which keeps a session
at 200K, a `[1m]` variant chosen below 200K of fill, or a later `/model`
switch. `window_rule` names the assumption so that the page can show it.
Claude Code gives the session's exact size, `context_window.context_window_size`,
only to a status line command. Reading it would need a status line on every
Claude profile of the host that does not replace one of the owner's, so the
reader does not use it.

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
The model's count can exceed that estimate, so the displayed percentage
can pass 100% before the client compacts.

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
readers of all five harnesses.

### Hermes sessions

A Hermes session keeps its context reading on its row of the `sessions`
table in `state.db` below its Hermes home. Hermes takes that home from
`HERMES_HOME`, which a profile sets, or uses `~/.hermes`. The reader reads no
process environment, so the binding names another home with `hermes_home`
or `config_home`. A binding that names two different homes, or a relative
one, gives no reading, with that reason. A binding that names neither uses
`$HOME/.hermes`; a session of another profile then finds no row with its
ID there and shows unknown. The row's `id` must equal the session's native
session ID exactly. The source is shown as `hermes state store`.

| Value | Where it comes from |
| --- | --- |
| Used tokens | `_usage_anchor.prompt_tokens` in the row's `model_config`: the provider's own prompt count of the last request, input and cache reads and writes together. Hermes writes it beside each provider reading and clears it at a compaction or a rewind. |
| Window | `_context_route.context_length` of the same JSON, which Hermes writes only when the route's endpoint confirmed that window (`window_source` is `session`). Without it the page shows tokens and no percentage. |
| Model | `_context_route.model`, or the row's `model` column. |
| Measured | `last_activity_at`, the time of the session's last activity, to the microsecond. |
| Compactions | Unknown (`compactions_unknown`). Hermes compresses in place and keeps no count on the row. |

A row whose anchor is cleared or not positive shows "Hermes has no provider
reading for this session since its start or its last compaction". A row with
`ended_at` is refused: Hermes can continue a conversation under a new session
ID, and the old row would show a stale reading. A row written before Hermes
added `last_activity_at` reads that column as NULL and shows that it has no
activity time.

The reader is the page reader of the Antigravity stores, with the same
limits, checks and reasons, naming the Hermes store. It finds the row
through the index that SQLite keeps for the text primary key, comparing
only as many bytes of each entry as the ID needs, then reads the row by its
key. It takes the column positions from the table's `CREATE TABLE` text,
so columns that a later Hermes adds do not move them. It decodes only the
four columns above and passes over the others, the system prompt among
them. From `model_config` it keeps two numbers and a model name.

### OpenCode sessions

An OpenCode session keeps its messages in the `session_message` table of
`opencode.db` below OpenCode's data directory: the binding's
`opencode_data`, or `$HOME/.local/share/opencode` when it names none. OpenCode
can take another directory from `XDG_DATA_HOME` and another file name from
`OPENCODE_DB` or its release channel; the reader reads no process environment,
so a session stored there shows no reading. The source is shown as
`opencode message store`. The reader follows OpenCode 2.6.1.

| Value | Where it comes from |
| --- | --- |
| Used tokens | The newest assistant message of the session that finished with token counts: `tokens.input + tokens.cache.read + tokens.cache.write`. OpenCode counts input without the cached tokens. |
| Measured | That message's `time.completed`. |
| Model | Its `model.id`. |
| Window | Unknown. No OpenCode record of a session holds its window: neither `session_message` nor `session_v2` has a limit, and a model catalog's `limit.context` is configuration, not the session's window. `window_rule` says so. |
| Compactions | Unknown (`compactions_unknown`). |

Rows are found through the index on (`session_id`, `type`, `seq`), newest
first, and each row is checked against its index entry. A message still
streaming, or one without counts, is passed over, up to 128 of them. A
compaction that completed after the reading replaced the context it measured,
and the session then shows "OpenCode has no provider reading for this
session since its last compaction"; a running or failed one does not. The
reader decodes the session ID, type and sequence of a row and the JSON of its
`data`, and keeps only the numbers and model ID above. Message text is in
other keys and in `session_part`, and is not kept.

OpenCode's store is large and its write-ahead log long, so the reader reads
the log through SQLite's index of it, the `-shm` file, and not frame by frame
as for Antigravity. A log file keeps its length when SQLite starts it again
from the top, so its physical frames are not the frames in use. On the host on
2026-12-18 the log held 40,589 physical frames of 4,096-byte pages, of which
the index named 26 as committed (`mxFrame`). The reader uses the committed
frames only, up to 131,072 of them, and reads no lock and writes nothing. It
gives no reading, with its reason, when:

- the index is absent ("OpenCode write-ahead log has no index beside it"),
  is a link or no regular file of this user, or could not be opened;
- the two header copies differ, or the index, its log or the store changed
  while they were read, three times running ("OpenCode store changed while
  it was read");
- the header's version, built flag or checksum is wrong, or its page size,
  salts, database size or running checksum differ from the log's header and
  last committed frame, or it names more frames than the log holds, or a
  frame that a reading uses holds another page ("OpenCode write-ahead log
  index does not match its log");
- the log header is one SQLite would not take, even with no frame committed;
- the log is shorter than its header ("OpenCode write-ahead log is shorter
  than its header");
- more than 131,072 frames are committed ("OpenCode write-ahead log has more
  committed frames than this reader indexes").

The identity of the index and its header are part of the state that a reading
is kept for: a commit that changes only the index is read again. A log that
appears beside the store during a reading without one ends that reading.

## Quota and tokens

Capacity and the Capacity figure of Plant can show what quota is left and
how many tokens were used. The server reads two services of the host on
loopback, each with its own reader, its own age and its own status. It reads
only the addresses that its flags name, follows no redirect, sends no
credentials and stores nothing. Without the flags the page says "Quota: not
set up on this server" and "Tokens: not set up on this server".

| Reader | Flag | Contract | Read every | Not live after |
| --- | --- | --- | --- | --- |
| Quota | `--usage-url` | `agent-usage-quota-observations/1` | 1 minute | two missed reads |
| Tokens | `--tokens-url` | `token-dashboard.daily-burn.v1` | 5 minutes | 15 minutes |

The readers run while a page is open. An answer is limited in time (5 and
15 seconds) and in size (1 MiB and 128 MiB). The token answer holds every
day that the token service keeps, so the server reads it as a stream and
keeps only the count of the present UTC day.

To turn the readers on, add their flags to `ExecStart` in the drop-in of
the [user unit](#run-it-as-a-user-unit) and restart the unit. The addresses
are the ones that the two services of the host listen on, for example:

```text
--usage-url http://127.0.0.1:8796/api/machine/quotas/v1
--tokens-url http://127.0.0.1:3002/api/daily-burn
--subscriptions %h/.config/cairn/swarm-subscriptions.json
```

A target must be plain `http` on loopback. `--usage-page-url` and
`--tokens-page-url` add a link to each service's own page; they follow the
rule of `--plane-url` for a link out, without an identifier.

**The subscription map.** A session has a binding, the client profile that
it was started with. The file named by `--subscriptions` maps bindings to
subscriptions. It holds names and no credentials:

```json
{
  "schema": "cairn.swarm-subscriptions/1",
  "subscriptions": [
    {
      "name": "Team A",
      "account": "team-a",
      "harness": "claude",
      "bindings": ["claude-one"]
    }
  ]
}
```

`name` is shown on the page. `account` is the `account_id` of the usage
service. A binding belongs to at most one subscription. The server reads the
file when it starts and refuses to start with a file that is not valid. An
agent whose binding has no entry is counted under "Subscription not known",
so the agents of all rows add up to the agents online. Station shows the
subscription of its agent by name. A subscription stays in the list, with its
agents, when the usage service sends no reading for it. An account that the
service sends and the map does not name is listed under its account name,
with no agents.

**What a quota row says.** For each window: what is used and what is left,
in percent of the allowance of that window; the window by its length
("weekly window", "5-hour window"); when it resets; and the age of the
reading. The server takes these from the provider's own values and adds no
rule of its own:

| The service says | The row shows |
| --- | --- |
| A percent from 0 to 100 | The numbers, a bar of use with a mark at the limit of 15% left, and amber under 15% left. |
| The length of the window and its reset time | A second mark of another shape for the share of the window that has passed. Time passed is not use. |
| No length for the window | "N% left of a window that the service does not name", with no mark for time. The page does not guess its length. |
| What the window covers | "covers NAME". Otherwise "the service does not say what this window covers". |
| A percent below 0, above 100, signed or not a number | "not known: the reading is not valid". It is never the least left. |
| No value for the window | "not known: the service reports no value". |
| A reset time that has passed | "historic": the last numbers in words, with no bar. It is never the least left. |
| A reading older than its own `stale_after_seconds`, or `stale` | The last reading in words with its age, with no bar and no amber. |

A percent is a share of a provider's window. The page does not turn it into
tokens or money, and Cairn knows no prices.

**Tokens.** One total for the UTC day so far, with its boundaries, as the
token service keeps it. This is not a rolling 24 hours. The line names the
fidelity that the service reports and the age of the count.

The count has two ages. The reader is not live 15 minutes after its last
good read, as for any reader. Apart from that, the count reads "reading too
old" when the token service's own `generated_at` is more than 21 minutes
ago, also when the read itself is new. The token service ingests about
every two minutes, but in the week before 2026-12-18 one interval reached
460 seconds and two in a row 628 seconds. Two of the longest intervals, one
read interval and the read timeout make 2 × 460 + 300 + 15 = 1,235 seconds,
rounded up to 21 minutes, so one missed ingest does not make the count old.

**When a reader fails.** Each reader fails and returns alone. The list
behind the freshness control names both, with one fixed reason: not set up,
not reachable, timed out, refused, answer not valid, answer too large, or
reading too old. The text of an error never reaches the page. While the
quota reader is not live, every row keeps its agents and shows its last good
reading in words, with no bar and no amber, and the measure reads "last good
reading" with the time since which the reader has failed. While the token
reader is not live, the last good total stays with its time. A failed reader
changes nothing that comes from the store, and the return of the store does
not clear it.

## What a session was asked

Line and Station can show the first eligible prompt line as the source of
**Works on**. A session started by another agent's message identifies that
source. The owner enabled this use of the first line on 2026-11-29.
Line and Station display the readable portion of a typed prompt, including
ordinary Cairn commands. If a credential is masked, its position is shown
as `[hidden]` alongside the surrounding text.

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
prompt cannot change how the row looks. Line and Station select the newest eligible prompt. A slash command with no argument is passed over. The text of a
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
word after `token:`. Only the first 2,048 characters of a line are cleaned and searched;
what could be a piece of a credential at that limit is dropped, and nothing
after it is given.

Line and Station use prompt observations while subscribed. Once the last
subscriber releases the reader, it drops its in-memory observations. Cairn
does not write the prompt line to the store, a log or an event.

A history file is opened as a transcript is: inside the client's directory,
read-only, with no link followed, and only when it is a regular file of this
user. A reading counts when the file is the same after it as before it;
else it is taken again, up to three times. Antigravity rewrites its file in
place, so its reading also needs the file to have been at rest for 2
seconds. A reading that a client wrote under is not used. The lines of the
last reading at rest stay, and a session without one has the reason "Prompt
history changed while it was read" until the next observation.

The reader records a reason when it cannot supply a line. Common reasons include

- "No typed prompt in the client's prompt history": nobody typed a prompt
  into this session, or its newest record is older than the last 4 MiB
  (Antigravity keeps only its newest 2,000 records). For an Antigravity
  session this also means that no agent message began its conversation.
- "Hermes keeps one prompt history for all its sessions with no session
  ID, so no typed line can be tied to this session", and the same for
  OpenCode. Hermes keeps its typed prompts in `.hermes_history` below its
  home (prompt_toolkit's file history: a `#` time line, then `+` lines), and
  OpenCode in `prompt-history.jsonl` below its state directory (`text`,
  `files`, `agents`, `skills`, `pasted`, `mode`). Neither record names a
  session, and Cairn registers a session ID. A line chosen by time,
  directory or newest record could belong to another session, so none is
  shown. A user message in a client's conversation store can also come from
  an API rather than a person, so it does not say what someone typed.
- "Harness keeps no prompt history that this reader reads": any other
  client.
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
| `POST /api/auth/logout` | Ends the session and drains in-flight session commits. |
| `GET /api/swarm/memories` | Page of visible previews. Optional `q` (up to 256 UTF-8 bytes), `kind`, `limit` (1–100, default 25) and `offset` (default 0). Use `next_offset` when `more` is true. |
| `GET /api/swarm/memories/detail?id=UUID&version=N` | Full visible record at the specified current version. An unavailable version returns 404. |
| `GET /api/swarm/plant` | Shared census and latest store and pane observations. |
| `GET /api/swarm/plant/heartbeat?stream=KEY` | Acknowledges the Plant stream for the signed-in browser session. |
| `GET /api/swarm/stream` | Plant event stream. |
| `GET /api/swarm/line`, `/station`, `/needs`, `/agents`, `/capacity`, `/shift` (all under `/api/swarm`) | Snapshot for the selected screen. Append `/stream` to subscribe. Line and Station take `id`. Shift takes `hours` and `type`. |
| `GET /api/swarm/line/message`, `POST /api/swarm/line/action/send` | Scoped Line message body read and lead-targeted send. |
| `GET /api/swarm/station/message`, `GET /api/swarm/station/action/{cancel-preview,cancel-request-preview}`, `POST /api/swarm/station/action/{send,replace,cancel-delivery,cancel-wait,reply,cancel-request}` | Scoped Station message body read, previews, and operator actions (including stopped-session request cancellation). |
| `GET /api/swarm/needs/{detail,message,cancel-preview}`, `POST /api/swarm/needs/{acknowledge,reply,cancel}` | Needs you row detail, scoped operator message read, cancel preview, and inbox/wait actions. |
| `GET /api/swarm/issue-evidence`, `GET /api/swarm/issue-evidence/source` | Bound issue list, issue detail, and eligible exact-version evidence reads; see [issue evidence](issue-evidence.md). |

Reads and writes check the signed-in session, origin/CSRF rules, and stream scope
before opening or committing a store call; signing out or session eviction
closes active streams and cancels pending commits.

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
