-- Outstanding evidence and published guidance survive ordinary note cleanup.
-- Older stores may retain an intentionally dangling pre-103 evidence reference.
-- Keep that history excluded by documentarian_unavailable_revision.
ALTER TABLE cairn.documentarian_support ADD FOREIGN KEY (source_id,source_version)
    REFERENCES cairn.record_version NOT VALID;
ALTER TABLE cairn.documentarian_change ADD FOREIGN KEY (source_id,source_version)
    REFERENCES cairn.record_version NOT VALID;
ALTER TABLE cairn.documentarian_change ADD FOREIGN KEY (result_id,result_version)
    REFERENCES cairn.record_version NOT VALID;
CREATE INDEX documentarian_change_source ON cairn.documentarian_change(source_id,source_version) WHERE source_id IS NOT NULL;
CREATE INDEX documentarian_change_result ON cairn.documentarian_change(result_id,result_version) WHERE result_id IS NOT NULL;

CREATE VIEW cairn.record_dependency_edge AS
    SELECT from_id,from_version,to_id,to_version FROM cairn.record_relation
    UNION ALL
    SELECT record_id,version,source_id,source_version FROM cairn.documentarian_support;

-- An ordinary version can also cite an editorial document. Follow both
-- forms of exact reference when propagating an editorial withdrawal.
CREATE OR REPLACE VIEW cairn.documentarian_unavailable_revision AS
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
    SELECT e.from_id,e.from_version FROM cairn.record_dependency_edge e JOIN unavailable u
      ON (u.record_id,u.version)=(e.to_id,e.to_version)
)
SELECT record_id,version FROM unavailable;

CREATE FUNCTION cairn.advance_editorial_source_generation() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    UPDATE cairn.memory_record SET use_generation=use_generation+1 WHERE record_id=NEW.source_id;
    RETURN NEW;
END $$;
CREATE TRIGGER advance_editorial_source_generation AFTER INSERT ON cairn.documentarian_support
    FOR EACH ROW EXECUTE FUNCTION cairn.advance_editorial_source_generation();

-- Active selection retires campaign documents on closure. Exact history and
-- project topics keep their normal evidence eligibility.
CREATE VIEW cairn.documentarian_recall_excluded AS
    SELECT record_id,version FROM cairn.documentarian_unavailable_revision
    UNION ALL
    SELECT d.record_id,r.version FROM cairn.documentarian_document d
    JOIN cairn.agent_team_campaign c USING(repo,campaign)
    JOIN cairn.record_version r USING(record_id)
    WHERE NOT c.active;

CREATE VIEW cairn.semantic_current_source AS
    SELECT v.record_id,v.version,v.body FROM cairn.memory_record m
    JOIN cairn.record_version v ON (m.record_id,m.current_version)=(v.record_id,v.version)
    WHERE m.lifecycle='active' AND v.payload_deleted_by IS NULL AND cairn.semantic_task_eligible(v.task_id)
      AND NOT EXISTS(SELECT FROM cairn.documentarian_recall_excluded e WHERE (e.record_id,e.version)=(v.record_id,v.version))
      AND NOT EXISTS(SELECT FROM cairn.deletion_dependency d WHERE (d.record_id,d.version)=(v.record_id,v.version));

-- Views guard future reads and the indexer rechecks before publication.
-- Remove already-materialized derivations excluded at upgrade.
DELETE FROM cairn.semantic_document d WHERE NOT EXISTS(
    SELECT FROM cairn.semantic_current_source v WHERE (v.record_id,v.version)=(d.record_id,d.version));
DELETE FROM cairn.semantic_job j WHERE NOT EXISTS(
    SELECT FROM cairn.semantic_current_source v WHERE v.record_id=j.record_id);

CREATE OR REPLACE FUNCTION cairn.guard_documentarian_edit() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.current_version <> NEW.current_version
       AND NOT (OLD.lifecycle<>NEW.lifecycle AND NEW.lifecycle IN ('superseded','retracted','tombstoned'))
       AND current_setting('cairn.editor_record',true) IS DISTINCT FROM NEW.record_id::text
       AND EXISTS(SELECT FROM cairn.documentarian_document WHERE record_id=NEW.record_id)
    THEN RAISE EXCEPTION 'managed document requires an editorial update' USING ERRCODE='42501';
    END IF;
    RETURN NEW;
END $$;

-- A retraction retains the exact previous body; its new history version must
-- retain the same dependency restrictions. Forgotten bodies are placeholders.
CREATE FUNCTION cairn.retain_withdrawn_editorial_support() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF EXISTS(SELECT FROM cairn.memory_record WHERE record_id=NEW.record_id AND lifecycle IN ('retracted','superseded')) THEN
        INSERT INTO cairn.documentarian_support(record_id,version,source_id,source_version)
        SELECT record_id,NEW.version,source_id,source_version FROM cairn.documentarian_support
        WHERE record_id=NEW.record_id AND version=NEW.version-1;
    END IF;
    RETURN NULL;
END $$;
CREATE TRIGGER retain_withdrawn_editorial_support AFTER INSERT ON cairn.record_version
    FOR EACH ROW WHEN (NEW.version>1) EXECUTE FUNCTION cairn.retain_withdrawn_editorial_support();

CREATE FUNCTION cairn.erase_excluded_semantic_revision() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    DELETE FROM cairn.semantic_document WHERE (record_id,version)=(NEW.record_id,NEW.version);
    DELETE FROM cairn.semantic_job j USING cairn.memory_record m
    WHERE j.record_id=NEW.record_id AND (m.record_id,m.current_version)=(NEW.record_id,NEW.version);
    RETURN NULL;
END $$;
CREATE TRIGGER erase_excluded_semantic_revision AFTER INSERT ON cairn.deletion_dependency
    FOR EACH ROW EXECUTE FUNCTION cairn.erase_excluded_semantic_revision();

-- Repair derived exclusions where older forgotten evidence already had
-- editorial descendants when this migration was applied.
WITH RECURSIVE excluded(record_id,version,deletion_id,root_id) AS (
    SELECT s.record_id,s.version,d.deletion_id,d.record_id FROM cairn.documentarian_support s
    JOIN cairn.deletion_request d ON s.source_id=d.record_id
    UNION
    SELECT s.record_id,s.version,p.deletion_id,d.record_id FROM cairn.documentarian_support s
    JOIN cairn.deletion_dependency p ON (s.source_id,s.source_version)=(p.record_id,p.version)
    JOIN cairn.deletion_request d USING(deletion_id)
    UNION
    SELECT e.from_id,e.from_version,x.deletion_id,x.root_id FROM cairn.record_dependency_edge e
    JOIN excluded x ON (e.to_id,e.to_version)=(x.record_id,x.version)
), repaired AS (
    INSERT INTO cairn.deletion_dependency(record_id,version,deletion_id)
    SELECT record_id,version,deletion_id FROM excluded WHERE record_id<>root_id ON CONFLICT DO NOTHING
    RETURNING record_id
)
UPDATE cairn.memory_record SET use_generation=use_generation+1
WHERE record_id IN (SELECT record_id FROM repaired);
