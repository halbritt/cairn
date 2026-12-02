# 0026 — The synthetic token-efficiency panel is removed

Status: accepted by the owner, 2026-12-02 (CAIRN-227). Supersedes the synthetic
panel direction in [0017 — Token-efficiency experiments](0017-token-efficiency-experiments.md).

## Question

Should the repository keep the synthetic CAIRN-227 token-efficiency panel:
`trials/token-efficiency/`, `core/token_efficiency_panel_*_test.go`, the panel
controller, gate, preflight, ordinary-task receipt, and `check_panel_*`
disposable probes?

## Decision

No. The owner retired the entire token-efficiency panel, its fixtures, scripts,
obsolete panel tests, and panel documentation.

Direct store and local API invariants that were only exercised through the
panel fixtures (such as cross-receiver `ClaimSessionInbox` isolation, fresh
`Store` view claim replay, `CompleteEvent` draft idempotency conflicts, and
fail-closed `/v1/index` `OPEN_CONFLICT` responses) are kept as small direct
tests in `core/` and `localapi/`.

## What was removed

- `trials/token-efficiency/` (`FIXTURE.json`, `README.md`)
- `core/token_efficiency_panel_*_test.go` (all 8 panel test files)
- `scripts/token_efficiency_gate.py`, `scripts/token_efficiency_panel_controller.py`,
  `scripts/token_efficiency_single_workflow.py`, `scripts/preflight_token_efficiency_panel.py`,
  `scripts/ordinary_task_receipt.py`, their unit tests, `scripts/check_token_efficiency_panel_controller.py`,
  and all 9 `scripts/check_panel_*.py` probes
- Panel workflow invocations from `scripts/test-postgres.sh` and fixture
  couplings from `scripts/check_codex_full_inbox_native.py`,
  `scripts/check_work_wait_native.py`, and `scripts/check_agent_coordination.py`

The last commit that holds the removed files is `c5264130`.

## Options not taken

- Keep the 37-workflow panel controller and probes running in `scripts/test-postgres.sh`.
  They materialized synthetic fixture cases without running a model actor or
  grading task outcomes, and added substantial integration runtime.

## Reopen when

The owner requests a new measurement of context or coordination efficiency;
start from [CAIRN-807](../roadmap.md#larger-agent-teams-within-the-context-limit-cairn-807)
and live telemetry rather than this synthetic panel.
