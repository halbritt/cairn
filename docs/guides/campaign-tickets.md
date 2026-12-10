# Work with campaign tickets

Use a ticket for a piece of work with a concrete outcome and one holder of
the next move. IDs are scoped to the campaign. The ledger stores each ticket
as an assignment named `ticket/ID`, so the campaign Line, documentarian,
coordinator handoff and existing message operations use the same record.
A tracker account, external issue and documentarian are all optional.

Use matching API, CLI and Swarm View builds when activating tickets. Upgrade
all direct ledger and campaign writers before opening the first ticket. Older
writers understand ordinary assignments and cannot enforce ticket closure.

## Open and hand off

Use the registered session's own connection and execution. In these examples
`CAMPAIGN` is active, `SESSION` contains the agent and execution UUIDs joined
with a colon, and `HOLDER` and `LEAD` are enrolled principals. Reuse the
same request UUID and inputs when retrying an uncertain mutation.

~~~sh
cairn ticket open --token-file "$TOKEN_FILE" --session "$SESSION" \
  --campaign "$CAMPAIGN" --id cli-help --owner "$HOLDER" \
  --summary 'Provide command-specific CLI help' \
  --acceptance 'cairn help search lists the supported search flags' \
  --request-id "$OPEN_UUID"

cairn ticket list --token-file "$TOKEN_FILE" --session "$SESSION" \
  --campaign "$CAMPAIGN"

cairn ticket handoff --token-file "$TOKEN_FILE" --session "$SESSION" \
  --campaign "$CAMPAIGN" --id cli-help --owner "$LEAD" \
  --expected-revision "$REVISION" --request-id "$HANDOFF_UUID"
~~~

A worker can open a ticket for itself and return its own ticket to its
direct lead. Leads can assign within their subtree. The root covers the
campaign. Read the current revision before each handoff or closure. A stale
revision is refused, as is opening a second ticket with an existing key.

Changing the holder records responsibility. To ask the holder to act, send a
campaign request with `--item-key ticket/cli-help` using the
[ordinary ledger send and complete workflow](scoped-coordination.md). Linked
delivery completion moves the ticket to review and retains the result
reference. The holder or an authorized lead checks the result and records the
final disposition. A missing receipt leaves delivery unconfirmed.

## Resolve open work before closing the campaign

Marking a completion with `ledger complete --item-result-role deliverable`
is provisional while the ticket sits in review. Confirm or override the
result role at final disposition with `--result-role deliverable|evidence`
on `ticket close`; `ticket list` shows each ticket's `result_role`. Only a
completed ticket whose result is marked `deliverable` appears in the
campaign Line's Deliverables section. Unmarked results default to
`evidence`. The role never gates closure or disposition.

~~~sh
cairn ticket close --token-file "$TOKEN_FILE" --session "$SESSION" \
  --campaign "$CAMPAIGN" --id cli-help --expected-revision "$REVISION" \
  --disposition done --resolution 'The release CLI printed the search flags' \
  --result-role deliverable \
  --request-id "$CLOSE_UUID"

cairn ticket list --token-file "$TOKEN_FILE" --session "$SESSION" \
  --campaign "$CAMPAIGN" --all
~~~

| Disposition | What to record in the resolution |
| --- | --- |
| `done` | The result of the acceptance check and its evidence. |
| `transferred` | The receiving campaign and its ticket ID. Arrange the receiving work first. |
| `promoted` | The durable issue reference. Confirm it exists in the chosen tracker first. |
| `dropped` | Why the campaign is ending this work. |

Closing a ticket removes it from the active list. Closing a campaign requires
a disposition for every typed ticket. Ordinary ledger assignments created
before this workflow retain their original behavior. Historical ticket detail
and eligible exact result references remain available under the campaign's
existing access rules. A transfer or promotion records a reference supplied by
the holder. It does not create remote work.

A documentarian can group several tickets in one update to a larger issue.
See [publish a rollup to an existing issue](campaign-documentarian.md#publish-a-rollup-to-an-existing-issue)
for an example using Plane.
