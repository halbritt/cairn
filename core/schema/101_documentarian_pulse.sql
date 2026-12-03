-- The last documentarian wake for a campaign. Work remains in
-- documentarian_change until the editor applies it.
UPDATE cairn.restore_admission SET paused=paused WHERE singleton;

CREATE TABLE cairn.documentarian_pulse (
    repo text NOT NULL,
    campaign text NOT NULL,
    event_id uuid NOT NULL REFERENCES cairn.agent_event(event_id) ON DELETE CASCADE,
    generation bigint NOT NULL,
    binding_revision bigint NOT NULL,
    published_at timestamptz NOT NULL,
    oldest_change_id bigint NOT NULL,
    observed_pending bigint NOT NULL CHECK (observed_pending > 0),
    PRIMARY KEY (repo,campaign),
    FOREIGN KEY (repo,campaign) REFERENCES cairn.agent_team_campaign ON DELETE CASCADE
);
