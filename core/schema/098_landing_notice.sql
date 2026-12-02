-- Landing evidence (CAIRN-918, owner decision 2 of the swarm factory UI,
-- 2026-11-30): after a push to trunk that succeeded, the landing tool
-- (git-land) records one notice: the project, the commit, its first line and
-- the session that landed it. A notice is not an agent event: it has no
-- delivery, wakes nobody and has no memory record, so no recall or prompt can
-- hold it. Shift activity counts "landed" from these rows only. The project
-- and the commit are the identity: a repeated push writes nothing new.
--
-- Reverse (drops only the notices):
--   DROP TABLE cairn.landing_notice;
--   DROP FUNCTION cairn.immutable_landing_notice();
--   DELETE FROM public.cairn_migration WHERE version=98;

UPDATE cairn.restore_admission SET paused=paused WHERE singleton;

CREATE TABLE cairn.landing_notice (
    repo text NOT NULL,
    project text NOT NULL CHECK (project ~ '^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$'),
    commit_sha text NOT NULL CHECK (commit_sha ~ '^([0-9a-f]{40}|[0-9a-f]{64})$'),
    subject text NOT NULL CHECK (octet_length(subject) <= 512 AND subject !~ '[\x00-\x1f\x7f]'),
    harness text CHECK (harness ~ '^[a-z][a-z0-9-]{0,31}$'),
    native_session_id text CHECK (octet_length(native_session_id) BETWEEN 1 AND 256 AND native_session_id !~ '[\x00-\x20\x7f]'),
    publisher text NOT NULL,
    request_id uuid NOT NULL,
    landed_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (repo, project, commit_sha),
    CHECK ((harness IS NULL) = (native_session_id IS NULL))
);

CREATE INDEX landing_notice_time_idx ON cairn.landing_notice(repo, landed_at DESC);

CREATE FUNCTION cairn.immutable_landing_notice() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'landing notices are append-only';
END $$;

CREATE TRIGGER immutable_landing_notice BEFORE UPDATE ON cairn.landing_notice
    FOR EACH ROW EXECUTE FUNCTION cairn.immutable_landing_notice();
