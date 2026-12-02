-- Transition journal of the campaign ledger (CAIRN-915, owner decision 4 of
-- the swarm factory UI, 2026-11-30): one record for each change of a ledger
-- item's status, with its own time. Shift activity dates "completed" and
-- "decided" from these records only, never from updated_at or a linked event.
-- The first record is the cutover; nothing before it is reconstructed.
--
-- Reverse (drops only the journal; the ledger is unchanged):
--   DROP TRIGGER campaign_ledger_transition ON cairn.campaign_ledger_item;
--   DROP TABLE cairn.campaign_ledger_transition;
--   DROP FUNCTION cairn.record_campaign_ledger_transition();
--   DROP FUNCTION cairn.immutable_campaign_ledger_transition();
--   DELETE FROM public.cairn_migration WHERE version=97;

UPDATE cairn.restore_admission SET paused=paused WHERE singleton;

CREATE TABLE cairn.campaign_ledger_transition (
    transition_id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    repo text NOT NULL,
    campaign text NOT NULL,
    kind text NOT NULL CHECK (kind IN ('assignment', 'decision', 'blocker', 'hold')),
    item_key text NOT NULL,
    revision bigint NOT NULL CHECK (revision >= 1),
    old_status text,
    new_status text NOT NULL,
    owner text NOT NULL,
    summary text NOT NULL,
    changed_by text NOT NULL,
    changed_at timestamptz NOT NULL,
    CHECK (old_status IS DISTINCT FROM new_status),
    FOREIGN KEY (repo, campaign) REFERENCES cairn.agent_team_campaign(repo, campaign) ON DELETE CASCADE
);

CREATE INDEX campaign_ledger_transition_time_idx
    ON cairn.campaign_ledger_transition(repo, changed_at DESC);

-- A record is added and never changed. Deleting a campaign still removes its
-- journal with it.
CREATE FUNCTION cairn.immutable_campaign_ledger_transition() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'campaign ledger transitions are append-only';
END $$;

CREATE TRIGGER immutable_campaign_ledger_transition BEFORE UPDATE ON cairn.campaign_ledger_transition
    FOR EACH ROW EXECUTE FUNCTION cairn.immutable_campaign_ledger_transition();

-- Every writer of the ledger goes through this trigger, so no write path can
-- change a status without its record. An edit that keeps the status (summary,
-- owner, a handoff) writes nothing.
CREATE FUNCTION cairn.record_campaign_ledger_transition() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'INSERT' OR OLD.status IS DISTINCT FROM NEW.status THEN
        INSERT INTO cairn.campaign_ledger_transition(repo, campaign, kind, item_key, revision,
            old_status, new_status, owner, summary, changed_by, changed_at)
        VALUES (NEW.repo, NEW.campaign, NEW.kind, NEW.item_key, NEW.revision,
            CASE WHEN TG_OP = 'UPDATE' THEN OLD.status END, NEW.status, NEW.owner, NEW.summary,
            NEW.updated_by, clock_timestamp());
    END IF;
    RETURN NULL;
END $$;

CREATE TRIGGER campaign_ledger_transition AFTER INSERT OR UPDATE OF status ON cairn.campaign_ledger_item
    FOR EACH ROW EXECUTE FUNCTION cairn.record_campaign_ledger_transition();
