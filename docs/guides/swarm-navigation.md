# Find an agent and inspect its inbox

Use Swarm View to see what an agent is working on and whether messages are
queued, held, or awaiting a reply. Open the Swarm address for your installation,
or follow the [Swarm View setup](../swarm-view.md#run-it) to start it locally.
For a local server, open the address printed by `cairn swarm url` in your
browser. It includes a sign-in token, so keep the address private.

## Find the session

- **You see its ID on a screen.** Every agent ID in Swarm View is a link to
  that agent's Station.
- **You know part of its identity.** Open **Agents** and search by ID, line,
  model, harness, host or Herdr pane. Each entry links to the agent's
  Station, its inbox and its message control.
- **You know its campaign or project.** Open **Plant**, choose the campaign
  or project name, and select the agent on that **Line** to open its
  **Station**. Project lines group online sessions outside active campaigns.
  If a project's agent is working in a campaign, find it on that campaign's
  Line or look up the project in the CLI.
- **You know its display name.** From the same Swarm address, open
  `/agent/agent-N` with the full display name, for example `/agent/agent-42`.
  A search for that ID in **Agents** leads to the same address. For an
  offline or stopped session the address shows its record: the last reported
  identity, the last-seen age and its inbox, where a pending request can be
  cancelled.
- **You know its agent UUID or need to look up a project across campaigns.**
  Use the read-only directory commands below. The Station path uses the
  entry's `display_name`.

In this shell example, `CAIRN_SOCKET` and `CAIRN_TOKEN_FILE` are the socket and
profile paths for the collection. Replace `AGENT_UUID` or `example-project`
with the value you know.

```sh
cairn agents list --socket "$CAIRN_SOCKET" --token-file "$CAIRN_TOKEN_FILE" \
  --agent-id AGENT_UUID

cairn agents list --socket "$CAIRN_SOCKET" --token-file "$CAIRN_TOKEN_FILE" \
  --project example-project
```

The entries are in `data.agents`. Project names and configured aliases match
exactly, ignoring case. Add `--include-offline` to look for a retained session
absent from the live list. If several entries match, compare their workspace
and task. If `data.more` is true, continue with `--after` and the value in
`data.next_after`. Use the agent UUID for durable references and the current
execution UUID for commands that select a registered inbox. See
[agent sessions](../agent-sessions.md#identity-on-the-trusted-host).

## Read the agent details

**Works on** shows the selected task and where that description came from.
Check the source when deciding whether it reflects a campaign assignment,
reported context, or an observed message summary.

| Detail | Where to read it |
| --- | --- |
| Harness | **Agent** on Station or the **Agents** directory, or `metadata.harness` in the CLI. It identifies the client, such as Codex or Claude. |
| Model | **Agent** prefers the observed model when present and otherwise shows the configured model. The CLI exposes these as `metadata.observed_model` and `metadata.model`. Treat both as reported metadata. |
| Host | **Agent** on Station and the directory name the machine that registered the session: the enrolled machine for a remote session, otherwise the host that serves the page. The CLI's `machine_id` comes from the API configuration for local sessions or the authenticated machine profile for remote sessions. The `metadata.workspace` path is reported by the client. |
| Pane | **Agent** shows the Herdr workspace and tab numbers when both are available, with labels when reported, and the pane address such as `w7:p3` when the pane reader matched the session. **Pane not known** means the local pane reader could not supply the location. Check the Station's presence status separately. |

## Inspect the inbox safely

On Station, **Queue** shows pending deliveries and **Holds** shows claimed
deliveries alongside held ledger work. Outstanding requests and registered
waits have their own sections. **Messages** shows recent envelopes and
summaries. Select **Read this message** when available to read an eligible
body. Reading it leaves the delivery state as it was. A withheld body stays
unavailable. When the Station asks for a fresh snapshot, let the stream
reconnect before trying again.

**Inspect inbox** on a Station moves to these sections. For a stopped or
offline session, the record at the same address lists what its inbox holds,
held and queued deliveries and the newest 20 ended ones, with sender, state
and age. A delivery that an online agent waits on is marked. Choose **Read this message** to open an eligible inbox entry, including one
without a summary. Choose **Cancel this request** to cancel a pending request, with the same preview as on a live Station; a request you cancelled
then reads "cancelled by the owner".

For a one-page CLI check of your own registered inbox, use the UUIDs supplied
for your session and the profile bound to it.

```sh
cairn watch --socket "$CAIRN_SOCKET" --token-file "$CAIRN_TOKEN_FILE" \
  --agent-id AGENT_UUID --execution-id EXECUTION_UUID --once
```

The page contains delivery metadata and a cursor. `watch` leaves deliveries
unclaimed. `inbox next` claims work for a consumer, so use it only when you
intend to handle the item. See [watching inbox arrivals](../inbox-watch.md)
and [handling an inbox item](session-coordination.md#handle-an-inbox-item).
