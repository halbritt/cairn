-- Durable host testimony for direct existing-session wakes. These tables carry
-- neither leases nor recovery authority. The request row binds a wake identity
-- to one delivery and transport. Evidence can arrive in any order and has its
-- own receipt clock; a missing phase means the Store has no report of it.
SET LOCAL lock_timeout = '5s';

CREATE TABLE cairn.agent_direct_session_wake (
 agent_id uuid NOT NULL REFERENCES cairn.agent_session(agent_id),
 execution_id uuid NOT NULL,
 database_generation bigint NOT NULL,
 wake_request_id uuid NOT NULL,
 delivery_id uuid NOT NULL REFERENCES cairn.agent_delivery(delivery_id) ON DELETE CASCADE,
 transport text NOT NULL CHECK (transport IN ('none','codex-queue','claude-channel')),
 PRIMARY KEY (agent_id, execution_id, database_generation, wake_request_id)
);
CREATE INDEX agent_direct_session_wake_delivery ON cairn.agent_direct_session_wake(delivery_id);

CREATE TABLE cairn.agent_direct_session_wake_evidence (
 agent_id uuid NOT NULL,
 execution_id uuid NOT NULL,
 database_generation bigint NOT NULL,
 wake_request_id uuid NOT NULL,
 phase text NOT NULL,
 sequence integer NOT NULL CHECK (sequence >= 0),
 outcome text NOT NULL,
 skip_reason text NOT NULL,
 refusal_code text NOT NULL,
 reporter text NOT NULL,
 received_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY (agent_id, execution_id, database_generation, wake_request_id, phase, sequence),
 FOREIGN KEY (agent_id, execution_id, database_generation, wake_request_id)
  REFERENCES cairn.agent_direct_session_wake ON DELETE CASCADE,
 CHECK (CASE phase
  WHEN 'skip' THEN sequence=0 AND outcome='not_tried'
  WHEN 'prepare' THEN sequence=0 AND outcome='prepared'
  WHEN 'submit' THEN sequence=0 AND outcome IN ('queued','written','refused','unavailable','uncertain')
  WHEN 'start' THEN sequence>0 AND outcome IN ('busy','started','missing','refused','unavailable','uncertain')
  WHEN 'hook' THEN outcome='observed'
  WHEN 'hook_refusal' THEN outcome IN ('activation_refused','before_claim','claim_uncertain','after_claim')
  ELSE false
 END),
 CHECK (CASE WHEN phase='skip' THEN skip_reason IN (
  'busy','channel_not_launched','channel_not_selected','channel_unconfigured',
  'lifecycle_hooks_untrusted','native_idle_stale_busy','native_transport_unavailable',
  'owner_turn_required','unknown','wake_retained')
  ELSE skip_reason='' END),
 CHECK (CASE WHEN phase='hook_refusal' OR outcome='refused' THEN refusal_code IN (
  'API_CONNECTION_FAILED','API_UNAVAILABLE','AUTHORITY_DENIED','INTENT_PENDING',
  'INVALID_HOST','INVALID_REQUEST','NATIVE_TURN_MISMATCH','NOT_FOUND','OPEN_CONFLICT',
  'PAYLOAD_UNAVAILABLE','POLICY_UNENFORCEABLE','SESSION_BUSY','STALE_LEASE',
  'STALE_SESSION','TIMEOUT','TURN_ALREADY_BOUND','VERSION_CONFLICT','unknown')
  ELSE refusal_code='' END)
);
