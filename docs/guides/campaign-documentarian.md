# Run a campaign documentarian

A documentarian maintains one versioned campaign brief and curates durable
guidance from selected campaign evidence. The campaign root or operator
enrolls one eligible session directly under the root. Enrollment enables
editing and wake delivery for that campaign. Address direct questions to
`role/<campaign>/documentarian`.

The coordinator owns assignments and decisions, acceptance and holds. The
editor records the evidence behind them and leaves these controls with the
coordinator. The ledger is the live source for assignment status, blockers,
decisions and holds. A brief reflects the last completed review.

## Prepare the installation

Use a compatible Cairn CLI, API, PostgreSQL schema, Swarm View and lifecycle
bindings. Follow [deployment](../operator/deployment.md),
[store maintenance](../operator/maintenance.md) and
[lifecycle staging](../operator/lifecycle-staging.md). Use
[build diagnostics](../build-identity.md) to check the installed versions.
For an upgrade, retain the previous installation selection and the audit
checkpoint and backup required by store maintenance.

Prepare a persistent editor with the
[subscription-backed Herdr launch recipe](../../integrations/documentarian/herdr-launch.md)
and [role prompt](../../integrations/documentarian/role-prompt.md). Verify
native channel delivery with a readiness request before enrollment.
Choose a session and profile eligible for the campaign's sensitivity.
A hosted destination cannot receive local-only material.

## Enroll the editor

Use the coordinator's existing token file and current session identity. The
examples use `COORD_TOKEN_FILE`, `COORD_AGENT`, `COORD_EXEC`, `COLLECTION` and
`CAMPAIGN` for those values and `EDITOR_AGENT` for the registered editor UUID.
Replace each request placeholder with a new UUID for that mutation. For
uncertain responses, repeat the same command and request UUID.

```sh
cairn team set-member --token-file "$COORD_TOKEN_FILE" \
  --agent-id "$COORD_AGENT" --execution-id "$COORD_EXEC" --repo "$COLLECTION" \
  --campaign "$CAMPAIGN" --member "agent/$EDITOR_AGENT" \
  --lead "agent/$COORD_AGENT" --role documentarian --request-id ENROLL_UUID

cairn team get --token-file "$COORD_TOKEN_FILE" \
  --agent-id "$COORD_AGENT" --execution-id "$COORD_EXEC" --repo "$COLLECTION" \
  --campaign "$CAMPAIGN"
```

Check `data.documentarian` for the holder principal, holder execution,
active flag and binding revision before routing work to it.
Enrollment seeds a review from the current campaign state and identifiable
evidence. Changes made during that review remain available in the backlog.
The watcher coalesces ordinary changes into a superseding sync notice. A
direct request to the role uses ordinary inbox delivery with no digest delay.
Follow [session coordination](session-coordination.md#send-a-request-and-inspect-publication)
for publication, exact sources and causal responses.

## Contribute and review evidence

Workers and leads continue to settle work, report evidence and save
recoverable checkpoints. In an enrolled campaign, a managed, campaign-attributed
durable guidance write produces a curation proposal. Keep its returned
reference and disposition. The editor can review it after an outage.
An ordinary result remains accessible through its exact references on the
event and ledger. If a worker explicitly chooses repository-wide task and run
labels for a completion, exact history retains those labels. The editor receives
a completion entry and can turn its evidence into a reusable topic. Ordinary
repository recall omits the worker's result body.
Campaign selection follows the verified session and
campaign context. A free-text role label does not select editing authority.

Use `documentarian-propose` to send an explicit observation. Set
`WORKER_TOKEN_FILE`, `WORKER_AGENT` and `WORKER_EXEC` to your own worker
profile and session values. Set `SOURCE_ID` and `SOURCE_VERSION` to a
retained result that supports the observation. The CLI accepts JSON on stdin.

```sh
jq -n --arg request_id "$PROPOSE_UUID" --arg repo "$COLLECTION" \
  --arg campaign "$CAMPAIGN" --arg record_id "$SOURCE_ID" \
  --argjson version "$SOURCE_VERSION" \
  '{request_id:$request_id, repo:$repo, campaign:$campaign,
    topic:("campaigns/"+$campaign+"/testing"),
    body:"The disposable-store check is recorded in the linked result.",
    source:{record_id:$record_id, version:$version}}' |
  cairn agent --token-file "$WORKER_TOKEN_FILE" --agent-id "$WORKER_AGENT" \
    --execution-id "$WORKER_EXEC" documentarian-propose
```

For a proposed correction to an existing document, supply its exact
`target` record ID and version. Use keys under `campaigns/<campaign>/`
for campaign conventions and under `projects/` for reusable project topics.
Landings can contribute campaign evidence when the landing session has
validated campaign membership. Pass `--campaign` to `git-land` and check
the resulting campaign attribution.

## Process a change batch

The editor uses its own token file and session. Set `EDITOR_TOKEN_FILE`
and `EDITOR_EXEC` to the profile path and execution UUID of the enrolled
`EDITOR_AGENT`. Use a fresh request UUID for each claim.

```sh
jq -n --arg request_id "$CLAIM_UUID" --arg repo "$COLLECTION" \
  --arg campaign "$CAMPAIGN" '{request_id:$request_id, repo:$repo, campaign:$campaign}' |
  cairn agent --token-file "$EDITOR_TOKEN_FILE" --agent-id "$EDITOR_AGENT" \
    --execution-id "$EDITOR_EXEC" documentarian-claim
```

Read `data.entries`, `data.token` and `data.expires_at`. An empty delta
has no token. Read the full headers before applying a batch and pull exact
sources where needed. Each edit cites distinct eligible change IDs from
the campaign. Each proposal in the batch needs a disposition.

This is an example `review.json` for a new brief and one accepted proposal.
Replace the UUIDs and change ID with values from the operation and claim.
For an existing brief, use its current version in `expected_version`.

```json
{
  "campaign": "sample-review",
  "request_id": "APPLY_UUID",
  "token": "BATCH_TOKEN",
  "brief": {
    "expected_version": 0,
    "headline": "Disposable-store check passed",
    "body": "The linked result records the check. Deployment approval is pending.",
    "evidence": [12]
  },
  "dispositions": {"12": "accepted"}
}
```

```sh
cairn agent --token-file "$EDITOR_TOKEN_FILE" --agent-id "$EDITOR_AGENT" \
  --execution-id "$EDITOR_EXEC" documentarian-apply < review.json
```

The editor claims a bounded delta, reads selected exact sources, and commits
the brief or topic edits, proposal dispositions, and processed-entry
acknowledgment together. Check `data.processed` and the returned document
versions. For a no-op keep the token and any proposal dispositions and
omit the edits. Use `accepted` or `declined` for each proposal. Record
version conflicts require rereading the document and reconciling its
evidence before submitting a new intent. The batch belongs to the current
editor binding and database generation.

The brief contains a headline, a dated body, exact evidence references and
the last reviewed change. Use a stable topic key when revising an existing
campaign convention or shared project note. The campaign charter remains
separate from these editorial documents.

For an audited brief override, the root or operator can use the apply request
with the current brief version and eligible evidence. Omit the batch token,
topic edits and proposal dispositions.

On an MCP facade configured with `--messaging --documentarian`, the
session-bound tools are `cairn_documentarian_status`,
`cairn_documentarian_propose`, `cairn_documentarian_claim` and
`cairn_documentarian_apply`. They follow the same role, scope and
destination checks as the CLI.

## Publish a rollup to an existing issue

Campaign tickets can contribute to a rollup when the operator identifies an
existing tracker issue, approves its audience and specifies what the editor may
publish. The destination is optional. Keep ticket state and detailed evidence
in Cairn. Publish concise milestones, blockers or decisions, and verification
still due from a committed brief, citing only sources approved for the issue's
audience. An internal tracker comment still has an audience outside Cairn.
Give the editor these details in its campaign instructions or in a direct
request. A standing campaign instruction can cover subsequent updates to
the same issue and audience. Use the destination's existing client for publication.

Use a dedicated editable comment for the rollup so the issue's existing
description, state and discussion remain intact. For Plane, supply the named
configuration instance, workspace slug, issue identifier (for example
`PROJ-42`), and dedicated INTERNAL comment UUID. Check that the local Plane
configuration and any environment overrides resolve to the approved host.
Use the same provisioned Plane identity to create and maintain the comment.
Assign the coordinator or editor to provision it once. With a description
approved for the issue's audience, run:

```sh
plane -i "$PLANE_INSTANCE" -w "$PLANE_WORKSPACE" comment add "$ISSUE" \
  --access INTERNAL --text "Campaign $CAMPAIGN rollup | brief version 0"
```

Record the returned `.data.id` in the publication instruction. If the create
response is uncertain, list the issue's comments with `comment list "$ISSUE"
--limit 0` on the same instance and workspace. Recover the UUID from the
matching comment and its author. Resolve a missing or ambiguous match before
issuing another create.

After committing the review, prepare `rollup.txt` with the selected text.
Start with a line like `Campaign sample-review rollup | brief version 4`,
using the campaign and actual committed brief version. Read the dedicated
comment before writing. Verify the ID, INTERNAL access, campaign marker and
last published version. Only the current editor should update the comment.
An identical version and text already counts as published. A newer current
version, unexpected marker, or different text for the same version requires
reconciliation with the coordinator. Finish or reconcile a pending
publication before transferring the editor role. Plane comment updates have
no conditional version check.

```sh
plane -i "$PLANE_INSTANCE" -w "$PLANE_WORKSPACE" comment get "$ISSUE" "$COMMENT_UUID"
plane -i "$PLANE_INSTANCE" -w "$PLANE_WORKSPACE" comment update "$ISSUE" "$COMMENT_UUID" \
  --text "$(cat rollup.txt)"
```

Confirm the returned ID and content. On a lost response, read the exact
comment again. Retry the same version and text only if the old version is
still present and the publication remains current. Report the destination,
brief version and confirmed result or specific error to the coordinator.
The Cairn review and tracker publication settle independently.

## Inspect progress and recover

Use Plant for the headline and its age. Open the campaign Line for the dated
brief and the live work, holds and decisions beside it. A brief can age while
the editor is offline; the campaign's live ledger continues to update.
An eligible worker can receive the brief on a supported start, compaction,
or revision boundary. A coordinator handoff preserves the exact brief
version selected when the handoff was written.

Read the holder and binding, last successful review, oldest pending entry
and backlog from status. Pass `topic` in the JSON to look up an eligible
topic by key. To resolve a brief's evidence IDs back to their source and
result references, pass those IDs in the status request's `evidence` array.

```sh
jq -n --arg repo "$COLLECTION" --arg campaign "$CAMPAIGN" \
  '{repo:$repo, campaign:$campaign}' |
  cairn agent --token-file "$COORD_TOKEN_FILE" --agent-id "$COORD_AGENT" \
    --execution-id "$COORD_EXEC" documentarian-status
```

If review stalls, inspect the original native delivery and attempt for wake
or provider failures using [delivery health](../delivery-health.md).
Authentication or quota failures leave pending entries available for
recovery. Resume through the configured subscription and verify readiness
again. For an uncertain batch commit, retry with the original operation
identity and payload. For an expired batch, use a fresh claim and review
its current sources.

In a release check, enroll a dedicated test campaign, observe a native wake,
process a real result and compare the brief in Plant and Line. Transfer the
role and verify that the old execution cannot commit work. Then unenroll
the editor and verify that a normal worker write follows its ordinary path.
Record the selected binaries, schema and lifecycle versions and the observed
wake lag and subscription use.

If a release is interrupted, inspect the installed build, active binding,
backlog and native attempt before resuming. Finish or reconcile any held
operation before changing the editor. Follow the retained generation
procedure in [lifecycle staging](../operator/lifecycle-staging.md) when
switching a hook or watcher selection. Use the isolated restore procedure
in [store maintenance](../operator/maintenance.md#restore-into-isolation)
when a store restore is required.

## Replace or unenroll the editor

For replacement, start and verify the new editor first. Read
`data.documentarian.revision` from `team get` into `BINDING_REVISION` and
set `NEXT_EDITOR_AGENT` to the replacement's registered UUID. Use the same
procedure to bind a resumed editor's new execution.

```sh
cairn team set-member --token-file "$COORD_TOKEN_FILE" \
  --agent-id "$COORD_AGENT" --execution-id "$COORD_EXEC" --repo "$COLLECTION" \
  --campaign "$CAMPAIGN" --member "agent/$NEXT_EDITOR_AGENT" \
  --lead "agent/$COORD_AGENT" --role documentarian \
  --expected-binding-revision "$BINDING_REVISION" --request-id REPLACE_UUID
```

Confirm the new holder and binding revision before dispatching. Replacement
preserves the brief, transfers pending work addressed to the role, and fences
the former editor's commits. Personal inbox work stays with its recipient.
For `VERSION_CONFLICT`, read the current binding before issuing a fresh
mutation. For `AGENT_BUSY`, let the old editor settle or release its active
role delivery before retrying the transfer.

To turn editing and routing off for this campaign, read the current binding
again and use its holder and revision.

```sh
cairn team set-member --token-file "$COORD_TOKEN_FILE" \
  --agent-id "$COORD_AGENT" --execution-id "$COORD_EXEC" --repo "$COLLECTION" \
  --campaign "$CAMPAIGN" --member "agent/$EDITOR_AGENT" --inactive \
  --expected-binding-revision "$BINDING_REVISION" --request-id UNENROLL_UUID
```

Confirm the inactive binding with `team get`. Pending role deliveries move
to the coordinator. On [campaign closure](scoped-coordination.md#close-a-campaign),
the last brief and source history remain available for authorized inspection,
while new wakes and active campaign guidance selection end.
