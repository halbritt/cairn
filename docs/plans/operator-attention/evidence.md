# Evidence behind the redesign

[Decision brief](README.md) · [Interaction specification](specification.md) · [Delivery plan](implementation.md)

## Ranked problems the design addresses

1. Plant and Needs combine human-addressed requests with maintenance a human *can* perform. An actionable choice needs an accountable decision owner, named effect and time-to-act.
2. Line shows objective and tickets, Station shows deliveries, and Shift shows activity. An operator investigating success must connect the instruction, target artifact, executor and independent evidence. Keep those associations together in the issue.
3. Chronology makes a returning owner reconstruct what materially changed. Preserve the current decision, prior rationale, selected scope and outstanding check.
4. The existing selected-row detail, focus return, scoped message read and specialized inspection routes work well. Reuse them for deeper investigation.

The signed-in walkthrough, inspected revisions, screenshots, model identities and critique are in the owner-local council record at `~/council-artifacts/cairn-attention-design-20261204/review/council.md`. The prototype uses fictional people, objectives and records.

## Boundaries and source map

- The owner wants routine coordination to consume little human attention. Campaigns may organize in different ways. A human or authorized agent owns each consequential decision. The view reads, explains and routes explicitly authorized operations. Plane remains the task tracker and Herdr owns sessions. [Kernel boundary](../../decisions/0022-kernel-boundary-and-swarm-view.md) · [Accepted Swarm controls](../../decisions/0025-swarm-view-factory-and-host-reads.md)
- Plant and Needs already distinguish gates, standing rows, waiting agents, and hidden rows. Their current failure groups are based on a kind, dependency or line. A grouped failure code alone supplies insufficient evidence for a common cause. [Needs projection](../../../core/swarm_plant_needs.go) · [Shipped operator rules and endpoints](../../swarm-view.md)
- The store checks the operator principal, delivery scope and expected state. A causal reply can resume a waiting sender. A separate acknowledgment settles the eligible delivery in inbox order. A source report, even when correctly delivered, may be wrong about the world. [Operator inbox](../../../core/swarm_factory_inbox.go) · [Needs HTTP actions](../../../cmd/cairn/swarm_factory_needs.go)
- The browser already supports selected-row URLs, focus restoration and separate scoped message reads. Shift provides chronological inspection, Line objective context, and Station a participant's work and messages. [Needs browser](../../../web/swarmview/needs.js) · [Navigation guide](../../guides/swarm-navigation.md) · [Record version retrieval](../../record-history.md)

## External patterns considered

| Reference | Adopt | Where the analogy stops |
|---|---|---|
| [Google SRE, Monitoring Distributed Systems](https://sre.google/sre-book/monitoring-distributed-systems/) | Interrupt for an actionable symptom affecting an objective. Keep cause-level diagnostics behind it. | A human judgment about a release can matter before a measurable outage. The product also needs an explicit decision owner. |
| [Prometheus Alertmanager](https://prometheus.io/docs/alerting/latest/alertmanager/) | Group known-related observations and distinguish suppressing a notification from resolving its cause. | Broad label matching can conceal independent choices. Require an explicit case link or confirmed identity and retain the membership list. |
| [GOV.UK, Check answers](https://design-system.service.gov.uk/patterns/check-answers/) | Put the object, choice and consequences together immediately before confirmation. Return from changing the choice with context retained. | Applying this to every drill-down would increase work. Use confirmation for the scoped write, keep evidence reads direct. |
