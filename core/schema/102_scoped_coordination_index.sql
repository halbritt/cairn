-- Only the exact, UUID-addressed coordination envelopes bypass background embedding.
-- Other named coordination tasks remain eligible for ordinary scoped search.
CREATE FUNCTION cairn.semantic_task_eligible(task text) RETURNS boolean
LANGUAGE sql IMMUTABLE STRICT PARALLEL SAFE AS $$
 SELECT task !~* '^(coordination|coordination-result)/[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
$$;

CREATE OR REPLACE FUNCTION cairn.queue_semantic_record() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 DELETE FROM cairn.semantic_document WHERE record_id=NEW.record_id;
 IF NEW.lifecycle='active' AND NOT EXISTS (SELECT 1 FROM cairn.record_version v WHERE v.record_id=NEW.record_id AND v.version=NEW.current_version AND NOT cairn.semantic_task_eligible(v.task_id)) THEN
  INSERT INTO cairn.semantic_job(record_id) VALUES(NEW.record_id)
  ON CONFLICT(record_id) DO UPDATE SET attempts=0,retry_at=clock_timestamp(),lease_id=NULL,lease_until=NULL;
 ELSE
  DELETE FROM cairn.semantic_job WHERE record_id=NEW.record_id;
 END IF;
 RETURN NEW;
END;
$$;

-- createRecordTx and editVersion set the current pointer before inserting its
-- version. Both triggers execute in that same transaction.
CREATE FUNCTION cairn.exclude_coordination_version() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 DELETE FROM cairn.semantic_job j USING cairn.memory_record m
 WHERE j.record_id=NEW.record_id AND m.record_id=NEW.record_id AND m.current_version=NEW.version;
 RETURN NEW;
END;
$$;
CREATE TRIGGER exclude_coordination_version AFTER INSERT ON cairn.record_version
 FOR EACH ROW WHEN (NOT cairn.semantic_task_eligible(NEW.task_id))
 EXECUTE FUNCTION cairn.exclude_coordination_version();
