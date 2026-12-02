# 0025 — Swarm View factory screens, host reads, and owner actions

Status: accepted by the owner across 2026-11-27 to 2026-11-30; implemented in the
delivered Swarm View slices (V1–V6, V10; `CAIRN-826` through `CAIRN-833`,
`CAIRN-837`).

## Question

After [decision 0022](0022-kernel-boundary-and-swarm-view.md) kept Cairn as a
read-mostly view over stored state and Herdr panes, which host-local reads,
delivery surfaces, and owner actions should the shipped Swarm View adopt, and
which proposals stay excluded?

## Decisions

1. **Host transcript and conversation-store reads for context room** (owner
   decision, 2026-11-27): `cairn swarm serve` reads local harness transcripts
   and Antigravity conversation stores read-only to report token counts,
   compaction limits, model names, and compaction counts alongside
   Cairn-attributed injection bytes. No message text leaves those readers or is
   stored.
2. **Tailnet door via Tailscale Serve** (owner decision, 2026-11-28):
   `cairn swarm serve` may expose a second door over an owner-only Unix socket
   proxied by Tailscale Serve (`--tailnet-socket`, `--tailnet-origin`,
   `--tailnet-login`, `--tailnet-clients`). Admission requires both the single
   configured `Tailscale-User-Login` and an exact listed device IP in
   `X-Forwarded-For` (excluding addresses of the serving host).
3. **First prompt line on Line and Station** (owner decision, 2026-11-29): while
   a page is subscribed, the view reads the newest eligible first prompt line
   from local `history.jsonl` files (Claude Code, Codex, Antigravity) and starter
   agent messages in Antigravity conversation stores, in memory only, with
   credential-shaped text withheld (`--prompt-lines=false` disables it).
4. **Loopback quota and token readers** (owner decision 1, 2026-11-30):
   `cairn swarm serve` optionally reads host quota (`--usage-url`) and daily
   token (`--tokens-url`) services on loopback, read-only and storing nothing,
   mapped to agent bindings via `--subscriptions`.
5. **Landing notices from `git-land`** (owner decision 2, 2026-11-30):
   `git-land` records verified trunk pushes via `cairn.landing_notice`
   (migration 098, `git-land` profile only) instead of the view server reading
   local Git repositories. Landing notices wake no agent and are not recalled.
6. **Owner actions for agents outside campaigns and causal replies** (owner
   decision 3, 2026-11-30): the operator may send, replace their own notice,
   cancel one pending delivery or wait for any online agent (scoped to that
   exact session execution), cancel one pending request for a stopped session,
   and send one causal reply to an open request in the operator's inbox without
   automatically acknowledging that delivery.
7. **Append-only ledger transition journal** (owner decision 4, 2026-11-30):
   `cairn.campaign_ledger_transition` (migration 097) records ledger item status
   changes by trigger so **Shift activity** dates **completed** and **decided**
   items accurately from cutover forward.
8. **Factory control-room screen hierarchy** (owner decision 5, 2026-11-30):
   Plant (`/`) unifies campaign and project lines under one census, paired with
   Line, Agents (`/agents`), Station (`/agent/agent-N`), Needs you (`/needs`),
   Capacity (`/capacity`), and Shift activity (`/shift`), replacing the removed
   Work View browser server (`CAIRN-837`).

## Options not taken

- **Bulk acknowledgement** (`CAIRN-873`): deferred; owner deliveries are
  acknowledged one at a time in inbox order because each carries its own lease
  and recovery semantics.
- **Pane focus, start, stop, or compact buttons**: rejected to preserve
  [decision 0022](0022-kernel-boundary-and-swarm-view.md); the page names the
  Herdr pane without taking focus or lifecycle control.
- **Cancelling a delivery held by an active turn**: rejected because the outcome
  would remain pending; the page shows who holds the delivery instead.
- **Dollar prices, waiting-chain graphs, synthetic health scores, and inline
  board answering**: rejected; Plane and the board keep their own contracts, and
  Cairn reports only observed counts and ratios.

## Reopen when

The owner requests bulk inbox acknowledgement, changes the kernel boundary after
Striatum-next, or asks to retire or extend host-local readers. For current
behavior, flags, and privacy rules, see [Swarm view](../swarm-view.md).
