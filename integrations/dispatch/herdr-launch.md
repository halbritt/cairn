# Start a dispatch session in Herdr

Dispatch is an ordinary enrolled agent session, so use the same account and
wake-binding checks as the
[documentarian launch recipe](../documentarian/herdr-launch.md): a
subscription-backed account whose installed binding has working native
inbox delivery, eligible for the campaign's sensitivity. Do not launch a
lane until the Lead is ready to enroll this exact session.

The Bash example expects `HERDR_WORKSPACE_ID`, an absolute `WORKSPACE` for
the campaign, and `SUBSCRIPTION_CONFIG_DIR` for the account's existing
Claude configuration. Use `jq` to read the pane ID that Herdr returns.

```bash
dispatch_tab=$(herdr tab create --workspace "$HERDR_WORKSPACE_ID" \
  --cwd "$WORKSPACE" --env "CLAUDE_CONFIG_DIR=$SUBSCRIPTION_CONFIG_DIR" \
  --label "dispatch starting" --no-focus)
dispatch_pane=$(jq -er '.result.root_pane.pane_id' <<< "$dispatch_tab")
herdr pane process-info --pane "$dispatch_pane"
```

Start the harness in the new pane with the
[dispatch role prompt](role-prompt.md), register the session with Cairn,
and confirm native channel delivery with a readiness request. Then the
Lead enrolls the registered session and records the mandate; see
[run a campaign dispatch](../../docs/guides/campaign-dispatch.md).
Enrollment is what grants the role: a launched pane by itself has no
dispatch authority.
