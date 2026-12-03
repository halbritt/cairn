-- Preserve the explicit scope and exact result reference of a completed
-- delivery. A worker in an enrolled campaign submits broadly scoped results
-- for editorial review. Only a curated topic should enter ordinary recall.
UPDATE cairn.restore_admission SET paused=paused WHERE singleton;

CREATE OR REPLACE VIEW cairn.documentarian_recall_excluded AS
    SELECT record_id,version FROM cairn.documentarian_unavailable_revision
    UNION ALL
    SELECT d.record_id,r.version FROM cairn.documentarian_document d
    JOIN cairn.agent_team_campaign c USING(repo,campaign)
    JOIN cairn.record_version r USING(record_id)
    WHERE NOT c.active
    UNION ALL
    SELECT result_id,result_version FROM cairn.documentarian_change
    WHERE kind='completion' AND result_id IS NOT NULL;

CREATE FUNCTION cairn.exclude_editorial_completion_job() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    DELETE FROM cairn.semantic_job WHERE record_id=NEW.result_id;
    RETURN NULL;
END $$;
CREATE TRIGGER exclude_editorial_completion_job AFTER INSERT ON cairn.documentarian_change
    FOR EACH ROW WHEN (NEW.kind='completion' AND NEW.result_id IS NOT NULL)
    EXECUTE FUNCTION cairn.exclude_editorial_completion_job();
