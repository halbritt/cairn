-- Durable per-session source inventory (CAIRN-1062): exact record/version
-- references a session actually received or explicitly retained, so a
-- compacted session can cite and freshly re-fetch its pre-compaction sources
-- without a new search. Rows store no body text, handles or credentials, and
-- deliberately hold no foreign key to record_version: an inventory entry can
-- never pin a body that forgetting or payload deletion removes. List paths
-- recheck current visibility and suppress inaccessible entries.
--
-- Reverse:
--   DROP TABLE cairn.session_source_inventory;
--   DELETE FROM public.cairn_migration WHERE version=112;

UPDATE cairn.restore_admission SET paused=paused WHERE singleton;

CREATE TABLE cairn.session_source_inventory (
 agent_id uuid NOT NULL REFERENCES cairn.agent_session(agent_id) ON DELETE CASCADE,
 record_id uuid NOT NULL,
 version integer NOT NULL CHECK(version>=1),
 purpose text NOT NULL DEFAULT '' CHECK(octet_length(purpose)<=512),
 body_sha256 text NOT NULL DEFAULT '' CHECK(body_sha256='' OR body_sha256 ~ '^[0-9a-f]{64}$'),
 extent text NOT NULL DEFAULT 'whole' CHECK(extent IN ('whole','partial')),
 spans jsonb NOT NULL DEFAULT '[]'::jsonb CHECK(jsonb_typeof(spans)='array' AND octet_length(spans::text)<=4096),
 basis text NOT NULL DEFAULT 'explicit' CHECK(basis IN ('explicit','emitted')),
 seq bigint GENERATED ALWAYS AS IDENTITY,
 created_at timestamptz NOT NULL DEFAULT transaction_timestamp(),
 updated_at timestamptz NOT NULL DEFAULT transaction_timestamp(),
 PRIMARY KEY(agent_id,record_id,version)
);
CREATE INDEX session_source_inventory_seq ON cairn.session_source_inventory(agent_id,seq);
