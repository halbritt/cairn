-- Per-session campaign delivery baselines (CAIRN-1058): server-side record of
-- which campaign ledger revisions each session has actually been shown, so
-- wake snapshots render as deltas instead of full state. One cursor row per
-- (agent, repo, campaign) pins the execution, database generation and client
-- banner epoch of the last acked delivery; deleting the cursor cascades to
-- its baseline rows and is the full-snapshot reset. Baseline rows hold the
-- last delivered (or own-write absorbed) revision per ledger item.
--
-- Reverse:
--   DROP TABLE cairn.campaign_delivery_baseline;
--   DROP TABLE cairn.campaign_delivery_cursor;
--   DELETE FROM public.cairn_migration WHERE version=110;

UPDATE cairn.restore_admission SET paused=paused WHERE singleton;

CREATE TABLE cairn.campaign_delivery_cursor (
    agent_id uuid NOT NULL REFERENCES cairn.agent_session(agent_id) ON DELETE CASCADE,
    repo text NOT NULL,
    campaign text NOT NULL,
    execution_id uuid NOT NULL,
    database_generation bigint NOT NULL,
    epoch bigint NOT NULL CHECK (epoch >= 0),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (agent_id, repo, campaign),
    FOREIGN KEY (repo, campaign) REFERENCES cairn.agent_team_campaign(repo, campaign) ON DELETE CASCADE
);

CREATE TABLE cairn.campaign_delivery_baseline (
    agent_id uuid NOT NULL,
    repo text NOT NULL,
    campaign text NOT NULL,
    kind text NOT NULL CHECK (kind IN ('assignment', 'decision', 'blocker', 'hold')),
    item_key text NOT NULL CHECK (item_key ~ '^[A-Za-z0-9_.:/-]{1,128}$'),
    delivered_revision bigint NOT NULL CHECK (delivered_revision >= 1),
    absorbed boolean NOT NULL DEFAULT false,
    PRIMARY KEY (agent_id, repo, campaign, kind, item_key),
    FOREIGN KEY (agent_id, repo, campaign)
        REFERENCES cairn.campaign_delivery_cursor(agent_id, repo, campaign) ON DELETE CASCADE
);
