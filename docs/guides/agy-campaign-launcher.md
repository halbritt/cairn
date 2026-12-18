# Managed Agy campaign roles

The campaign launcher can start a headless Antigravity CLI conversation and
return to it for later Cairn requests. Use the [Agy launcher example](../../examples/agy-campaign-launcher.json)
with the profiles and installer in [Start a campaign](campaign-start.md).
Use the service account that already owns the Google AI Ultra sign-in.

## Before installing

1. Find the absolute path to `agy` with `command -v agy`. Put that path in
   `command` as its sole entry.
2. As the service user, run `agy login --status`, `agy models` and
   `agy usage --json`. Confirm a Google OAuth sign-in, the requested model
   identifier and available quota in the Gemini group. Cairn's readiness check
   uses the local consumer OAuth file and settings. The provider reports the
   account's live quota. [Antigravity CLI model quotas](https://antigravity.google/docs/cli/commands/usage/)
3. Stage the Agy native Cairn hook for the same socket and collection, using
   the launcher example's `coordination_binding` and `session_token_file`.
   Use a different profile for `token_file`; the launcher uses it to claim
   and bind roles. The Agy hook writes the role's session receipt.
4. Fill in the example's absolute paths and choose the workspaces this
   launcher may use. Run `cairn-campaign-launch check --config /absolute/path/to/agy-campaign.json`
   before installing. Follow the [campaign setup guide](campaign-start.md)
   to enable the user service and check its status.

The Agy launcher requires both `subscription_only` and `no_paid_fallback`.
Cairn runs the CLI with the pinned model and an invocation-only
`useG1Credits: false` override. A model identifier such as
`gemini-4-carbon-high` selects the effort as part of the model. If you set
`agy_effort`, it must match that suffix. The launcher strips provider endpoint,
API-key and alternate account variables from the turn. The CLI uses the
existing consumer OAuth sign-in in its standard user configuration.
[Antigravity CLI flags and settings](https://antigravity.google/docs/cli/reference/)

## Operation and rollback

An initial turn gets a new conversation in an embedded Agy server. Later
turns use the exact conversation UUID and the same requested model. The
standalone terminal launcher stays disabled for this setup. A valid managed
role context admits the native hook for each campaign turn.

To qualify the binding, use a disposable campaign with a bounded assignment,
send a second request after the first reply, and inspect the causal reply,
native conversation UUID and exact model. Exercise cancellation and confirm
that the role's systemd scope and Cairn session retire. Check recovery from an
interrupted bound turn with the supervisor's recorded attempt and UUID.
Observe that each requested action is completed once.

An authentication or quota failure stops the role. Cairn uses the native
terminal provider error when the CLI reports it. A timeout with a partial
result can omit the provider error and still stops the role. Inspect the
subscription sign-in and quota before bringing the launcher back into use.

To roll back this launcher, use the installer described in the campaign guide
with `--uninstall --name agy-campaign --home "$CAIRN_HOME"`. The installer
withdraws the launcher and stops its owned roles. Follow the documented
installer rollback for the distinct profile or native binding you staged.
