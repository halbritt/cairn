-- The local-only label on notes and evidence is removed (CAIRN-1152).
-- Every note and every evidence body becomes readable by every enrolled agent,
-- hosted profiles included. Versions, bodies and sealed receipts are unchanged:
-- a receipt replays from its own facts, not from the current label.
--
-- The ids of the rows that were local are kept, and nothing else, so that the
-- change can be audited and reversed. They leave with their row.
--
-- Reversal requires the matching pre-upgrade backup and binaries. The
-- audit tables alone do not describe every campaign, event and reference.
UPDATE cairn.restore_admission SET paused=paused WHERE singleton;

DO $$
BEGIN
    IF EXISTS (
        SELECT FROM cairn.agent_delivery d JOIN cairn.agent_event e USING (event_id)
        WHERE e.sensitivity='local' AND d.state IN ('pending','leased')
    ) OR EXISTS (
        SELECT FROM cairn.agent_organic_notice n
        JOIN cairn.agent_event e USING (event_id)
        LEFT JOIN cairn.agent_delivery d ON d.delivery_id=n.reserved_delivery_id
        WHERE e.sensitivity='local' AND
            (n.state='queued' OR (n.state IN ('admitted','flushed') AND d.delivery_id IS NULL))
    ) THEN
        RAISE EXCEPTION 'resolve pending or leased local deliveries and queued notices with the previous binary before upgrading';
    END IF;
    IF EXISTS (
        SELECT FROM cairn.documentarian_document GROUP BY repo,doc_key HAVING count(*)>1
    ) THEN
        RAISE EXCEPTION 'conflicting local and shared documentarian keys require reconciliation before upgrading';
    END IF;
END $$;

-- Updating memory_record queues the deferred require_authority check, and a
-- queued check forbids ALTER TABLE on memory_record for the rest of the
-- installing transaction. Check it at each statement here, including what
-- earlier migrations in the same run queued, and restore its initial mode.
SET CONSTRAINTS cairn.require_authority IMMEDIATE;
ALTER TABLE cairn.memory_record ALTER COLUMN sensitivity SET DEFAULT 'shareable';
ALTER TABLE cairn.evidence ALTER COLUMN sensitivity SET DEFAULT 'shareable';

CREATE TABLE cairn.former_local_note (
    record_id uuid PRIMARY KEY REFERENCES cairn.memory_record ON DELETE CASCADE
);
CREATE TABLE cairn.former_local_evidence (
    evidence_id uuid PRIMARY KEY REFERENCES cairn.evidence ON DELETE CASCADE
);
INSERT INTO cairn.former_local_note SELECT record_id FROM cairn.memory_record WHERE sensitivity='local';
INSERT INTO cairn.former_local_evidence SELECT evidence_id FROM cairn.evidence WHERE sensitivity='local';
UPDATE cairn.memory_record SET sensitivity='shareable' WHERE sensitivity='local';
UPDATE cairn.evidence SET sensitivity='shareable' WHERE sensitivity='local';
SET CONSTRAINTS cairn.require_authority DEFERRED;

UPDATE cairn.agent_event SET sensitivity='shareable' WHERE sensitivity='local';
UPDATE cairn.agent_team_campaign SET sensitivity='shareable' WHERE sensitivity='local';
UPDATE cairn.campaign_start SET sensitivity='shareable' WHERE sensitivity='local';
UPDATE cairn.campaign_operation_journal SET sensitivity='shareable' WHERE sensitivity='local';
UPDATE cairn.documentarian_document SET sensitivity='shareable' WHERE sensitivity='local';
-- Failure state is a latest observation per campaign and visibility.
-- Keep the newest observation, preferring the shared row on equal times.
DELETE FROM cairn.documentarian_provider_failure older
USING cairn.documentarian_provider_failure newer
WHERE older.repo=newer.repo AND older.campaign=newer.campaign
  AND (older.observed_at,older.sensitivity='shareable')
    < (newer.observed_at,newer.sensitivity='shareable');
UPDATE cairn.documentarian_provider_failure SET sensitivity='shareable' WHERE sensitivity='local';
UPDATE cairn.workstream_status SET sensitivity='shareable' WHERE sensitivity='local';
UPDATE cairn.workstream_status_history SET sensitivity='shareable' WHERE sensitivity='local';
UPDATE cairn.agent_overdue_checkpoint SET sensitivity='shareable' WHERE sensitivity='local';
