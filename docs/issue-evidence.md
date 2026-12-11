# Issue evidence in the Decision Desk

A local operator can bind one open, unanswered direct request in their inbox to one objective, versioned artifact, operation and set of postconditions. The request publisher owns execution. The operator designates a separate verifier. The association survives acknowledgment of the original delivery. A different choice, artifact or deadline can keep its own request and issue. Legacy requests continue to use the existing Needs reply.

## Bind a request

Run `cairn swarm issue-bind` as the local operator who received the request. Supply a JSON object on stdin. Replace the example identifiers with the actual collection, request delivery and principals. Reuse the request UUID and identical JSON to recover an uncertain write.

```json
{
  "repo": "/path/to/collection",
  "request_id": "1dcf0f26-41bd-40cc-82f7-eedc37d2be94",
  "delivery_id": "18b223bf-27e5-4256-bbae-74ea9781cd50",
  "objective": "Publish the reporting archive",
  "artifact": "Snapshot B",
  "artifact_revision": "record:e02ab6d8-c86e-46e6-8871-e611df4ecb58@1",
  "operation": "publish snapshot with disclosure",
  "condition": "snapshot present",
  "additional_conditions": ["gap disclosed"],
  "verifier": "agent/83b8dcac-d235-409f-a60b-d147d4ac8fb9"
}
```

Use `record:<record_id>@<version>` when the request contains the immutable manifest. The store checks the reference against the request event. For an external artifact, use `git:<full lowercase object ID>` or `sha256:<64 lowercase hex digits>`. The verifier checks the identified artifact. Swarm's existing body policy applies to digest-bearing source text and may withhold it. A path, branch or mutable tag alone cannot bind an artifact version.

The verifier must already have a session or publication in the collection. The store authenticates report producers from events and record versions. The binding returns `issue_id` and initial association `revision` 1. The decision owner is the signed-in recipient. Binding grants authority to associate evidence with this issue only.

## Associate and correct observations

An executor or designated verifier sends their own notice directly to the request's operator and names the **issue UUID** as its correlation. A publisher who can inspect the original request can instead name the request event as its cause. Use the existing authenticated publication or campaign send command. A campaign producer can use the following form with its provisioned session flags. Provide a fresh operation key for each distinct report and reuse it for a retry.

```sh
cairn ledger send --token-file "$profile_token_file" --agent-id "$agent_id" \
  --execution-id "$execution_id" --repo "$collection" --campaign "$campaign" \
  --op-key "$report_key" --to "$operator_principal" --kind notice --action none \
  --correlation-id "$issue_id" --summary "Archive manifest check" \
  --plain --shareable --stdin < selected-report.json
```

Publication and association commit together. A causal notice addressed elsewhere, a topic delivery or a third party's proposed match does not join the issue automatically. The operator can associate another station's actual direct notice using `cairn swarm issue-link` with this shape on stdin.

```json
{
  "repo": "/path/to/collection",
  "request_id": "98dabb71-05f4-408a-b736-a66b006c5537",
  "delivery_id": "18b223bf-27e5-4256-bbae-74ea9781cd50",
  "expected_revision": 2,
  "event_id": "98b1cd4f-941e-4de4-b4be-c3f8ec0e02a2",
  "reason": "The index station examined the same manifest"
}
```

To recover the association revision at the local operator CLI, run `cairn swarm issue-revision` with only `repo` and `delivery_id` on stdin. It returns the issue ID and journal revision. To correct a mistaken grouping, submit a new request UUID, the current revision, `"unlink": true` and a reason. The journal preserves the earlier link. To move that source, link it to the correct issue after unlinking. Reusing an exact request returns the earlier committed revision. Reusing its UUID with changed intent or submitting an outdated association revision is refused.

## Record the instruction and check the result

Preview the selected operation, artifact revision, recipient, verifier and **all** required conditions. Send the scoped Needs reply with its existing request UUID, stream and window. Include `"issue":{"issue_id":"…","revision":N}` in the reply to bind the chosen direction and the source revision. The existing summary and body carry the instruction and rationale. Include the issue UUID, versioned target, operation and expected checks in the previewed recipient text. An investigation request to a verifier should identify the execution event to check. When an issue has a qualifying execution event, a designated verifier, `complete` evidence coverage, and is not yet `verified`, the Decision Desk renders **Prepare an investigation request**, which prepares targeted request text naming that execution event, copies it on demand, and links directly to the verifier's Station (or the agent directory). The store checks the reviewed association revision and pinned records in the transaction that publishes the reply. A retry after a lost response uses the original UUID, text and selection.

A bound response records the instruction. Its direct delivery supplies custody. Pending, leased, expired, handled, ignored and failed deliveries convey no executed postcondition. An ordinary unbound response remains identifiable as correspondence.

For typed evidence the selected notice body uses `cairn.issue-report/1`. The following is a verifier's report for one of snapshot B's two conditions. The publisher and recorded time come from the store.

```json
{
  "schema": "cairn.issue-report/1",
  "kind": "check",
  "artifact": "Snapshot B",
  "artifact_revision": "record:e02ab6d8-c86e-46e6-8871-e611df4ecb58@1",
  "operation": "publish snapshot with disclosure",
  "condition": "gap disclosed",
  "method": "compare published coverage disclosure with manifest gap",
  "result": "pass",
  "observed_at": "2026-12-04T21:23:00Z",
  "after": "41332846-03e6-46ac-a79e-a0294ac4f398"
}
```

| Kind | Interpretation |
|---|---|
| `claim` | An attributed statement. A newer material executor claim requires a fresh check. Opposing `pass` and `fail` accounts from executor and verifier expose their exact source IDs. |
| `execution` | The bound executor reports `applied`, names the instruction response event in `after`, and matches the artifact, revision, operation and primary condition. |
| `check` | The independent verifier reports `pass` or `fail`, names the execution event in `after`, supplies a method and names a required condition. Its observation must follow the execution and material claim for that condition. |

Reports with a future observation time cannot qualify. A checker can submit a pre-execution finding for comparison. A free-form “done” remains an observation. A qualifying failure reopens the same issue. A new execution needs new checks. Snapshot B needs both checks before verification. A separate repair of candidate A retains its own owner and issue.

## Read the issue

Signed-in Swarm clients use the following GET routes.

| Request | Response |
|---|---|
| `/api/swarm/issue-evidence` | `issues` with the visible bound request keys, issue IDs, association revisions and states, including requests already acknowledged. |
| `/api/swarm/issue-evidence?key=sent:<delivery UUID>` | Scope, state, coverage, read time, restore generation, exact request, instruction, custody and members. An unavailable anchor returns 404. |
| `/api/swarm/issue-evidence/source?key=sent:<delivery UUID>&event=<event UUID>` | The eligible exact-version body and truncation flag, or `{"withheld":true}`. Inbound raw bodies require a still-open delivery. |

States are `open`, `instructed`, `executed`, `verified`, `reopened` and `unknown`. The association revision changes when membership changes. Refresh detail to observe delivery changes, source edits and independent checks. Compare evidence observation time with its recorded time. A withdrawn, masked or superseded premise cannot establish a fresh verification. Read policy runs before the visible member list and conflict comparison. A restricted member leaves partial coverage. A zero revision withholds the journal position, so the browser cannot use that partial read to preview a bound instruction.

The store records attributable reports. Each producer still performs the actual external operation or verification with its own authority.
