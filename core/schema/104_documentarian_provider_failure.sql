-- Existing-session editors receive Claude's StopFailure without a fresh-worker
-- wake attempt. Keep one typed observation per campaign and visibility.
UPDATE cairn.restore_admission SET paused=paused WHERE singleton;

CREATE TABLE cairn.documentarian_provider_failure (
    repo text NOT NULL,
    campaign text NOT NULL,
    sensitivity text NOT NULL CHECK (sensitivity IN ('local','shareable')),
    binding_revision bigint NOT NULL CHECK (binding_revision > 0),
    execution_id uuid NOT NULL,
    kind text NOT NULL CHECK (kind IN ('authentication','quota','rate_limit','billing')),
    observed_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (repo,campaign,sensitivity),
    FOREIGN KEY (repo,campaign) REFERENCES cairn.agent_team_campaign ON DELETE CASCADE
);
