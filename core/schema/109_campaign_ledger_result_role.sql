-- Result role on campaign ledger items (CAIRN-1061): an assignment's single
-- result is either a deliverable (what the campaign produced) or evidence
-- (supporting material, the default). The role is set at completion and does
-- not change result or acceptance semantics. Existing rows read 'evidence'
-- with no backfill, so the Swarm Deliverables view stays trustworthy.
--
-- Reverse (discards recorded roles):
--   DROP INDEX cairn.campaign_ledger_item_deliverable_idx;
--   ALTER TABLE cairn.campaign_ledger_item DROP COLUMN result_role;
--   DELETE FROM public.cairn_migration WHERE version=109;

UPDATE cairn.restore_admission SET paused=paused WHERE singleton;

ALTER TABLE cairn.campaign_ledger_item
    ADD COLUMN result_role text NOT NULL DEFAULT 'evidence'
        CHECK (result_role IN ('deliverable', 'evidence')),
    ADD CONSTRAINT campaign_ledger_item_result_role_kind
        CHECK (kind = 'assignment' OR result_role = 'evidence'),
    ADD CONSTRAINT campaign_ledger_item_deliverable_result
        CHECK (result_role <> 'deliverable' OR result_record_id IS NOT NULL);

CREATE INDEX campaign_ledger_item_deliverable_idx
    ON cairn.campaign_ledger_item(repo, campaign)
    WHERE result_role = 'deliverable';
