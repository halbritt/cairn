-- Campaign constraints and corrections (CAIRN-1056): a `constraint` ledger
-- kind with expiry, close reasons, rejected-approach prose and exact
-- supersession, a complete per-revision history, and a campaign identity
-- bound to events at publish so active constraints ride every dispatch.
--
-- Reverse (discards constraint history and event campaign bindings; ledger
-- rows of kind 'constraint' must be removed first):
--   DROP TRIGGER campaign_constraint_revision ON cairn.campaign_ledger_item;
--   DROP TABLE cairn.campaign_constraint_revision;
--   DROP FUNCTION cairn.record_campaign_constraint_revision();
--   DROP FUNCTION cairn.immutable_campaign_constraint_revision();
--   ALTER TABLE cairn.agent_event DROP COLUMN campaign;
--   ALTER TABLE cairn.campaign_ledger_item
--     DROP COLUMN expires_at, DROP COLUMN close_reason,
--     DROP COLUMN replaces, DROP COLUMN supersedes_key,
--     DROP COLUMN supersedes_revision;
--   (restore the 093/097/110 kind and status checks)
--   DELETE FROM public.cairn_migration WHERE version=113;

UPDATE cairn.restore_admission SET paused=paused WHERE singleton;

ALTER TABLE cairn.campaign_ledger_item
    ADD COLUMN expires_at timestamptz,
    ADD COLUMN close_reason text NOT NULL DEFAULT '' CHECK (octet_length(close_reason) <= 280),
    ADD COLUMN replaces text NOT NULL DEFAULT '' CHECK (octet_length(replaces) <= 2048),
    ADD COLUMN supersedes_key text CHECK (supersedes_key IS NULL OR supersedes_key ~ '^[A-Za-z0-9_.:/-]{1,128}$'),
    ADD COLUMN supersedes_revision bigint CHECK (supersedes_revision IS NULL OR supersedes_revision >= 1),
    ADD CONSTRAINT campaign_ledger_item_supersedes_pair
        CHECK ((supersedes_key IS NULL) = (supersedes_revision IS NULL)),
    ADD CONSTRAINT campaign_ledger_item_constraint_terminal_reason
        CHECK (kind <> 'constraint' OR status NOT IN ('superseded', 'expired', 'closed')
               OR octet_length(btrim(close_reason)) >= 1),
    ADD CONSTRAINT campaign_ledger_item_constraint_fields
        CHECK (kind = 'constraint' OR (expires_at IS NULL AND close_reason = '' AND replaces = '' AND supersedes_key IS NULL));

-- Replace the 093 kind/status checks (auto-named) with named checks that
-- also admit the constraint kind.
DO $$
DECLARE c record;
BEGIN
    FOR c IN SELECT conname FROM pg_constraint
             WHERE conrelid = 'cairn.campaign_ledger_item'::regclass AND contype = 'c'
               AND (conname LIKE 'campaign_ledger_item_kind_check%'
                    OR pg_get_constraintdef(oid) LIKE '%planned%')
    LOOP
        EXECUTE 'ALTER TABLE cairn.campaign_ledger_item DROP CONSTRAINT ' || quote_ident(c.conname);
    END LOOP;
END $$;

ALTER TABLE cairn.campaign_ledger_item
    ADD CONSTRAINT campaign_ledger_item_kind_check
        CHECK (kind IN ('assignment', 'decision', 'blocker', 'hold', 'constraint')),
    ADD CONSTRAINT campaign_ledger_item_status_check
        CHECK (
            (kind = 'assignment' AND status IN ('planned', 'dispatched', 'in_progress', 'review', 'completed', 'cancelled')) OR
            (kind = 'decision' AND status IN ('open', 'settled', 'superseded')) OR
            (kind = 'blocker' AND status IN ('open', 'escalated', 'resolved')) OR
            (kind = 'hold' AND status IN ('active', 'released')) OR
            (kind = 'constraint' AND status IN ('active', 'superseded', 'expired', 'closed'))
        );

DO $$
DECLARE c record;
BEGIN
    FOR c IN SELECT conname FROM pg_constraint
             WHERE conrelid = 'cairn.campaign_ledger_transition'::regclass AND contype = 'c'
               AND conname LIKE 'campaign_ledger_transition_kind_check%'
    LOOP
        EXECUTE 'ALTER TABLE cairn.campaign_ledger_transition DROP CONSTRAINT ' || quote_ident(c.conname);
    END LOOP;
END $$;

ALTER TABLE cairn.campaign_ledger_transition
    ADD CONSTRAINT campaign_ledger_transition_kind_check
        CHECK (kind IN ('assignment', 'decision', 'blocker', 'hold', 'constraint'));

DO $$
DECLARE c record;
BEGIN
    FOR c IN SELECT conname FROM pg_constraint
             WHERE conrelid = 'cairn.campaign_delivery_baseline'::regclass AND contype = 'c'
               AND conname LIKE 'campaign_delivery_baseline_kind_check%'
    LOOP
        EXECUTE 'ALTER TABLE cairn.campaign_delivery_baseline DROP CONSTRAINT ' || quote_ident(c.conname);
    END LOOP;
END $$;

ALTER TABLE cairn.campaign_delivery_baseline
    ADD CONSTRAINT campaign_delivery_baseline_kind_check
        CHECK (kind IN ('assignment', 'decision', 'blocker', 'hold', 'constraint'));

CREATE TABLE cairn.campaign_constraint_revision (
    repo text NOT NULL,
    campaign text NOT NULL,
    item_key text NOT NULL CHECK (item_key ~ '^[A-Za-z0-9_.:/-]{1,128}$'),
    revision bigint NOT NULL CHECK (revision >= 1),
    owner text NOT NULL,
    status text NOT NULL CHECK (status IN ('active', 'superseded', 'expired', 'closed')),
    summary text NOT NULL,
    detail text NOT NULL DEFAULT '',
    replaces text NOT NULL DEFAULT '',
    close_reason text NOT NULL DEFAULT '',
    expires_at timestamptz,
    supersedes_key text,
    supersedes_revision bigint,
    source_record_id uuid,
    source_version integer,
    result_record_id uuid,
    result_version integer,
    updated_by text NOT NULL,
    changed_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (repo, campaign, item_key, revision),
    FOREIGN KEY (repo, campaign) REFERENCES cairn.agent_team_campaign(repo, campaign) ON DELETE CASCADE
);

CREATE FUNCTION cairn.immutable_campaign_constraint_revision() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'campaign constraint revisions are append-only';
END $$;

CREATE TRIGGER immutable_campaign_constraint_revision BEFORE UPDATE ON cairn.campaign_constraint_revision
    FOR EACH ROW EXECUTE FUNCTION cairn.immutable_campaign_constraint_revision();

-- Every constraint mutation (including the expiry sweep, which is a plain
-- UPDATE) records its full selected payload here, so correction history is
-- complete even for text-only edits that write no 097 transition.
CREATE FUNCTION cairn.record_campaign_constraint_revision() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.kind = 'constraint' THEN
        INSERT INTO cairn.campaign_constraint_revision(repo, campaign, item_key, revision,
            owner, status, summary, detail, replaces, close_reason, expires_at,
            supersedes_key, supersedes_revision, source_record_id, source_version,
            result_record_id, result_version, updated_by, changed_at)
        VALUES (NEW.repo, NEW.campaign, NEW.item_key, NEW.revision,
            NEW.owner, NEW.status, NEW.summary, NEW.detail, NEW.replaces, NEW.close_reason, NEW.expires_at,
            NEW.supersedes_key, NEW.supersedes_revision, NEW.source_record_id, NEW.source_version,
            NEW.result_record_id, NEW.result_version, NEW.updated_by, clock_timestamp())
        ON CONFLICT (repo, campaign, item_key, revision) DO NOTHING;
    END IF;
    RETURN NULL;
END $$;

CREATE TRIGGER campaign_constraint_revision AFTER INSERT OR UPDATE ON cairn.campaign_ledger_item
    FOR EACH ROW EXECUTE FUNCTION cairn.record_campaign_constraint_revision();

-- Campaign identity bound at publish. MATCH SIMPLE: a NULL campaign passes
-- the composite foreign key, a named one must name a real campaign.
ALTER TABLE cairn.agent_event
    ADD COLUMN campaign text,
    ADD CONSTRAINT agent_event_campaign_fkey
        FOREIGN KEY (repo, campaign) REFERENCES cairn.agent_team_campaign(repo, campaign) ON DELETE SET NULL (campaign);

CREATE INDEX agent_event_campaign_idx ON cairn.agent_event(repo, campaign) WHERE campaign IS NOT NULL;

-- Backfill only where exactly one journaled campaign names the event;
-- ambiguous legacy events stay unbound rather than guessed.
UPDATE cairn.agent_event e SET campaign = j.campaign
FROM cairn.campaign_operation_journal j
WHERE j.event_id = e.event_id AND j.repo = e.repo AND e.campaign IS NULL
  AND (SELECT count(DISTINCT j2.campaign) FROM cairn.campaign_operation_journal j2
       WHERE j2.event_id = e.event_id AND j2.repo = e.repo) = 1;

CREATE INDEX campaign_ledger_item_constraint_expiry_idx
    ON cairn.campaign_ledger_item(repo, campaign, expires_at)
    WHERE kind = 'constraint' AND status = 'active' AND expires_at IS NOT NULL;
