-- Workstream checkpoints are typed. A record is a checkpoint because the
-- checkpoint operation saved or adopted it, not because its text starts with
-- "Handoff:". The registry names the identity that last saved it.
UPDATE cairn.restore_admission SET paused=paused WHERE singleton;

CREATE TABLE cairn.workstream_checkpoint (
    record_id uuid PRIMARY KEY REFERENCES cairn.memory_record ON DELETE CASCADE,
    repo text NOT NULL,
    writer text NOT NULL,
    adopted boolean NOT NULL DEFAULT false,
    saved_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX workstream_checkpoint_repo ON cairn.workstream_checkpoint(repo);

-- Adopt the handoffs that exist: active repository-wide notes in the
-- checkpoint form that are not managed documents. From here on a campaign
-- worker makes a checkpoint only through the checkpoint operation.
INSERT INTO cairn.workstream_checkpoint(record_id,repo,writer,adopted)
SELECT m.record_id,v.repo,v.observed_writer,true
FROM cairn.memory_record m
JOIN cairn.record_version v ON v.record_id=m.record_id AND v.version=m.current_version
WHERE m.class='A' AND m.lifecycle='active' AND v.kind='note' AND v.task_id='*' AND v.run_id='*'
  AND v.payload_deleted_by IS NULL
  AND starts_with(v.body,'Handoff: ') AND btrim(substr(split_part(v.body,chr(10),1),10),E' \t\r')<>''
  AND octet_length(rtrim(split_part(v.body,chr(10),1),chr(13)))<=512
  AND NOT EXISTS(SELECT FROM cairn.documentarian_document d WHERE d.record_id=m.record_id);
