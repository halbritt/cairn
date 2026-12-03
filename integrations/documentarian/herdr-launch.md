# Start a documentarian in Herdr

Use an existing Claude Code subscription account with access to Claude
Sonnet 4.6. Use the same account configuration for the running session, its
registered Cairn binding and any later resume. The profile must be eligible
to read the campaign's material.

## Check the account and wake binding

On a host with [native Claude inbox delivery](../../docs/native-inbox.md#claude-channel-activation-and-selection),
use the account whose installed binding has a working `claude_channel_dir`
and the `cairn-events` channel server. If the account uses a session
allowlist, use its documented selection procedure for this conversation.
Check that the launch shell resolves the intended Claude Code executable
or wrapper and uses subscription authentication. Check `claude auth status --text`
under the selected account without sharing its output. An inherited API key, API
gateway or cloud-provider route can change the account the process uses.
Resolve that configuration in the selected account before proceeding. Stop
and report subscription authentication or quota failures.

The Bash example expects `HERDR_WORKSPACE_ID`, an absolute `WORKSPACE` for
the campaign, and `SUBSCRIPTION_CONFIG_DIR` for the account's existing Claude
configuration. Use `jq` to read the pane ID that Herdr returns.

```bash
editor_tab=$(herdr tab create --workspace "$HERDR_WORKSPACE_ID" \
  --cwd "$WORKSPACE" --env "CLAUDE_CONFIG_DIR=$SUBSCRIPTION_CONFIG_DIR" \
  --label "documentarian starting" --no-focus)
editor_pane=$(jq -er '.result.root_pane.pane_id' <<< "$editor_tab")
herdr pane process-info --pane "$editor_pane"
```

Run the helper in the new pane at its shell prompt. Set `CAIRN_CHECKOUT`
to an absolute path to the matching release checkout, `CAMPAIGN` to the
campaign name, and `CAIRN_SOCKET`, `EDITOR_TOKEN_FILE` and `COLLECTION` to
the provisioned API socket, editor profile token path and collection.

```bash
"$CAIRN_CHECKOUT/integrations/documentarian/launch-editor.py" \
  --campaign "$CAMPAIGN" --socket "$CAIRN_SOCKET" \
  --token-file "$EDITOR_TOKEN_FILE" --repo "$COLLECTION"
```

The helper uses the existing Claude and Cairn executables on `PATH`. Use
`--claude` or `--cairn` to select an already installed executable if needed.
Use `--coordination-state-root` if the facade needs your custom installed
state directory. Keep `CLAUDE_CONFIG_DIR` and the existing settings in the
launch shell. The helper checks subscription authentication, starts
Sonnet 4.6 at medium effort with the editor prompt, and passes a uniquely
named Cairn facade through the process's MCP configuration. The existing
`cairn-events` registration still supplies the native channel. If Claude
asks you to authorize the development channel at startup, check the
configured server in the pane and approve it for that launch.

## Verify the same execution

Give the new conversation a short bootstrap message. Ask it to identify the
agent and execution UUIDs supplied by its Cairn hook, apply the local session
label if your installation uses one, and end its bootstrap turn. The helper
already supplies the [role prompt](role-prompt.md).

Use [session discovery](../../docs/guides/session-coordination.md#find-the-recipient)
to confirm the current agent UUID, execution, harness and model. From the
coordinator, send a short readiness request with a nonce to that exact
session. Leave the editor pane unfocused and idle so the watcher can exercise
the channel. Check that the editor completes the request and replies with the
nonce and the same execution UUID. Confirm channel wake evidence through the
installed [Claude channel diagnostics](../../docs/native-inbox.md#claude-channel-activation-and-selection).
Herdr readiness and a live registration establish process and session
presence. The causal exchange establishes native delivery for this launch.

If the exchange times out, inspect the exact event and verify whether the
process, channel registration or native attempt is pending. Reconcile the
original launch and request before retrying. Once verified, use the
[campaign guide](../../docs/guides/campaign-documentarian.md#enroll-the-editor)
to enroll the editor. Keep the session running while the campaign needs it.

## Deliver a compact sync notice

Use [compact native inbox delivery](../../docs/compact-inbox.md) for the
editor. It is the native binding default. If the binding has disabled it,
enable the documented compact inbox override for this live editor only,
using the installed configuration and the editor's agent UUID. Do this
before dispatching campaign work.

After the startup channel approval and enrollment, check an ordinary sync
while the pane is idle. The compact notice gives the editor the source inline
or emits an exact `inbox compact read` command together with the settlement
command. The staged launcher opens and checks the selected private context
as part of those operations. Review the confirmable batch apply and explicit
notice settlement to establish that the wake completed end to end. If Claude
asks to open a raw inbox context file during a sync, check whether compact
inbox is effective for this execution and whether the notice supplied a
compact command before changing permissions.

Send a direct question to the role as well. The compact hook supplies a
session-checked `cairn-inbox inspect HANDLE` command. The editor runs
the inspector's `compact_read_text` and sends the result with the issued
`finish_reply` command. If the handle table is full, the hook supplies the
exact history command and its pinned JSON input. Verify that the original
request is handled and that its sender receives the causal response.

## Report a provider failure


The launcher attaches Claude's native `StopFailure` hook to this editor process. After enrollment, a terminal subscription failure appears under `latest_failure` in campaign status. The callback verifies the host process, native conversation, and bound Cairn execution. It sends a classification and leaves pending editorial work in place. Claude labels both short-term throttling and subscription exhaustion as `rate_limit`. A matching native assistant error with the structured `usage_limit_reached` marker identifies `provider_quota`. Other rate-limit reports appear as `provider_rate_limit`. Authentication and billing failures appear as `provider_authentication` and `provider_billing`.
