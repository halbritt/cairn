-- An issue belongs to the operator who actually received its anchor request.
-- Event rows already pin an exact record version. Keep source bodies in place
-- so deletion, sensitivity changes and supersession apply on every read.
UPDATE cairn.restore_admission SET paused=paused WHERE singleton;

CREATE TABLE cairn.issue_evidence (
    issue_id uuid PRIMARY KEY,
    delivery_id uuid UNIQUE NOT NULL REFERENCES cairn.agent_delivery,
    repo text NOT NULL,
    owner text NOT NULL DEFAULT current_setting('cairn.caller'),
    objective text NOT NULL,
    artifact text NOT NULL,
    artifact_revision text NOT NULL,
    operation text NOT NULL,
    postcondition text NOT NULL,
    additional_conditions text[] NOT NULL DEFAULT '{}',
    verifier text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp()
);

CREATE INDEX issue_evidence_owner ON cairn.issue_evidence(repo, owner);

-- Revisions are serialized under the parent row lock. A correction appends
-- an unlink, preserving the original association and its author and time.
CREATE TABLE cairn.issue_evidence_link (
    issue_id uuid NOT NULL REFERENCES cairn.issue_evidence,
    revision bigint NOT NULL CHECK (revision >= 2),
    event_id uuid NOT NULL REFERENCES cairn.agent_event,
    linked boolean NOT NULL,
    reason text NOT NULL,
    recorded_by text NOT NULL DEFAULT current_setting('cairn.caller'),
    recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY(issue_id, revision)
);

CREATE INDEX issue_evidence_link_latest ON cairn.issue_evidence_link(issue_id,event_id,revision DESC);
CREATE TRIGGER immutable_issue_scope BEFORE UPDATE OR DELETE ON cairn.issue_evidence
    FOR EACH ROW EXECUTE FUNCTION cairn.immutable_audit();
CREATE TRIGGER immutable_issue_link BEFORE UPDATE OR DELETE ON cairn.issue_evidence_link
    FOR EACH ROW EXECUTE FUNCTION cairn.immutable_audit();

CREATE TABLE cairn.issue_evidence_instruction (
    issue_id uuid PRIMARY KEY REFERENCES cairn.issue_evidence,
    source_revision bigint NOT NULL CHECK(source_revision >= 1),
    event_id uuid UNIQUE NOT NULL REFERENCES cairn.agent_event
);
CREATE TRIGGER immutable_issue_instruction BEFORE UPDATE OR DELETE ON cairn.issue_evidence_instruction
    FOR EACH ROW EXECUTE FUNCTION cairn.immutable_audit();

-- The scoped producer path is ordinary publication. A direct notice from an
-- assigned actor naming the anchor request as its cause or the issue as its correlation declares membership.
-- Deduplicate republication of the same exact record, including after unlink.
CREATE FUNCTION cairn.link_issue_notice() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    scope_id uuid;
    next_revision bigint;
BEGIN
    SELECT i.issue_id INTO scope_id
    FROM cairn.agent_event n
    JOIN cairn.issue_evidence i ON i.repo=n.repo AND i.owner=NEW.consumer
    JOIN cairn.agent_delivery ad ON ad.delivery_id=i.delivery_id AND ad.consumer=i.owner
    JOIN cairn.agent_event a ON a.event_id=ad.event_id AND a.repo=i.repo
    JOIN cairn.record_version v ON (v.record_id,v.version,v.repo)=(n.record_id,n.version,n.repo)
    WHERE n.event_id=NEW.event_id AND n.kind='notice' AND n.destination_type='agent'
      AND n.destination_name=NEW.consumer AND n.sensitivity='shareable'
      AND ((n.causation_id=a.event_id AND (n.correlation_id IS NULL OR n.correlation_id IN (a.correlation_id,i.issue_id)))
           OR (n.causation_id IS NULL AND n.correlation_id=i.issue_id))
      AND n.publisher IN (a.publisher,i.verifier) AND n.publisher=v.observed_writer
    FOR UPDATE OF i;

    IF scope_id IS NULL OR EXISTS (
        SELECT 1 FROM cairn.issue_evidence_link l
        JOIN cairn.agent_event previous_event ON previous_event.event_id=l.event_id
        JOIN cairn.agent_event n ON (n.record_id,n.version,n.publisher)=(previous_event.record_id,previous_event.version,previous_event.publisher)
        WHERE l.issue_id=scope_id AND n.event_id=NEW.event_id
    ) THEN RETURN NULL; END IF;

    SELECT coalesce(max(revision),1)+1 INTO next_revision
        FROM cairn.issue_evidence_link WHERE issue_id=scope_id;
    INSERT INTO cairn.issue_evidence_link(issue_id,revision,event_id,linked,reason)
        VALUES(scope_id,next_revision,NEW.event_id,true,'Publisher explicitly linked the decision request');
    RETURN NULL;
END $$;
CREATE TRIGGER issue_notice AFTER INSERT ON cairn.agent_delivery FOR EACH ROW
    WHEN (NEW.consumer LIKE 'local-uid:%') EXECUTE FUNCTION cairn.link_issue_notice();
