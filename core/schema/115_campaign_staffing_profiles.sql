-- Profile revisions are independent of campaign lifecycle and project identity
-- is explicit. An empty project selects collection-wide preferences.
CREATE TABLE cairn.campaign_staffing_profile (
    repo text NOT NULL CHECK (octet_length(repo) BETWEEN 1 AND 256 AND repo <> '*'),
    project text NOT NULL CHECK (octet_length(project) <= 256 AND project <> '*'),
    revision bigint NOT NULL CHECK (revision >= 1),
    preferences jsonb NOT NULL CHECK (jsonb_typeof(preferences) = 'object'),
    updated_by text NOT NULL DEFAULT current_setting('cairn.caller'),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (repo, project, revision)
);
