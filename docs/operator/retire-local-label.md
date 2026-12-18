# Upgrade a store that used local-only notes

**Migration 120 makes previously local notes and evidence available to hosted
agents with access to the collection.** The change also covers existing
campaigns, starts, workstream updates, checkpoints, documents and events.
A hosted client can receive eligible content as soon as access resumes.
Restoring a backup cannot recall content already delivered.

If your agents use only local models, the upgrade adds no hosted profile
or server. You lose the ability to reserve individual records for those
models. Check which profiles, memory views, embedding servers, rerankers
and evaluation jobs can receive the collection. Keep secrets, private Council
material and other content that must remain on one machine out of Cairn.

## Check the old store

Use the old operator tools while the store still has its old schema. Review
what the upgrade will expose. The following read-only checks apply to a
store at schema 118 or 119 and return counts without note or event bodies.

```sql
SELECT count(*) AS local_notes FROM cairn.memory_record WHERE sensitivity = 'local';
SELECT count(*) AS local_evidence FROM cairn.evidence WHERE sensitivity = 'local';

SELECT d.state, count(*) AS blocked_deliveries
FROM cairn.agent_delivery d JOIN cairn.agent_event e USING (event_id)
WHERE e.sensitivity = 'local' AND d.state IN ('pending', 'leased')
GROUP BY d.state;

SELECT count(*) AS document_collisions FROM (
  SELECT repo, doc_key FROM cairn.documentarian_document
  GROUP BY repo, doc_key HAVING count(*) > 1
) docs;
SELECT count(*) AS outstanding_quiet_notices
FROM cairn.agent_organic_notice n JOIN cairn.agent_event e USING (event_id)
LEFT JOIN cairn.agent_delivery d ON d.delivery_id=n.reserved_delivery_id
WHERE e.sensitivity='local' AND
  (n.state='queued' OR (n.state IN ('admitted','flushed') AND d.delivery_id IS NULL));
```

The first two counts describe the conversion. The delivery query must
return no rows and the last two counts must be zero.

- Have the original recipients resolve pending or leased deliveries using
  the previous binary and normal [event handling](../agent-event-fabric.md).
  A lease expiring may leave the delivery pending. Check again.
- Follow the [quiet notice retirement procedure](work-coordination.md#inspect-historical-quiet-notices)
  for any outstanding notices.
- Ask the responsible campaign operator to reconcile duplicate document keys
  on the old store. Preserve both histories. For transient provider failures
  the migration keeps the newest observation per campaign, preferring the
  shared one when the times are equal.

## Upgrade and verify

1. Stop the API, schedulers, supervisors and all direct store clients.
   Repeat the blocker checks once writes have stopped. Keep a verified
   [backup and external checkpoint](maintenance.md#back-up-a-managed-local-store)
   with the matching old binaries and configuration.
2. Follow [the schema upgrade procedure](maintenance.md#upgrade-the-schema).
   Use the new binary to run `cairn migrate` before resuming clients. If the
   migration refuses, resolve the reported blocker on the previous version
   and repeat the checks. Do not edit migration records or bypass the checks.
3. Verify migration 120 is recorded. Compare the audit counts below with
   the two original counts before allowing further writes. The tables retain
   identifiers only and rows disappear with their source.
4. Restart the upgraded services. Check a known non-sensitive note with an
   authorized hosted profile. Verify the record ID and version on pull.
   Confirm campaign access and routing with the intended recipients.

```sql
SELECT version FROM public.cairn_migration WHERE version = 120;
SELECT count(*) FROM cairn.former_local_note;
SELECT count(*) FROM cairn.former_local_evidence;
```

## Compatibility and access

Existing clients can still send `--shareable`, campaign or status `--local`,
MCP `shareable` and legacy `sensitivity` values where those inputs were
supported. They no longer restrict record access. Keep retry arguments
identical. A compatibility response can repeat a requested label. New
stored records use `shareable` regardless of that request.

Note bodies and versions stay intact. Existing sealed receipts keep their
original facts and destination for replay. Collection permissions, scope,
forgetting, recipient and session visibility, registration destination,
receipt ownership and local operator privileges still apply. The separate
[review choice for failure signatures](../failure-signature-search.md)
and permission to contact embedding servers also remain in effect.

## Reverse the upgrade

Keep every client offline. Restore the pre-upgrade backup, matching old
binaries and configuration together using the
[isolated restore procedure](maintenance.md#restore-into-isolation) for
that version. Reconcile later activity before resuming service. The two
audit tables alone cannot reconstruct event or campaign state. Downgrading
the executable alone leaves it incompatible with the migrated store.
