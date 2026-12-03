-- The singleton is enforced even for concurrent enrollment attempts. A retired
-- binding keeps its revision so release and reenrollment cannot reuse a fence.
UPDATE cairn.restore_admission SET paused=paused WHERE singleton;

ALTER TABLE cairn.agent_team_member
    DROP CONSTRAINT agent_team_member_check1,
    ADD CONSTRAINT agent_team_member_role_check CHECK (
        role IN ('root','lead','worker','documentarian') AND ((role='root') = (lead IS NULL))
    );

CREATE UNIQUE INDEX agent_team_one_documentarian ON cairn.agent_team_member(repo,campaign)
    WHERE role='documentarian' AND active;

ALTER TABLE cairn.campaign_role_binding
    ADD COLUMN holder_execution_id uuid,
    ADD COLUMN binding_active boolean NOT NULL DEFAULT true,
    ADD CONSTRAINT documentarian_execution_required CHECK (
        (role_name='documentarian') = (holder_execution_id IS NOT NULL)
    );

CREATE INDEX documentarian_active_holder ON cairn.campaign_role_binding(repo,holder_principal)
    WHERE role_name='documentarian' AND binding_active;
