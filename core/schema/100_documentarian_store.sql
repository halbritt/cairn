-- Campaign editorial work. Sources and reviews are keyed by identity, not by a
-- maximum sequence position (a later sequence can commit first).
UPDATE cairn.restore_admission SET paused=paused WHERE singleton;

CREATE TABLE cairn.documentarian_batch (
    token uuid PRIMARY KEY,
    repo text NOT NULL,
    campaign text NOT NULL,
    execution_id uuid NOT NULL,
    binding_revision bigint NOT NULL,
    generation bigint NOT NULL,
    expires_at timestamptz NOT NULL,
    applied_at timestamptz,
    FOREIGN KEY (repo,campaign) REFERENCES cairn.agent_team_campaign ON DELETE CASCADE
);
CREATE INDEX documentarian_role_events ON cairn.agent_event(repo,(routing_info->>'role_address'))
    WHERE routing_info->>'role_address' IS NOT NULL;
CREATE INDEX documentarian_batch_campaign ON cairn.documentarian_batch(repo,campaign,expires_at) WHERE applied_at IS NULL;

CREATE TABLE cairn.documentarian_change (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    repo text NOT NULL,
    campaign text NOT NULL,
    kind text NOT NULL,
    source_key text NOT NULL,
    summary text NOT NULL,
    source_id uuid, source_version integer,
    result_id uuid, result_version integer,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    batch_id uuid REFERENCES cairn.documentarian_batch,
    reviewed_at timestamptz,
    disposition text CHECK (disposition IN ('accepted','declined','reviewed')),
    UNIQUE (repo,campaign,kind,source_key),
    FOREIGN KEY (repo,campaign) REFERENCES cairn.agent_team_campaign ON DELETE CASCADE
);
CREATE INDEX documentarian_pending ON cairn.documentarian_change(repo,campaign,id) WHERE reviewed_at IS NULL;
CREATE INDEX documentarian_claimed ON cairn.documentarian_change(batch_id) WHERE batch_id IS NOT NULL;

CREATE TABLE cairn.documentarian_landing (
    repo text NOT NULL,
    campaign text NOT NULL,
    project text NOT NULL,
    commit_sha text NOT NULL,
    PRIMARY KEY (repo,project,commit_sha),
    FOREIGN KEY (repo,project,commit_sha) REFERENCES cairn.landing_notice ON DELETE CASCADE,
    FOREIGN KEY (repo,campaign) REFERENCES cairn.agent_team_campaign ON DELETE CASCADE
);

-- The brief's headline and body are part of the same ordinary version (one
-- headline line, newline, body). No second copy of the text survives a purge.
CREATE TABLE cairn.documentarian_document (
    repo text NOT NULL, sensitivity text NOT NULL, doc_key text NOT NULL,
    campaign text, record_id uuid NOT NULL UNIQUE REFERENCES cairn.memory_record ON DELETE CASCADE,
    PRIMARY KEY (repo,sensitivity,doc_key),
    FOREIGN KEY (repo,campaign) REFERENCES cairn.agent_team_campaign ON DELETE CASCADE
);
CREATE TABLE cairn.documentarian_revision (
    record_id uuid NOT NULL, version integer NOT NULL, evidence bigint[] NOT NULL, hydrate jsonb,
    PRIMARY KEY (record_id,version),
    FOREIGN KEY (record_id,version) REFERENCES cairn.record_version ON DELETE CASCADE
);

-- Exact dependencies for both authored observations and document revisions.
-- Keep incoming identities after ordinary source deletion so descendants can
-- still be withheld. A source may itself be an editorial synthesis.
CREATE TABLE cairn.documentarian_support (
    record_id uuid NOT NULL,version integer NOT NULL,source_id uuid NOT NULL,source_version integer NOT NULL,
    PRIMARY KEY (record_id,version,source_id,source_version),
    FOREIGN KEY (record_id,version) REFERENCES cairn.record_version ON DELETE CASCADE
);
CREATE INDEX documentarian_source_dependents ON cairn.documentarian_support(source_id,source_version);
CREATE VIEW cairn.documentarian_unavailable_revision AS
WITH RECURSIVE unavailable(record_id,version) AS (
    SELECT d.record_id,d.version FROM cairn.documentarian_support d
    JOIN cairn.memory_record authored ON authored.record_id=d.record_id
    LEFT JOIN cairn.memory_record m ON m.record_id=d.source_id
    LEFT JOIN cairn.record_version v ON (v.record_id,v.version)=(d.source_id,d.source_version)
    WHERE v.record_id IS NULL OR m.lifecycle<>'active' OR v.payload_deleted_by IS NOT NULL
      OR (m.sensitivity='local' AND authored.sensitivity='shareable')
      OR EXISTS(SELECT FROM cairn.deletion_dependency dep WHERE (dep.record_id,dep.version)=(d.source_id,d.source_version))
      OR EXISTS(SELECT FROM cairn.record_applicability p WHERE (p.record_id,p.version)=(d.source_id,d.source_version))
    UNION
    SELECT d.record_id,d.version FROM cairn.documentarian_support d JOIN unavailable u
      ON (u.record_id,u.version)=(d.source_id,d.source_version)
)
SELECT record_id,version FROM unavailable;

CREATE VIEW cairn.documentarian_visible_document AS
SELECT d.repo,d.campaign,d.doc_key,d.sensitivity,d.record_id,m.current_version AS version,
       v.body,v.observed_writer AS writer,v.written_at AS as_of,r.evidence,r.hydrate
FROM cairn.documentarian_document d
JOIN cairn.memory_record m USING(record_id)
JOIN cairn.record_version v ON (v.record_id,v.version)=(d.record_id,m.current_version)
JOIN cairn.documentarian_revision r ON (r.record_id,r.version)=(v.record_id,v.version)
WHERE m.class='A' AND m.lifecycle='active' AND m.sensitivity=d.sensitivity
  AND v.payload_deleted_by IS NULL AND NOT EXISTS(
     SELECT FROM cairn.documentarian_unavailable_revision u WHERE (u.record_id,u.version)=(v.record_id,v.version)
  );
CREATE VIEW cairn.documentarian_current_brief AS
SELECT d.repo,d.campaign,d.sensitivity,d.record_id,d.version,split_part(d.body,chr(10),1) AS headline,
       substr(d.body,strpos(d.body,chr(10))+1) AS body,d.writer,d.as_of,d.evidence
FROM cairn.documentarian_visible_document d
JOIN cairn.agent_team_campaign c USING(repo,campaign,sensitivity)
WHERE d.doc_key='campaigns/' || d.campaign || '/brief';

-- Invalidate direct mutation attempts on managed documents. Lifecycle/forget
-- operations keep their regular authority; the store unlocks only the exact
-- document it is editing and resets this transaction-local value immediately.
CREATE FUNCTION cairn.guard_documentarian_edit() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.current_version <> NEW.current_version
       AND current_setting('cairn.editor_record',true) IS DISTINCT FROM NEW.record_id::text
       AND EXISTS(SELECT FROM cairn.documentarian_document WHERE record_id=NEW.record_id)
    THEN RAISE EXCEPTION 'managed document requires an editorial update' USING ERRCODE='42501';
    END IF;
    RETURN NEW;
END $$;
CREATE TRIGGER guard_documentarian_edit BEFORE UPDATE OF current_version ON cairn.memory_record
FOR EACH ROW EXECUTE FUNCTION cairn.guard_documentarian_edit();

CREATE FUNCTION cairn.capture_documentarian_ledger() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.kind='assignment' AND NEW.status NOT IN ('completed','cancelled') THEN RETURN NULL; END IF;
    IF TG_OP='UPDATE' AND (OLD.status,OLD.source_record_id,OLD.source_version,OLD.result_record_id,OLD.result_version)
       IS NOT DISTINCT FROM (NEW.status,NEW.source_record_id,NEW.source_version,NEW.result_record_id,NEW.result_version) THEN RETURN NULL; END IF;
    IF EXISTS(SELECT FROM cairn.campaign_role_binding WHERE repo=NEW.repo AND campaign=NEW.campaign AND role_name='documentarian' AND binding_active) THEN
        INSERT INTO cairn.documentarian_change(repo,campaign,kind,source_key,summary,source_id,source_version,result_id,result_version)
        VALUES(NEW.repo,NEW.campaign,'ledger',NEW.kind || '/' || NEW.item_key || '@' || NEW.revision,
               NEW.status || ' ' || NEW.summary,NEW.source_record_id,NEW.source_version,NEW.result_record_id,NEW.result_version)
        ON CONFLICT DO NOTHING;
    END IF;
    RETURN NULL;
END $$;
CREATE TRIGGER documentarian_capture_ledger AFTER INSERT OR UPDATE OF status,source_record_id,source_version,result_record_id,result_version ON cairn.campaign_ledger_item
FOR EACH ROW EXECUTE FUNCTION cairn.capture_documentarian_ledger();

CREATE FUNCTION cairn.seed_documentarian() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.role_name<>'documentarian' OR NOT NEW.binding_active THEN RETURN NULL; END IF;
    INSERT INTO cairn.documentarian_change(repo,campaign,kind,source_key,summary)
    VALUES(NEW.repo,NEW.campaign,'enrollment',NEW.revision::text,'Review campaign charter and current ledger') ON CONFLICT DO NOTHING;
    INSERT INTO cairn.documentarian_change(repo,campaign,kind,source_key,summary,source_id,source_version,result_id,result_version)
    SELECT repo,campaign,'ledger',kind || '/' || item_key || '@' || revision,status || ' ' || summary,
           source_record_id,source_version,result_record_id,result_version
    FROM cairn.campaign_ledger_item WHERE (repo,campaign)=(NEW.repo,NEW.campaign) ON CONFLICT DO NOTHING;
    INSERT INTO cairn.documentarian_change(repo,campaign,kind,source_key,summary)
    SELECT l.repo,l.campaign,'landing',l.project || '/' || l.commit_sha,n.subject FROM cairn.documentarian_landing l
    JOIN cairn.landing_notice n USING(repo,project,commit_sha)
    WHERE (l.repo,l.campaign)=(NEW.repo,NEW.campaign) ORDER BY n.landed_at DESC,l.commit_sha LIMIT 5 ON CONFLICT DO NOTHING;
    INSERT INTO cairn.documentarian_change(repo,campaign,kind,source_key,summary,source_id,source_version)
    SELECT repo,campaign,'handoff',handoff_id::text,'Coordinator handoff',handoff_record_id,handoff_version
    FROM cairn.campaign_coordinator_handoff WHERE (repo,campaign)=(NEW.repo,NEW.campaign)
    ORDER BY created_at DESC,handoff_id LIMIT 1 ON CONFLICT DO NOTHING;
    RETURN NULL;
END $$;
CREATE TRIGGER documentarian_seed AFTER INSERT OR UPDATE OF revision ON cairn.campaign_role_binding
FOR EACH ROW EXECUTE FUNCTION cairn.seed_documentarian();

CREATE FUNCTION cairn.capture_documentarian_handoff() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF EXISTS(SELECT FROM cairn.campaign_role_binding WHERE repo=NEW.repo AND campaign=NEW.campaign AND role_name='documentarian' AND binding_active) THEN
        INSERT INTO cairn.documentarian_change(repo,campaign,kind,source_key,summary,source_id,source_version)
        VALUES(NEW.repo,NEW.campaign,'handoff',NEW.handoff_id::text,'Coordinator handoff',NEW.handoff_record_id,NEW.handoff_version) ON CONFLICT DO NOTHING;
    END IF;
    RETURN NULL;
END $$;
CREATE TRIGGER documentarian_capture_handoff AFTER INSERT ON cairn.campaign_coordinator_handoff
FOR EACH ROW EXECUTE FUNCTION cairn.capture_documentarian_handoff();
