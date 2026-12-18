-- CAIRN-834: provenance for single-wake campaign topic posts.
--
-- A topic publication bound to a campaign, without a response group, gets one
-- delivery. Its row here marks it as single-wake from publication, and the
-- eligible rows record the members that qualified at that moment. Recovery
-- moves only marked notices, and only to a recorded member that still
-- qualifies. Earlier topic events have no row and keep their history; this
-- migration backfills nothing and changes no existing row.
CREATE TABLE cairn.agent_single_wake (
 event_id uuid PRIMARY KEY REFERENCES cairn.agent_event(event_id),
 eligible integer NOT NULL CHECK (eligible >= 0),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp()
);

CREATE TABLE cairn.agent_single_wake_eligible (
 event_id uuid NOT NULL REFERENCES cairn.agent_single_wake(event_id),
 consumer text NOT NULL,
 PRIMARY KEY (event_id, consumer)
);
