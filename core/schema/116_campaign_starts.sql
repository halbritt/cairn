-- Durable campaign start (CAIRN-1074). A chief of staff requests a start;
-- the store keeps the staffing decision snapshot, the per-role plan, the
-- capacity it holds while sessions launch, and a transition log. The selected
-- lead accepts from its own session and becomes the campaign root; the start
-- then enrolls its planned roster through the existing team tables.
--
-- Reverse (no team campaign row depends on these tables):
--   DROP TABLE cairn.campaign_start_transition;
--   DROP TABLE cairn.campaign_start_reservation;
--   DROP TABLE cairn.campaign_start_selection;
--   DROP TABLE cairn.campaign_start_role;
--   DROP TABLE cairn.campaign_start;
--   DELETE FROM public.cairn_migration WHERE version=116;
UPDATE cairn.restore_admission SET paused=paused WHERE singleton;

CREATE TABLE cairn.campaign_start (
    repo text NOT NULL CHECK (octet_length(btrim(repo)) BETWEEN 1 AND 256 AND repo <> '*'),
    start_id uuid NOT NULL,
    ordinal bigint GENERATED ALWAYS AS IDENTITY UNIQUE,
    campaign text NOT NULL CHECK (campaign ~ '^[A-Za-z0-9_.-]{1,64}$'),
    project text NOT NULL DEFAULT '' CHECK (octet_length(project) <= 256 AND project <> '*'),
    workspace text NOT NULL DEFAULT '' CHECK (octet_length(workspace) <= 4096),
    chief text NOT NULL CHECK (octet_length(chief) BETWEEN 1 AND 256),
    chief_request_id uuid NOT NULL,
    reply_to text CHECK (reply_to IS NULL OR reply_to ~ '^agent/[0-9a-f-]{36}$'),
    description text CHECK (description IS NULL OR octet_length(description) BETWEEN 1 AND 8192),
    sensitivity text NOT NULL CHECK (sensitivity IN ('local', 'shareable')),
    staffing jsonb NOT NULL CHECK (jsonb_typeof(staffing) = 'object'),
    state text NOT NULL CHECK (state IN ('awaiting_lead', 'lead_unavailable', 'enrolling', 'ready', 'partial', 'cancelled', 'completed')),
    state_reason text NOT NULL DEFAULT '' CHECK (octet_length(state_reason) <= 1024),
    accepted_by text,
    accepted_execution_id uuid,
    accepted_at timestamptz,
    selection_seq integer NOT NULL DEFAULT 1 CHECK (selection_seq >= 1),
    lead_event_id uuid,
    last_event_id uuid,
    result_outcome text CHECK (result_outcome IN ('completed', 'failed', 'abandoned')),
    result_record_id uuid,
    result_version integer CHECK (result_version >= 1),
    result_summary text CHECK (octet_length(result_summary) <= 280),
    result_by text,
    result_at timestamptz,
    declined text[] NOT NULL DEFAULT '{}' CHECK (cardinality(declined) <= 64),
    revision bigint NOT NULL DEFAULT 1 CHECK (revision >= 1),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (repo, start_id),
    UNIQUE (repo, chief, chief_request_id),
    CHECK ((accepted_by IS NULL) = (accepted_at IS NULL)),
    CHECK ((result_outcome IS NULL) = (result_record_id IS NULL)
        AND (result_record_id IS NULL) = (result_version IS NULL)
        AND (result_record_id IS NULL) = (result_at IS NULL)),
    CHECK (state <> 'completed' OR result_outcome IS NOT NULL)
);

-- One open start per campaign name; a finished start keeps its history.
CREATE UNIQUE INDEX campaign_start_one_open ON cairn.campaign_start(repo, campaign)
    WHERE state IN ('awaiting_lead', 'lead_unavailable', 'enrolling', 'partial');
CREATE INDEX campaign_start_campaign_idx ON cairn.campaign_start(repo, campaign, ordinal DESC);
CREATE INDEX campaign_start_chief_idx ON cairn.campaign_start(repo, chief, ordinal DESC);

CREATE TABLE cairn.campaign_start_role (
    repo text NOT NULL,
    start_id uuid NOT NULL,
    role text NOT NULL CHECK (role IN ('lead', 'builder', 'reviewer', 'documentarian', 'dispatch')),
    team_role text NOT NULL CHECK (team_role IN ('root', 'worker', 'documentarian', 'dispatch')),
    role_label text NOT NULL CHECK (octet_length(role_label) BETWEEN 1 AND 160),
    required boolean NOT NULL,
    state text NOT NULL CHECK (state IN ('blocked', 'planned', 'launching', 'bound', 'enrolled', 'failed', 'declined', 'released')),
    reason text NOT NULL DEFAULT '' CHECK (octet_length(reason) <= 128),
    detail text NOT NULL DEFAULT '' CHECK (octet_length(detail) <= 2048),
    mode text CHECK (mode IN ('existing', 'headless')),
    candidate_id text CHECK (octet_length(candidate_id) BETWEEN 1 AND 256),
    capacity_key text CHECK (octet_length(capacity_key) BETWEEN 1 AND 256),
    route_id text CHECK (octet_length(route_id) <= 256),
    harness text CHECK (octet_length(harness) <= 64),
    model text CHECK (octet_length(model) <= 256),
    launcher_id text CHECK (octet_length(launcher_id) BETWEEN 1 AND 128),
    workspace text CHECK (octet_length(workspace) <= 4096),
    selection_seq integer NOT NULL CHECK (selection_seq >= 1),
    attempt integer NOT NULL DEFAULT 1 CHECK (attempt >= 1),
    principal text CHECK (principal ~ '^agent/[0-9a-f-]{36}$'),
    execution_id uuid,
    launch_attempt_id uuid,
    launch_claimed_by text,
    launch_claimed_at timestamptz,
    launch_lease_expires_at timestamptz,
    expected_binding text CHECK (octet_length(expected_binding) BETWEEN 1 AND 256),
    expected_native_session text CHECK (octet_length(expected_native_session) BETWEEN 1 AND 256),
    bound_attempt_id uuid,
    enrolled_at timestamptz,
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (repo, start_id, role),
    FOREIGN KEY (repo, start_id) REFERENCES cairn.campaign_start(repo, start_id) ON DELETE CASCADE,
    CHECK ((role = 'lead') = (team_role = 'root')),
    CHECK (state <> 'blocked' OR mode IS NULL),
    CHECK (mode IS NOT NULL OR state IN ('blocked', 'released')),
    CHECK (mode IS NULL OR (candidate_id IS NOT NULL AND capacity_key IS NOT NULL AND harness IS NOT NULL)),
    CHECK (mode IS DISTINCT FROM 'existing' OR principal IS NOT NULL),
    CHECK (mode IS DISTINCT FROM 'headless' OR launcher_id IS NOT NULL),
    CHECK (state NOT IN ('bound', 'enrolled') OR principal IS NOT NULL),
    CHECK ((state = 'launching') = (launch_attempt_id IS NOT NULL)),
    CHECK ((launch_attempt_id IS NULL) = (launch_lease_expires_at IS NULL)
        AND (launch_attempt_id IS NULL) = (launch_claimed_by IS NULL)
        AND (launch_attempt_id IS NULL) = (launch_claimed_at IS NULL)),
    CHECK ((state = 'enrolled') = (enrolled_at IS NOT NULL))
);

-- A session is planned for at most one pending role across all starts.
CREATE UNIQUE INDEX campaign_start_role_one_pending_session ON cairn.campaign_start_role(repo, principal)
    WHERE principal IS NOT NULL AND state IN ('planned', 'launching', 'bound');
CREATE INDEX campaign_start_role_launch_idx ON cairn.campaign_start_role(repo, launcher_id, updated_at)
    WHERE mode = 'headless' AND state IN ('planned', 'launching');

-- Append-only staffing decisions: the whole preview and the trusted inventory
-- it was computed from, so a start can explain each selection later.
CREATE TABLE cairn.campaign_start_selection (
    repo text NOT NULL,
    start_id uuid NOT NULL,
    seq integer NOT NULL CHECK (seq >= 1),
    snapshot_id text NOT NULL CHECK (snapshot_id ~ '^[0-9a-f]{64}$'),
    roles text[] NOT NULL CHECK (cardinality(roles) BETWEEN 1 AND 5),
    snapshot jsonb NOT NULL CHECK (jsonb_typeof(snapshot) = 'object'),
    inventory jsonb NOT NULL CHECK (jsonb_typeof(inventory) = 'object'),
    selected_by text NOT NULL DEFAULT current_setting('cairn.caller'),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (repo, start_id, seq),
    FOREIGN KEY (repo, start_id) REFERENCES cairn.campaign_start(repo, start_id) ON DELETE CASCADE
);

-- Capacity a role holds from selection until its session is enrolled or the
-- role ends. Concurrent chiefs cannot both hold one capacity key.
CREATE TABLE cairn.campaign_start_reservation (
    repo text NOT NULL,
    start_id uuid NOT NULL,
    role text NOT NULL,
    attempt integer NOT NULL CHECK (attempt >= 1),
    capacity_key text NOT NULL CHECK (octet_length(capacity_key) BETWEEN 1 AND 256),
    reserved_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    released_at timestamptz,
    PRIMARY KEY (repo, start_id, role, attempt),
    FOREIGN KEY (repo, start_id, role) REFERENCES cairn.campaign_start_role(repo, start_id, role) ON DELETE CASCADE
);

CREATE UNIQUE INDEX campaign_start_capacity_held ON cairn.campaign_start_reservation(repo, capacity_key)
    WHERE released_at IS NULL;

CREATE TABLE cairn.campaign_start_transition (
    repo text NOT NULL,
    start_id uuid NOT NULL,
    seq integer NOT NULL CHECK (seq >= 1),
    actor text NOT NULL DEFAULT current_setting('cairn.caller'),
    role text,
    from_state text,
    to_state text NOT NULL,
    reason text NOT NULL DEFAULT '' CHECK (octet_length(reason) <= 2048),
    event_id uuid,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (repo, start_id, seq),
    FOREIGN KEY (repo, start_id) REFERENCES cairn.campaign_start(repo, start_id) ON DELETE CASCADE
);
