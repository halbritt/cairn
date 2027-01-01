# 0004 — Hermes extension path

Status: recommended, 2026-09-13. Source: decision receipt `cairn-hermes-plan-2026-09-13`.
For the current contract, see [Hermes shared memory](../hermes-lifecycle.md).

## Question

Which Hermes extension path should be probed first for Cairn recall and selected capture while preserving native memory and reusing the existing lifecycle engine?

## Decision

Provider plugin plus pre-turn hook, verified first.

## Options not taken

- Deferred: MCP and skill alone.
- Deferred: Hooks-only plugin.

## Authority

Owner requested a Hermes integration plan, then explicitly selected CLI and messaging gateways for the first integration.

## Reopen when

- Native callback or provider registration differs from source.
- Retained API context cannot be bounded using supported interfaces.
- An existing external provider must remain active, or a configured gateway lacks a required lifecycle callback.

## Update — 2027-01-01

Hermes Agent v1.1.0+ introduced the public `hermes_sdk`, where memory-only
packages (`Plugin.memory(CairnProvider)`) do not bind hooks or LLM request
middleware. The core `cairn` memory provider now uses `MemoryProvider` callbacks
(`on_turn_start`, `prefetch`, `sync_turn`, `on_pre_compress`, `on_session_end`,
`on_session_switch`) with zero private Hermes Core imports. Optional companion
`cairn-controls` uses `hermes_sdk` command and hook decorators for `/cairn`
controls, live per-session working directory tracking, bare `continue` recall
and pre-`/compress` retry (retaining a private `hermes_state.SessionDB` read for
exact retry digest checks), while `cairn-coordination` stays separate on private
gateway internals. See [Hermes shared memory](../hermes-lifecycle.md).
