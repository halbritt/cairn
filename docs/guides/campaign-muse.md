# Managed Muse campaign roles

The Muse campaign launcher uses a private stdio MSP host and an exact native
session UUID for each campaign role. It retains that session across causal
inbox turns and can reopen the same session after a process failure. The
interactive Muse terminal and its session store are independent.

## Configure the launcher

Use a versioned Muse Code executable. The
[driver](../../internal/lifecycle/campaignlaunch/msp_muse.go) accepts 1.5.1
at compatibility epoch 2 and 1.4.28 at epoch 0. Each version must report
its own exact stable MSP fingerprint. Keep the pinned executable outside
the updater's cleanup directory. Verify its digest after copying it.
Keep the previous executable until rollback is no longer needed. Use the
owner's existing Muse account sign-in, which comes from `muse login`. The
offline route check reads the protected Muse account store under
`$XDG_CONFIG_HOME/muse/auth.json`, or `$HOME/.config/muse/auth.json` when
`XDG_CONFIG_HOME` is unset. It requires the Meta device-code OAuth grant, an
active subscription marker, and the canonical Meta endpoint. It reports
credential shape and local plan state. Current remaining quota stays unknown
until the provider reports it.

Use the existing dedicated launcher profile and distinct ordinary session
profile described in [Campaign start](campaign-start.md). Replace the paths
with the installed paths and select the owner's Muse model and effort. This
example uses Wonder Full and high effort.

```json
{
  "schema": "cairn.campaign-launcher/1",
  "name": "muse-subscription",
  "repo": "/absolute/path/to/collection",
  "socket": "/absolute/path/to/cairn/api.sock",
  "token_file": "/absolute/path/to/cairn/muse-launcher.token",
  "session_token_file": "/absolute/path/to/cairn/roles.token",
  "state_directory": "/absolute/path/to/cairn/campaign-launch/muse-subscription",
  "harness": "muse",
  "model": "muse-wonder-full-1.0",
  "route": "subscription:muse",
  "driver": "muse-msp",
  "capacity_key": "muse-subscription",
  "max_concurrent": 1,
  "launch_spacing_seconds": 5,
  "coordination_binding": "muse-campaign",
  "command": ["/absolute/path/to/muse-bin-1.5.1-R11278.1"],
  "command_env": {
    "CAIRN_BIN": "/absolute/path/to/cairn/bin/cairn",
    "MUSE_REASONING_EFFORT": "high",
    "XDG_CONFIG_HOME": "/absolute/path/to/account/.config"
  },
  "subscription_auth_files": ["/absolute/path/to/account/.config/muse/auth.json"],
  "workspaces": ["/absolute/path/to/workspace"],
  "subscription_only": true,
  "no_paid_fallback": true,
  "turn_timeout_seconds": 3600
}
```

The driver supplies the MSP arguments and the required session-scoped Cairn
MCP server. The MCP process receives the ordinary session profile path and
the verified native session UUID. The dedicated launcher profile stays with
the Cairn launcher. Muse uses its sandbox defaults and the `denyUnmatched`
approval mode. Operations needing interactive approval are denied.

```sh
chmod 600 "$PWD/muse-launcher.json"
cairn-campaign-launch check --config "$PWD/muse-launcher.json"
python3 scripts/install-campaign-launcher.py --config "$PWD/muse-launcher.json" \
  --home "$CAIRN_HOME" --binary "$PWD/bin/cairn-campaign-launch"
```

These commands configure availability for future campaign planning. The
installer supports `--no-activate` for staging. Inspect the configured slot
and its health with `cairn campaign launchers` using the usual chief profile.

## Recovery and reversal

The launcher records native admission before sending another input. It can
reopen an interrupted session once per runner invocation and continue when
the exact acknowledged turn has a durable completed record. With a lost turn
acknowledgment, a pending approval, or an unsettled delivery, it stops for
reconciliation. A reported provider refusal, content filter or length cutoff
also requires reconciliation, even when the host marks the turn complete.
Check the destination receipt before inferring that work succeeded.
Auth failure and provider quota refusal stop the role on the
selected subscription. The launcher strips inherited API keys and provider
overrides. The selected account supplies its native OAuth credentials.

Cancel or close the affected campaign using the
[campaign stop procedure](campaign-start.md#turn-it-off).
To remove its launcher after the roles have stopped, run:

```sh
python3 scripts/install-campaign-launcher.py --uninstall --name muse-subscription \
  --home "$CAIRN_HOME"
```

Cairn stores the native session logs under the configured state directory in
`muse-native/`. Keep these logs private while assessing a failed or
interrupted role.

The installed Muse image was checked offline with its deterministic echo
provider for the MSP handshake, the scoped MCP server, two turns, and exact
cold resume. Fake-process tests exercise account admission, registration,
binding, provider refusal, interruption and cancellation. Live subscription
inference, allowance and model-driven tool approval require separate
verification on an authorized role.
