# Campaign successor briefing

An active coordinator can read one campaign under the current execution's
existing session and event permissions. This command uses the local Cairn Unix
socket. Remote machine profiles receive `AUTHORITY_DENIED` even with a bound
coordinator session.

```sh
cairn ledger successor-briefing --profile PROFILE --campaign NAME \
  --session AGENT_UUID:EXECUTION_UUID --budget 8192
```

The briefing lists active holds first, then open decisions, constraints,
blockers, assignments and requests with missing visible replies. The exact
reviewed documentarian brief and current changes since its review follow.
The brief reference identifies its record and version. The briefing omits
record bodies, ledger detail text and delivery leases. Ledger rows retain
their status, owner, revision, deadlines and readable exact links. Request
observations retain the original event and visible delivery IDs across
transfers. The existing campaign ledger remains the authority for commitments
and work status.

Each item includes its source timestamp and its age in seconds at the page's
`as_of`. For requests, the timestamp is the latest visible publication,
delivery settlement or matching reply. The event also carries its own
publication timestamp, any expected reply time and the visible delivery and
reply timestamps. `changed_since_review` compares the source timestamp against
the current readable brief's review time. A withheld or absent brief leaves
that comparison unavailable. The comparison describes current records and
observations rather than reconstructing a revision history.

Coverage includes active ledger rows and rows changed since the readable
review, the recent window of 256 campaign request events of eligible sensitivity,
and requests explicitly linked by ledger event or delivery ID. The store
rechecks event and delivery authority separately from ledger scope for each
link. Request observations examine up to 16 authorized deliveries, declaring
when more are visible. Ordinary replies examine up to 16 matching candidates
per delivery and require a visible event from the delivery's consumer with
matching causation, correlation and recipient. For a request inherited through
a campaign handoff, a reply to an intermediate coordinator can match during
that coordinator's recorded tenure if the caller can currently read the reply.
The lookup follows at most 16 handoffs back from the current execution in
this campaign and database generation. Each link must match the recorded
agent and execution. A gap or a longer chain can leave earlier replies
outside the briefing. If a publisher held the role more than once, the
lookup starts with its most recent qualifying handoff.
Grouped replies use the group's recorded accepted response for the delivery.
`missing_visible_reply` describes this observation window. `task_outcome`
remains `unknown`, including for a handled request and for a visible reply.

The 512–32768 byte budget covers the API response. A partial page includes
`next_cursor`. Pass it back with the same campaign and current session. An empty
partial page includes `minimum_next_page_bytes`. Retry with that budget and
the returned cursor to fit the first pending row. The estimate allows for
the timestamp and age to take more digits on the next read. Completion
means all rows within the stated source coverage
have fit across the pages. Older unlinked requests outside the recent source
window are beyond this view's coverage. The store reruns current permissions
and verifies the visible snapshot on each page. If the projection changes,
including after a withdrawal, restart without a cursor. Source ages can advance
between pages.

## Inspect a missing grouped reply

For a grouped request, copy the request item's `event_id` into the
[recovery preview](response-groups.md#preview-recovery). Use the same
coordinator session and profile.

```sh
cairn response-group-recovery --profile PROFILE --agent-id AGENT_UUID \
  --execution-id EXECUTION_UUID EVENT_UUID
```

Match the briefing's `request.deliveries[].delivery_id` to the preview's
`members[].delivery_id`. The preview checks current group access separately.
A recipient can see a delivery without permission to inspect the roster.
A missing reply leaves the work outcome unknown. Check for late replies,
publication repairs and existing successors before considering a reissue.
Both commands are read-only and each takes a fresh snapshot.
