-- Dispatch campaign role (CAIRN-1055): a second singleton special role that
-- shares the documentarian binding lifecycle. The holder is execution-bound
-- and may carry a Lead-set mandate record reference. A retired binding keeps
-- its revision so release and reenrollment cannot reuse a fence.
--
-- Reverse (retire every dispatch binding and member first):
--   DROP INDEX cairn.dispatch_active_holder;
--   DROP INDEX cairn.agent_team_one_dispatch;
--   ALTER TABLE cairn.campaign_role_binding
--     DROP COLUMN mandate_record_id, DROP COLUMN mandate_version,
--     DROP CONSTRAINT special_role_execution_required,
--     ADD CONSTRAINT documentarian_execution_required CHECK (
--         (role_name='documentarian') = (holder_execution_id IS NOT NULL));
--   ALTER TABLE cairn.agent_team_member DROP CONSTRAINT agent_team_member_role_check,
--     ADD CONSTRAINT agent_team_member_role_check CHECK (
--         role IN ('root','lead','worker','documentarian') AND ((role='root') = (lead IS NULL)));
--   DELETE FROM public.cairn_migration WHERE version=114;
UPDATE cairn.restore_admission SET paused=paused WHERE singleton;

ALTER TABLE cairn.agent_team_member
    DROP CONSTRAINT agent_team_member_role_check,
    ADD CONSTRAINT agent_team_member_role_check CHECK (
        role IN ('root','lead','worker','documentarian','dispatch') AND ((role='root') = (lead IS NULL))
    );

CREATE UNIQUE INDEX agent_team_one_dispatch ON cairn.agent_team_member(repo,campaign)
    WHERE role='dispatch' AND active;

ALTER TABLE cairn.campaign_role_binding
    ADD COLUMN mandate_record_id uuid,
    ADD COLUMN mandate_version integer,
    DROP CONSTRAINT documentarian_execution_required,
    ADD CONSTRAINT special_role_execution_required CHECK (
        (role_name IN ('documentarian','dispatch')) = (holder_execution_id IS NOT NULL)
    ),
    ADD CONSTRAINT dispatch_mandate_pair CHECK (
        (mandate_record_id IS NULL) = (mandate_version IS NULL)
        AND (mandate_version IS NULL OR mandate_version >= 1)
        AND (mandate_record_id IS NULL OR role_name='dispatch')
    );

CREATE INDEX dispatch_active_holder ON cairn.campaign_role_binding(repo,holder_principal)
    WHERE role_name='dispatch' AND binding_active;
