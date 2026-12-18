-- Indexes built by an embedding server, one generation per observed model and
-- text preparation. Widths vary by generation. The Rust worker's tables are
-- unchanged. No job table: a generation's work is every current source that has
-- no document in it, so nothing is queued while embeddings are off.
-- Only new tables and triggers: no rewrite, no backfill. New foreign keys and
-- triggers take brief SHARE ROW EXCLUSIVE locks on memory_record,
-- record_version, record_relation, record_applicability, documentarian_support
-- and agent_team_campaign until commit. Wait up to 5 seconds per lock.
SET LOCAL lock_timeout = '5s';
CREATE TABLE cairn.embedding_generation (
 generation_id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 identity_sha256 text NOT NULL CHECK (identity_sha256 ~ '^[0-9a-f]{64}$'),
 model jsonb NOT NULL,
 preparation jsonb NOT NULL,
 dimensions integer NOT NULL CHECK (dimensions BETWEEN 1 AND 16000),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 ready_at timestamptz,
 used_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE TABLE cairn.embedding_document (
 generation_id bigint NOT NULL REFERENCES cairn.embedding_generation ON DELETE CASCADE,
 record_id uuid NOT NULL REFERENCES cairn.memory_record(record_id) ON DELETE CASCADE,
 version integer NOT NULL,
 body_sha256 text NOT NULL CHECK (body_sha256 ~ '^[0-9a-f]{64}$'),
 indexed_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY (generation_id,record_id),
 FOREIGN KEY (record_id,version) REFERENCES cairn.record_version(record_id,version) ON DELETE CASCADE
);
CREATE INDEX embedding_document_record ON cairn.embedding_document(record_id,version);
-- Discarding work written after the last good model check, and rechecking
-- recent publications, read by time.
CREATE INDEX embedding_document_indexed ON cairn.embedding_document(generation_id,indexed_at);
CREATE TABLE cairn.embedding_passage (
 generation_id bigint NOT NULL,
 record_id uuid NOT NULL,
 ordinal integer NOT NULL CHECK (ordinal >= 0),
 byte_offset integer NOT NULL CHECK (byte_offset >= 0),
 byte_length integer NOT NULL CHECK (byte_length > 0),
 embedding public.vector NOT NULL,
 PRIMARY KEY (generation_id,record_id,ordinal),
 FOREIGN KEY (generation_id,record_id) REFERENCES cairn.embedding_document ON DELETE CASCADE
);
-- The service's last observation of each server, for `cairn embeddings status`.
-- Warnings are client-generated text, never server replies or note text.
CREATE TABLE cairn.embedding_state (
 server text PRIMARY KEY CHECK (server ~ '^(embedder|reranker)( [1-8])?$'),
 state text NOT NULL CHECK (octet_length(state) BETWEEN 1 AND 64),
 warning text NOT NULL DEFAULT '' CHECK (octet_length(warning) <= 512),
 model text NOT NULL DEFAULT '' CHECK (octet_length(model) <= 512),
 changed_at timestamptz NOT NULL DEFAULT clock_timestamp()
);

-- Every exclusion removes vectors from every generation in its own
-- transaction, even while embeddings are off. Each path takes a shared
-- transaction lock; an indexer takes it exclusively (without waiting) before
-- its final check, so no exclusion can commit between that check and its
-- publication. The Rust parts of the replaced functions are unchanged.
-- A transaction with a fixed snapshot can acquire the advisory lock after
-- publication yet miss those rows. A shared row lock on the publisher's
-- updated tuple forces a serialization retry in that case (including Forget).
CREATE TABLE cairn.embedding_publication (
 singleton boolean PRIMARY KEY CHECK (singleton)
);
INSERT INTO cairn.embedding_publication VALUES (true);
CREATE FUNCTION cairn.lock_semantic_exclusion() RETURNS void LANGUAGE plpgsql AS $$
BEGIN
 PERFORM pg_advisory_xact_lock_shared(728190145);
 IF current_setting('transaction_isolation') IN ('repeatable read','serializable') THEN
  PERFORM 1 FROM cairn.embedding_publication FOR SHARE;
 END IF;
END;
$$;

-- Editorial exclusions follow dependencies (documentarian_unavailable_revision).
-- Callers run this only when the changed revision has dependents.
CREATE FUNCTION cairn.erase_unavailable_vectors() RETURNS void LANGUAGE sql AS $$
 DELETE FROM cairn.semantic_document d USING cairn.documentarian_unavailable_revision u
 WHERE (d.record_id,d.version)=(u.record_id,u.version);
 DELETE FROM cairn.embedding_document d USING cairn.documentarian_unavailable_revision u
 WHERE (d.record_id,d.version)=(u.record_id,u.version);
$$;
CREATE FUNCTION cairn.semantic_dependents_exist(record uuid) RETURNS boolean LANGUAGE sql STABLE AS $$
 SELECT EXISTS(SELECT FROM cairn.record_relation WHERE to_id=record)
     OR EXISTS(SELECT FROM cairn.documentarian_support WHERE source_id=record)
$$;

CREATE OR REPLACE FUNCTION cairn.queue_semantic_record() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 PERFORM cairn.lock_semantic_exclusion();
 DELETE FROM cairn.semantic_document WHERE record_id=NEW.record_id;
 DELETE FROM cairn.embedding_document WHERE record_id=NEW.record_id;
 IF TG_OP='UPDATE' AND cairn.semantic_dependents_exist(NEW.record_id) THEN
  PERFORM cairn.erase_unavailable_vectors();
 END IF;
 IF NEW.lifecycle='active' AND NOT EXISTS (SELECT 1 FROM cairn.record_version v WHERE v.record_id=NEW.record_id AND v.version=NEW.current_version AND NOT cairn.semantic_task_eligible(v.task_id)) THEN
  INSERT INTO cairn.semantic_job(record_id) VALUES(NEW.record_id)
  ON CONFLICT(record_id) DO UPDATE SET attempts=0,retry_at=clock_timestamp(),lease_id=NULL,lease_until=NULL;
 ELSE
  DELETE FROM cairn.semantic_job WHERE record_id=NEW.record_id;
 END IF;
 RETURN NEW;
END;
$$;

CREATE OR REPLACE FUNCTION cairn.exclude_semantic_payload() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF NEW.payload_deleted_by IS NOT NULL THEN
  PERFORM cairn.lock_semantic_exclusion();
  DELETE FROM cairn.semantic_document WHERE record_id=NEW.record_id;
  DELETE FROM cairn.semantic_job WHERE record_id=NEW.record_id;
  DELETE FROM cairn.embedding_document WHERE (record_id,version)=(NEW.record_id,NEW.version);
  IF cairn.semantic_dependents_exist(NEW.record_id) THEN
   PERFORM cairn.erase_unavailable_vectors();
  END IF;
 END IF;
 RETURN NEW;
END;
$$;

CREATE OR REPLACE FUNCTION cairn.erase_excluded_semantic_revision() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    PERFORM cairn.lock_semantic_exclusion();
    DELETE FROM cairn.semantic_document WHERE (record_id,version)=(NEW.record_id,NEW.version);
    DELETE FROM cairn.embedding_document WHERE (record_id,version)=(NEW.record_id,NEW.version);
    DELETE FROM cairn.semantic_job j USING cairn.memory_record m
    WHERE j.record_id=NEW.record_id AND (m.record_id,m.current_version)=(NEW.record_id,NEW.version);
    IF cairn.semantic_dependents_exist(NEW.record_id) THEN
        PERFORM cairn.erase_unavailable_vectors();
    END IF;
    RETURN NULL;
END $$;

-- Completion recall (106) removed only the queued job.
CREATE OR REPLACE FUNCTION cairn.exclude_editorial_completion_job() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    PERFORM cairn.lock_semantic_exclusion();
    DELETE FROM cairn.semantic_job WHERE record_id=NEW.result_id;
    DELETE FROM cairn.semantic_document WHERE (record_id,version)=(NEW.result_id,NEW.result_version);
    DELETE FROM cairn.embedding_document WHERE (record_id,version)=(NEW.result_id,NEW.result_version);
    RETURN NULL;
END $$;

-- Campaign closure (103) excluded its documents from recall but kept vectors.
CREATE FUNCTION cairn.exclude_closed_campaign_vectors() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    PERFORM cairn.lock_semantic_exclusion();
    DELETE FROM cairn.semantic_document s USING cairn.documentarian_document d
    WHERE (d.repo,d.campaign)=(NEW.repo,NEW.campaign) AND s.record_id=d.record_id;
    DELETE FROM cairn.embedding_document s USING cairn.documentarian_document d
    WHERE (d.repo,d.campaign)=(NEW.repo,NEW.campaign) AND s.record_id=d.record_id;
    RETURN NULL;
END $$;
CREATE TRIGGER exclude_closed_campaign_vectors AFTER UPDATE OF active ON cairn.agent_team_campaign
    FOR EACH ROW WHEN (OLD.active AND NOT NEW.active)
    EXECUTE FUNCTION cairn.exclude_closed_campaign_vectors();

-- Applicability pins on a source, and new dependency edges, can withhold an
-- editorial dependent without touching its own rows.
CREATE FUNCTION cairn.exclude_unavailable_dependents() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    PERFORM cairn.lock_semantic_exclusion();
    PERFORM cairn.erase_unavailable_vectors();
    RETURN NULL;
END $$;
CREATE TRIGGER exclude_unavailable_applicability AFTER INSERT ON cairn.record_applicability
    FOR EACH ROW WHEN (cairn.semantic_dependents_exist(NEW.record_id))
    EXECUTE FUNCTION cairn.exclude_unavailable_dependents();
CREATE TRIGGER exclude_unavailable_relation AFTER INSERT ON cairn.record_relation
    FOR EACH ROW EXECUTE FUNCTION cairn.exclude_unavailable_dependents();
CREATE TRIGGER exclude_unavailable_support AFTER INSERT ON cairn.documentarian_support
    FOR EACH ROW EXECUTE FUNCTION cairn.exclude_unavailable_dependents();
SET LOCAL lock_timeout TO DEFAULT;
