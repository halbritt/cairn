-- Muse harness support: accept 'muse' wherever client observations
-- record the reporting harness (mirrors the agy widening in 095).

ALTER TABLE cairn.recall_observation
 DROP CONSTRAINT recall_observation_harness_check,
 ADD CONSTRAINT recall_observation_harness_check
  CHECK (harness IN ('claude','codex','opencode','hermes','agy','muse'));

ALTER TABLE cairn.capture_observation
 DROP CONSTRAINT capture_observation_harness_check,
 ADD CONSTRAINT capture_observation_harness_check
  CHECK (harness IN ('claude','codex','opencode','hermes','agy','muse'));

ALTER TABLE cairn.delivery_observation
 DROP CONSTRAINT delivery_observation_harness_check,
 ADD CONSTRAINT delivery_observation_harness_check
  CHECK (harness IN ('claude','codex','opencode','hermes','agy','muse'));
