# Choosing subscription workers for a Cairn campaign

`model-ranker staff` answers one question. Which qualified seats can fill **all** the new campaign roles using the effective model order and the remaining subscription allowance? The command makes read-only requests to the local quota service and the signed-in Cairn campaign API. It never starts a worker or reserves a seat.

Start with a fresh operator assessment. Confirm the signed-in account, effort, subscription controls, model identity, exact workspace, permission to do each role, supervision and ability to continue. Exclude seats reserved for other work. Keep this assessment private. Use the active session token **path** only on the command line. The native CLI handles the token.

## Inputs

Read the effective order with `cairn campaign preview` for the same project and workspace. Match the registered launchers, their revisions and slot-specific overrides with `cairn campaign launchers`. Get the account IDs and opaque, recurring window IDs from the local agent-usage service at `http://127.0.0.1:8796/api/machine/quotas/v1`. No display label is parsed. A route name alone cannot identify the billing account. Use one account ID for all aliases drawing the same allowance.

The following policy illustrates **one seat**. Provide enough individually verified seats and accounts for a complete team. Use the actual assessment time and a short expiry, updating commitments under the same lock used by the admission owner. This example deliberately expires.

```json
{
  "schema": "model-ranker.staff/1",
  "repo": "/srv/example",
  "project": "example",
  "workspace": "/srv/example",
  "max_age_seconds": 300,
  "assessed_at": "2025-01-01T00:00:00Z",
  "valid_until": "2025-01-01T00:05:00Z",
  "seats": {
    "launcher:primary:one": {
      "revision": 2,
      "capacity_key": "primary-one",
      "harness": "codex",
      "model": "example-model",
      "family": "example-family",
      "route": "subscription:example",
      "account": "example",
      "roles": ["builder"]
    }
  },
  "accounts": {
    "example": {
      "source_id": "chatgpt-wham-usage",
      "windows": {
        "quota-window/1/replace-with-the-actual-window-id": {
          "job": 200, "owner": 1500, "outside": 100, "committed": 200,
          "review": 200, "recovery": 200
        }
      }
    }
  }
}
```

Use the same canonical family for model aliases or providers which must be kept apart for independent review. An unslotted launcher uses `launcher:NAME`. A slotted one uses `launcher:NAME:SLOT`. Only explicit exact workspace entries qualify here. Give every observed window its own conservative job estimate and reserves in hundredths of a percentage point. Thus 1500 means 15 percentage points. Charge the full estimated cost for **each** selected seat against **every** window for its account. Use an estimate covering the most expensive eligible role. Include expected outside use and existing commitments. Keep separate capacity for recovery and review. When the cost is unknown, obtain a supervised calibration before including the work.

The selector uses the earlier freshness limit from the policy and the service. Failed observations, ambiguous scope, missing or changed windows, resets, unknown models or stale approvals prevent use. A known empty budget cannot be replaced by another account's allowance. An account with unverifiable windows may require a provider-specific check outside this command. Never infer fresh quota from a reset time. A fresh staffing decision does not authorize replay of a failed operation.

## Two reads before a start

```bash
umask 077
args=(staff --policy "$POLICY" --token-file "$CAIRN_TOKEN_FILE" --session "$AGENT_ID:$EXECUTION_ID")
model-ranker "${args[@]}" > proposal.json &&
  model-ranker "${args[@]}" --expect proposal.json > checked.json &&
  jq -e 'select(.rechecked == true) | {snapshot_id, team, overrides}' checked.json
```

The first read selects the complete team by lowest worst role rank, then lowest sum of ranks, then greatest minimum remaining capacity in jobs. Ties use a stable seat order. Every role must have a listed rank. The builder and reviewer must have different approved families. The command sends narrow overrides through another native preview and compares the actual seats, routes, models and capacity keys. A different native choice stops the proposal. The second read repeats selection with live observations and checks the same policy, snapshot, roster and overrides. A refusal returns exit status 2. Resolve it and make a new proposal before committing work.

For an authorized start keep the admission lock through the last check, reservation and recording of the result. Use the identical scope, the returned `overrides` as the override file and the returned `snapshot_id` as `--expected-snapshot`. Save a stable request ID before submission. On uncertainty read the existing start and reconcile it. The native snapshot protects the staffing inventory. Subscription allowance is observational and can change concurrently outside this process. The admission owner must account for competing use and release commitments on confirmed exit.

This helper is for new teams only. Existing campaigns keep their assignments. To stop using the helper, stop invoking `staff`. It writes no preference, service or schedule.
