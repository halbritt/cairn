-- Keep the exact exclusion union from 106. An indexed passage query may
-- otherwise rescan every campaign document version per eligible note under
-- a nested loop. Evaluate the keys once within the statement snapshot.
-- CREATE OR REPLACE preserves ownership, grants and dependent views.
SET LOCAL lock_timeout = '5s';
CREATE OR REPLACE VIEW cairn.documentarian_recall_excluded AS
WITH excluded AS MATERIALIZED (
    SELECT record_id,version FROM cairn.documentarian_unavailable_revision
    UNION ALL
    SELECT d.record_id,r.version FROM cairn.documentarian_document d
    JOIN cairn.agent_team_campaign c USING(repo,campaign)
    JOIN cairn.record_version r USING(record_id)
    WHERE NOT c.active
    UNION ALL
    SELECT result_id,result_version FROM cairn.documentarian_change
    WHERE kind='completion' AND result_id IS NOT NULL
)
SELECT record_id,version FROM excluded;
