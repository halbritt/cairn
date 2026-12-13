---
name: cairn-coordinator
description: Use when asked to delegate through Cairn, preview or start a staffed campaign, act as its lead or dispatcher, or recover, review and close a team.
---

# Coordinate work with Cairn

Keep the user's objective, allowed actions, limits, evidence standard and
integration owner with the assignment. Respect configured model routes and
cost limits. A preview ends before any send, reservation or launch.

Use the current session's messaging tools. Confirm identity with
`cairn_agents` using `{"agent":"self"}`. If automatic lookup fails, look up
your known agent UUID using `agent`. Supply the session's own known
`agent_id` and `execution_id` only on tools that accept those fields,
such as `cairn_campaign`. If messaging tools are missing, use an existing
authenticated CLI session or report the missing connection. Report missing registration or capacity. Never
invent sessions, take another inbox or bypass a refused route.

## One assignment

For a single bounded task, resolve the intended live recipient with
`cairn_agents`. Send `cairn_send` with `kind: request`, exact `to`, a fresh
`request_id` UUID, `body`, a short `summary` and explicit `shareable`.
Include inputs, allowed changes, expected output and deadline. Keep the
event ID. Use `cairn_event_status` to check handling and match the response's
`causation_id` to that event. Read the actual result before accepting it.
Retry uncertain sends with identical arguments and UUID.

## Staff a campaign as the requesting session

Use `cairn_campaign` with top-level `action` and an action-specific `params`
object. Call `{"action":"help"}` for the installed contract. CLI equivalents
are under `cairn campaign --help`. For a resumed task, check `list` and
`status` for the existing start before creating one.

1. Preview with the project, absolute worker workspace, permitted
   sensitivity (`local` or `shareable`) and any requested `overrides`.
   Examine `ready`, `assignments`, `blockers` and `snapshot_id`. Check the
   lead, builder, independent reviewer, documentarian and optional
   dispatch against the user's constraints. The chief stays outside this
   team. For cross-model review, verify distinct, known builder and reviewer
   models. Set `overrides.require_cross_model_review` to true to ask the
   selector to enforce this across starts and retries. Check the effective
   setting and any `cross_model_unavailable` blocker. Use
   `overrides.roles.builder.required_model` and
   `overrides.roles.reviewer.required_model` to constrain the preview when
   needed. Check model and route provenance. Report any uncertainty when
   a session only reports its own model or the route is unverified.
   Report any shortfall and stop if blocked or asked only to preview.
2. For authorized execution, use `start` with the same inputs plus
   `campaign`, a self-contained `description` and `expected_snapshot_id`
   set to the preview digest. Include scope, review criteria and reporting
   instructions in the description. Supply a new top-level `request_id`
   UUID for each mutation. Save it before sending and reuse it with identical
   arguments on uncertain outcomes. To locate a lost start, match `chief`
   and `chief_request_id` in `list` across all states. On snapshot conflict,
   preview again and check the changed roster before proceeding.
3. Keep the returned `start_id` with the originating conversation. Use
   `status` with that ID. The selected lead must accept. Check enrollment
   and blockers before promising work is underway. The launcher starts
   configured headless roles. Avoid launching duplicate workers manually.
   For a failed role inspect its attempt and live execution. Preview a
   targeted retry with `start_id` and `roles` before an authorized `retry`.
   Replacing a failed, already accepted lead requires root handoff and
   reconciliation.
4. Read `result` with `start_id` and check `result.outcome`. A completed
   start can have a failed or abandoned outcome.
   Follow `result.result` to its exact `record_id` and `version` using
   `cairn_history`. Report what passed, unresolved findings and the
   reference back to the requester. Distinguish implementation, review,
   integration and deployment.

## Lead or dispatch a staffed team

Only the selected lead calls `accept` with `start_id` after checking the
brief and capacity, or `decline` with a reason. Check `status` for enrolled
roles. Delegate to the enrolled members. Set `campaign` on `cairn_send`
for campaign work. Use the campaign ledger to track assignments and results. Give editors separate work areas and clear ownership.
Give the independent reviewer the task, acceptance criteria, base and exact
candidate, reproduction steps and authorized evidence references. Recheck the
models and request an independent verdict tied to that revision. Have the
documentarian capture the verified outcome. Resolve material findings
and recheck the changed candidate before reporting completion.

For dispatch, forward the assignment, complete the routing request promptly
with its event ID, then forward the worker's eventual answer separately as
a notice with the exact source and appropriate `action`. Holding the first
request open can delay the reply in the same inbox. Follow host instructions
for claimed deliveries. In MCP, `cairn_complete` normally sends a request's
response. Check for a pending reply. Acknowledge notices and responses.

As lead, record `result` with `start_id`, `outcome` (`completed`, `failed` or
`abandoned`), `summary` and `result: {record_id, version}` pointing to the
verified report. Once finished, close the team separately using the lead's
CLI session with `cairn team set-campaign --campaign NAME --inactive` and
a fresh `--request-id` UUID plus the configured connection, collection and
session flags. Confirm inactivity with `cairn team get --campaign NAME`.
If the CLI is unavailable or the headless lead has exited, report the pending
close to the lead or operator. Check released capacity and leave borrowed
sessions running.
