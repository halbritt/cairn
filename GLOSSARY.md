# Glossary

Cairn uses these terms in its memory, retrieval, and coordination contracts.

## Memory and retrieval

**Collection**: The repository identity used to scope stored memory. It can be
shared across projects and does not necessarily identify the current checkout.

**Record**: A stored item with an ID, retained revisions, scope,
and attribution. A revision identifies an exact version of its contents.

**Class A**: Ordinary testimony, such as a saved lesson or decision. Its source
can be known while its claim remains unverified.

**Class B**: A qualified claim with supporting evidence and the authority required
for promotion. Qualification does not make every possible use appropriate.

**Class C**: An authorized instruction governed by live grants and applicability.
Saving an ordinary note with instructional wording does not create Class C.

**Scope**: Collection, task, and run labels that restrict applicability. These
labels are not execution attestation.

**Destination**: The client context, such as local or hosted. It affects
operator privileges, routing details and session visibility. Both destinations
can retrieve eligible notes in collections their profile can access.

**Receipt**: Retained retrieval state identifying a context selection, its
conditions, and budget. Exposure does not prove use or usefulness.

**Handle**: An opaque reference for expanding a source under a receipt. Handles
expire and expansion rechecks current eligibility.

**Evidence**: Explicitly captured source material with retained identity and
digest. A citation identifies support; it does not establish that support is
sufficient for a claim.

**Recall window**: An opt-in shared UTF-8 byte allowance across searches,
pulls, and evidence pulls within one task/run context window (migration `111`).
See [recall window](docs/recall-window.md).

**Session source inventory**: A per-session list of exact `record_id:version`
references retained for re-fetching after compaction or resume, without storing
note bodies (migration `112`). See [source inventory](docs/source-inventory.md).

## Coordination

**Event**: A durable publication referring to an exact source record version.
Requests, responses, and notices have different handling contracts.

**Delivery**: One recipient's handling state for an event. A lease grants a
bounded opportunity to handle that delivery.

**Execution UUID**: The current registered execution of an agent session. A new
execution fences stale session activity; the UUID itself is not a credential.

**Event admission policy**: A collection's explicit limits on new event fanout,
outstanding work and publication/delivery rates. `disabled`, `observe` and
`enforce` select whether those limits are inactive, forecast or enforced. See
[event admission](docs/event-admission.md).

**Normal outstanding work**: Ordinary pending or leased deliveries, queued quiet
notices and open unassigned pool requests, counted under the relevant collection,
recipient or producer/recipient limit. Reserved closure deliveries use separate
capacity; pending schedules have their own bound.

**Closure reservation**: Capacity retained for the exact reply to an accepted
request or the terminal notice owed by an accepted wait. It becomes a delivery
charge when consumed and stays charged until that delivery settles. Handling
the original request alone does not release it. See
[closure reservations](docs/closure-reservations.md).

**Rate bucket**: Persistent publication or delivery capacity for an authenticated
producer, validated profile owner or collection. Enforced admission spends tokens
atomically with the publication; PostgreSQL time replenishes them up to the
configured burst. Observe mode does not spend tokens.

**Campaign ticket**: A short-lived work unit tracked inside a campaign via
`cairn ticket` (`open`, `list`, `handoff`, `close`) with explicit acceptance
criteria and disposition, independent of external issue trackers ([decision 0028](docs/decisions/0028-campaign-tickets.md)).

**Documentarian**: An optional subscription-backed campaign editor role (`team
set-member --role documentarian`) that curates a versioned campaign brief and
reusable topic notes from routed proposals. See
[campaign documentarian](docs/guides/campaign-documentarian.md).

**Dispatch**: An optional campaign role (`team set-member --role dispatch`) that
brokers worker coordination traffic for a Lead under a pinned mandate while
leaving final acceptance, holds, and constraints to the Lead. See
[campaign dispatch](docs/guides/campaign-dispatch.md).

**Campaign constraint**: A root- or operator-written ledger entry (`--kind
constraint`) that rides eligible campaign deliveries in `campaign_context` to
carry active rules and corrections.

**Deliverable**: A completed campaign assignment result with stored
`result_role=deliverable` (set via `--item-result-role deliverable` on
`cairn ledger complete`, or `--result-role deliverable` on `cairn ledger set`
and `cairn ticket close`, as distinct from `evidence`) so Swarm Line surfaces it
in **Deliverables**.

## Lifecycle integration

**Lifecycle bundle**:
A versioned release of Cairn's host lifecycle integration, selected and upgraded
as one complete set.

**Inbox recall binding**:
The explicit association between a memory engine, recall bridge, and compatible
memory and coordination configurations, with pinned files and an activation
state. A callback pair retains its first activation decision for the same native
turn or Claude prompt owner.

**Hook admission**:
The one decision whether a lifecycle hook runs: environment guards, the account
home, the event vocabulary, the session identity shape and the privacy-marker
walk. Memory, coordination and bound inbox recall consume the same decision.

**Native session record**:
The host's `cairn.native-session/1` file for one conversation: its registration,
owning process, held inbox attempt and settlement evidence. The NativeSession
module owns its attempt-lifecycle transitions (intend, claim, renew, release,
settle, retire); the key layout is implementation, not interface.

**Native attempt cleanup**:
The Store's interpretation of host observations about a native inbox attempt's
turn, captured tools and terminal scan. Confirmed cancellation and revoked
exclusivity use the same cleanup evidence but remain distinct settlement outcomes.

## Native verification

**Native tool result**:
The result emitted by a harness tool invocation, including its execution status
and output. Fixtures interpret this result separately from the Store state used
to verify delivery and settlement.

## Integration fixtures

**Disposable host**:
A fixture's private database, owner-only home with agent identities, and local
API, created inside a disposable cluster and torn down with it. The host owns
the cluster precondition, the envelope contract and process cleanup; a fixture
keeps only its scenario and assertions.

## Work Coordination

**Work Projection**:
Read-only cache and local view of an external tracker (such as Plane) project
and work items, bound by external tuple.

**Work Association**:
Typed durable link between a work item and a Cairn coordination target (agent
session, execution, event, record version, or request). It does not infer a link
from matching task or project labels.

**Work Annotation**:
Local operator-authored progress report or blocker note attached to a projected
work item without mutating the external issue tracker.

**Metadata Exclusion**:
Pattern-based redaction rule preventing sensitive external metadata from entering
projection storage or resurrection across refreshes.

**Work Artifact** *(writer retired)*:
Historical registered deliverable identity (`work-artifacts/1`, retired under
[decision 0027](docs/decisions/0027-retire-work-advice-and-artifacts.md)). Active
deliverable classification in campaigns stores `result_role=deliverable`
(`--item-result-role deliverable` on `ledger complete`, `--result-role deliverable`
on `ledger set` and `ticket close`), and run-time file fingerprinting uses
`--artifact` ([run artifact evidence](docs/run-artifact-evidence.md)).

**Work Artifact Link** *(writer retired)*:
Historical revisioned relationship from a work item to a registered artifact
revision under `work-artifacts/1` ([decision 0027](docs/decisions/0027-retire-work-advice-and-artifacts.md));
retained records remain inspectable read-only.

**Coordination Wait**:
A durable subscription to a supported predicate on an exact request or response
group. It belongs to an authenticated agent and records the creating execution.
Its terminal state and notification delivery do not establish acceptance of the
underlying task.

**Wait Notification Outbox**:
The durable reservation used to publish a wait's terminal notification after its
state transition. Publication retries retain the original event/source identity.

**Quiet Notice**:
A routine notice queued for a recipient's next supported owner-input boundary.
It does not wake that conversation. Admission requires a verified native
observation; ordinary user-role messages and caller-selected origin fields do
not establish one.

**Advice Job** *(retired)*:
Retired (`work-advice/1`, [decision 0027](docs/decisions/0027-retire-work-advice-and-artifacts.md)).
Formerly a bounded model invocation with request intent, selected input, and
provider identity; retained records remain inspectable/purgeable via
[work coordination](docs/operator/work-coordination.md#disable-settle-and-retire).

**Advice Proposal** *(retired)*:
Retired (`work-advice/1`, [decision 0027](docs/decisions/0027-retire-work-advice-and-artifacts.md)).
Formerly a retained versioned set of proposed work-item changes.

**Advice Application** *(retired)*:
Retired (`work-advice/1`, [decision 0027](docs/decisions/0027-retire-work-advice-and-artifacts.md)).
Formerly an atomic application of selected advice actions with guarded undo.
