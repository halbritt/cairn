-- Current custody lives on the single locked ledger row. No lease ticks in
-- the status transition journal, and no change to assignment identity.
SET LOCAL lock_timeout = '5s';

ALTER TABLE cairn.campaign_ledger_item
    ADD COLUMN custody_execution uuid,
    ADD COLUMN custody_until timestamptz;

-- Give existing open work one grace interval at cutover. Never attach it to
-- an execution registered after cutover. A stopped execution is unavailable.
UPDATE cairn.campaign_ledger_item i
SET custody_until = statement_timestamp() + interval '30 minutes',
    custody_execution = (SELECT a.execution_id FROM cairn.agent_session a
                         WHERE a.repo=i.repo AND 'agent/'||a.agent_id::text=i.owner)
WHERE kind <> 'constraint' AND status IN ('planned','dispatched','in_progress','review','open','escalated','active');

-- Covers both ledger writes and explicit coordinator/dispatch succession.
-- Only the Store may reset a lapsed grant to the same owner (by clearing
-- custody_until with a checked, explicit assignment).
CREATE FUNCTION cairn.set_ledger_custody() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.kind = 'constraint' OR NEW.status NOT IN ('planned','dispatched','in_progress','review','open','escalated','active') THEN
        NEW.custody_execution := NULL;
        NEW.custody_until := NULL;
    ELSIF TG_OP = 'INSERT' OR OLD.owner <> NEW.owner OR NEW.custody_until IS NULL THEN
        SELECT execution_id INTO NEW.custody_execution FROM cairn.agent_session
            WHERE repo=NEW.repo AND 'agent/'||agent_id::text=NEW.owner;
        NEW.custody_until := clock_timestamp() + interval '30 minutes';
    ELSIF NEW.updated_by = NEW.owner AND OLD.custody_until > clock_timestamp()
          AND (NEW.status, NEW.summary, NEW.detail, NEW.result_record_id, NEW.result_version)
              IS DISTINCT FROM (OLD.status, OLD.summary, OLD.detail, OLD.result_record_id, OLD.result_version) THEN
        NEW.custody_until := clock_timestamp() + interval '30 minutes';
    END IF;
    RETURN NEW;
END $$;

CREATE TRIGGER set_ledger_custody BEFORE INSERT OR UPDATE ON cairn.campaign_ledger_item
    FOR EACH ROW EXECUTE FUNCTION cairn.set_ledger_custody();
