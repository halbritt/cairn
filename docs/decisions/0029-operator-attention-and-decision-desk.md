# 0029 — Operator attention Decision Desk and issue evidence

Status: accepted and implemented across Plant, Needs you, and Decision Desk
issue evidence (`migration 107`; [Swarm view](../swarm-view.md),
[issue evidence](../issue-evidence.md)). Amends operator attention in
[decision 0025](0025-swarm-view-factory-and-host-reads.md).

## Question

How should Swarm View separate explicit human decisions from agent-owned
work and delivery maintenance, trace follow-through to verified outcomes, and
scope device-local return state without turning Swarm into an action controller?

## Decisions

1. **Plant as quiet overview and Needs you as the Decision Desk.** Plant previews
   up to three active human decisions on desktop, or two on phones
   (`human_decision: true`: operator-owned ledger decisions, resolvable board
   questions, and direct decisions), beside the full unresolved count
   (`decisions.count`) and active commitments, while `/needs` renders the full
   filterable queue and groups maintenance alerts under **Inbox and
   maintenance** with nested **Standing rows**.
2. **Issue evidence binds requests to immutable targets and independent checks.**
   An operator binds an open direct request via `cairn swarm issue-bind` (`migration
   107`) with an objective, immutable artifact revision (`record:...@version`,
   `git:...`, or `sha256:...`), operation, postconditions, and designated
   verifier. Scoped instructions record `"issue": {"issue_id": ..., "revision": N}`
   on causal replies; qualifying typed execution reports from the bound executor
   and independent verifier checks (`cairn.issue-report/1`) advance state
   (`open`, `instructed`, `executed`, `verified`, `reopened`, `unknown`) without
   equating delivery acknowledgment, typed `claim` reports, or free-form replies
   with execution or verification (a typed `claim` can change evidence currentness
   and require a fresh check without establishing execution).
3. **Device-local review checkpoints and deferrals.** Browser deferral
   (**Deferred** / revisit time) and returning-operator change digests are keyed to
   `decisions.scope` (`principal`, `collection`, restore `generation`), keeping
   deferred items inside `decisions.count` and resurfacing them early when a
   deadline moves earlier, the decision owner changes, or a check fails.
4. **No new release or lifecycle authority in Swarm.** Confirmation uses
   existing scoped Needs/Station/Line handlers; neither the UI projection nor
   background summaries receive session-control or external release authority.

## Options not taken

- **Cross-device server state for personal deferrals and return cursors:**
  rejected unless a multi-device need emerges; device-local state invalidates
  cleanly on principal, collection, or restore-generation changes.
- **Direct domain release buttons (`Hold release`, `Publish snapshot`) without
  an external adapter:** deferred to [Later](../roadmap.md#later) until an
  external release service supplies revision-bound preview, authorization,
  durable execution receipts, and rollback semantics.

## Reopen when

An external release service provides a verified domain adapter for direct
Swarm actions, cross-device operator deferral sync becomes necessary, or
owner-attention grouping/verification rules change.
