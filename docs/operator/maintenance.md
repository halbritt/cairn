# Maintain and recover a Cairn store

Keep database backups and the external records needed to assess a restore.
A PostgreSQL dump alone cannot tell you which restrictions or external effects
occurred after it was taken. Cairn's restore workflow checks known audit history
and keeps ordinary consumers fenced until explicit admission.

## Upgrade the schema

Before crossing schema 120, review [the change to local-only notes](retire-local-label.md).
The upgrade makes previously local records available to eligible hosted clients.
Check for unresolved deliveries and duplicate documentarian keys first.

Back up the store and stop every running API, scheduler, wake supervisor,
dispatch, and consumer process before a planned migration. Build the matching
Cairn executable, configure its intended database, and run:

```sh
cairn migrate
```

`cairn store init` and every start of the managed store through
`scripts/local-store.sh start`, including `deploy/cairn-store.service`, also run
`cairn migrate`. The service uses the binary named by `CAIRN_BINARY`
(`~/.local/bin/cairn` in the shipped unit). Installing a new binary at that path
therefore migrates the store at its next start. Stop the dependent services
before you replace the binary, not only before a manual `cairn migrate`.

Allow a maintenance window for migration 119. Its GIN index covers all
retained record versions, and writes wait for the build. The migration waits
up to five seconds for a busy table lock. The CLI allows 20 minutes for the
migration itself, including when called from `cairn store init`. The shipped
`cairn-store.service` allows 22 minutes for startup. If an older unit still
limits startup to 90 seconds, update it or run the migration separately with
the database running and all dependent processes stopped.

Migrations live in `core/schema/`. They use a migration lock and transactional
application. Binaries that implement schema compatibility checks run them at store
opening and transaction entry; direct-pool helpers can bypass transaction checks.
Older binaries that lack compatibility checks can still accept ordinary writes
after a schema upgrade even when their `migrate` command refuses.
The `cairn.restore_admission` tuple-update barrier in migration 080, migration
084 and many later migrations covers only transactions that enter
`restore_admission`. Neither mechanism replaces stopping
and upgrading every old direct-store process; see
[event admission rollout](event-admission-rollout.md#1-upgrade-the-store).
A failure must be investigated before restarting dependent services;
do not remove migration checks or alter recorded checksums to force acceptance.
Validate changes locally using disposable databases, as described in
[developer testing](../developer/testing.md).

## Reverse the dispatch role (migration 114)

Prefer a forward fix. The reverse note in
`core/schema/114_campaign_dispatch_role.sql` says to retire every dispatch
binding and member first, but that is not enough, and the migration file stays
unchanged because its checksum is recorded. Retirement (`team set-member
--inactive` on the holder, or closing the campaign with
`cairn team set-campaign --campaign NAME --inactive`) only marks rows inactive: the
dispatch member row keeps `role='dispatch'` and the binding keeps its holder
execution. Restoring the pre-114 `agent_team_member_role_check` and
`documentarian_execution_required` checks fails on those rows, so they must be
deleted. To reverse the migration:

1. Retire every dispatch holder, so its reports, ledger items and pending
   deliveries move to the Lead. Both counts must then be zero:

   ```sql
   SELECT count(*) FROM cairn.agent_team_member WHERE role='dispatch' AND active;
   SELECT count(*) FROM cairn.campaign_role_binding WHERE role_name='dispatch' AND binding_active;
   ```

2. Back up the store and stop every process listed in
   [Upgrade the schema](#upgrade-the-schema). Reverse any later migration
   first.
3. Delete the retired dispatch rows and reverse the schema in one
   transaction:

   ```sql
   BEGIN;
   DELETE FROM cairn.campaign_role_binding WHERE role_name='dispatch';
   DELETE FROM cairn.agent_team_member WHERE role='dispatch';
   DROP INDEX cairn.dispatch_active_holder;
   DROP INDEX cairn.agent_team_one_dispatch;
   ALTER TABLE cairn.campaign_role_binding
     DROP COLUMN mandate_record_id, DROP COLUMN mandate_version,
     DROP CONSTRAINT special_role_execution_required,
     ADD CONSTRAINT documentarian_execution_required CHECK (
         (role_name='documentarian') = (holder_execution_id IS NOT NULL));
   ALTER TABLE cairn.agent_team_member DROP CONSTRAINT agent_team_member_role_check,
     ADD CONSTRAINT agent_team_member_role_check CHECK (
         role IN ('root','lead','worker','documentarian') AND ((role='root') = (lead IS NULL)));
   DELETE FROM public.cairn_migration WHERE version=114;
   COMMIT;
   ```

The deletes discard dispatch membership history, mandates and binding
revisions; keep the backup if that history matters. Ledger items, transitions
and events that name the former dispatch principal stay. Applying migration
114 again later restarts dispatch binding revisions at 1.

## Back up a managed local store

For a cluster managed by `scripts/local-store.sh`, use Python 3.11 or newer and
run from the matching checkout. The catalog writer uses `hashlib.file_digest`:

```sh
bash scripts/local-store.sh backup
```

The script writes a PostgreSQL custom-format dump, its checksum, and a backup
catalog under `CAIRN_HOME/backups`. The catalog retains the expectation for an
audit checkpoint committed before the dump. Keep the catalog and checksums with
the backup, and retain a trusted copy outside the database being restored.
Verify the dump checksum before using it.

A checkpoint covers selected authority and deletion audit metadata. It does not
verify all note bodies, prove their truth, or establish that no later history is
missing. See [audit checkpoints](../audit-checkpoints.md) for its exact coverage.
For an independently managed PostgreSQL database, use its backup procedure and
retain the corresponding Cairn checkpoint expectation separately.

## Restore into isolation

Use the complete [restore admission procedure](../restore-admission.md), including
its request formats. The sequence is:

1. Stop dispatch and consumers. Restore the database and coordinated artifacts
   into an isolated environment with external execution disabled.
2. Apply current migrations and call `begin-restore` before connecting ordinary
   consumers. A raw database restore does not automatically establish this fence.
3. Inspect trusted external recovery records and reapply known newer
   restrictions using [recovery reapplication](../recovery-reapplication.md).
4. Rebuild required projections, reconcile deletion effects, and run
   `verify-restore` with the external checkpoint, recovery expectations, and
   retained compiler fixtures.
5. Resolve failures, then call `resume-restore` for explicit admission. If any
   collection uses enforced event admission, complete `event-closure-reconcile`
   for the new restore generation before expecting new non-closure publications
   or waits to be admitted; `begin-restore` zeroes existing rate buckets at
   fence time and leaves the new generation unreconciled (see
   [event admission rollout](event-admission-rollout.md#restore-and-generations)).
   Restart consumers only after resume (and any required reconciliation)
   succeeds.

Do not skip verification between reapplication and resume. A successful
verification is a snapshot; it does not itself authorize serving. An old backup
cannot establish whether work ran after it was taken. Reconcile uncertain
external effects before publishing replacement requests.

For larger stores, [recovery bundles](../recovery-bundles.md) provide streamed
exports and inspection. Preserve their manifest digests and every required part
outside the restored database. These records supplement database backups.

## Manage retained diagnostic data

Search evaluations can retain candidate details for replay and diagnosis.
`candidate-retention` can preview eligibility or expire old candidate detail.
`candidate-reclaim` rewrites the table to return space to the filesystem under
the [retention contract](../candidate-retention.md).
They do not provide general note deletion or database cleanup. Review the
request and effect before reclaiming data needed by a restore fixture.

For note removal, distinguish [ordinary deletion](../ordinary-delete.md) from
[audited forgetting](../deletion.md). Editing a note or deleting a current row is
not a substitute for the required effects on retained history and references.

Use normal PostgreSQL monitoring and maintenance for the database itself.
Cairn's tests and recovery reports establish specific checked properties; they are not a live health report for your installation.
