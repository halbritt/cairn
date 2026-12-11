-- Continuing-role campaign launchers (CAIRN-1075). Role launch intents and
-- lease/claim/bind state live in cairn.campaign_start_role (migration 116).
-- This migration owns only the host launcher registry used to build trusted
-- server-side staffing inventory and enforce launcher admission/health.
--
-- Reverse:
--   DROP TABLE cairn.campaign_launcher;
--   DELETE FROM public.cairn_migration WHERE version=117;
UPDATE cairn.restore_admission SET paused=paused WHERE singleton;

CREATE TABLE cairn.campaign_launcher (
    repo text NOT NULL,
    name text NOT NULL,
    owner text NOT NULL DEFAULT current_setting('cairn.caller'),
    spec jsonb NOT NULL,
    supervisor_id uuid NOT NULL UNIQUE,
    database_generation bigint NOT NULL,
    revision bigint NOT NULL DEFAULT 1,
    active_count integer NOT NULL DEFAULT 0 CHECK (active_count >= 0),
    health text NOT NULL DEFAULT 'available' CHECK (health IN ('available','paused','unavailable')),
    reason text NOT NULL DEFAULT 'configured for continuing campaign roles; provider capacity not measured',
    health_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    retry_at timestamptz,
    route_ready boolean NOT NULL DEFAULT true,
    route_reason text NOT NULL DEFAULT '',
    heartbeat_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    expires_at timestamptz NOT NULL DEFAULT clock_timestamp()+interval '90 seconds',
    next_launch_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (repo, name)
);

CREATE INDEX campaign_launcher_owner_idx ON cairn.campaign_launcher(repo, owner, name);
