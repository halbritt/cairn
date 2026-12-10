-- One shared recall allowance per context window (CAIRN-1057): search
-- envelopes, expansions and restored-context compiles debit a durable
-- per-window ledger instead of being budgeted only per call. Amounts are
-- Cairn UTF-8 bytes; provider tokens are never read or converted.
-- generation_key binds the window to agent_session execution/compaction
-- state when a registered session is identifiable, so a new execution or a
-- compaction starts a fresh allowance with no manual reset. Callers without
-- a registered session share the stable 'scope' generation for their exact
-- (caller, repo, task, run) key; a new run label is a new window.
--
-- Reverse (discards recorded window charges):
--   ALTER TABLE cairn.index_session DROP COLUMN window_id;
--   DROP TABLE cairn.recall_charge;
--   DROP TABLE cairn.recall_window;
--   DELETE FROM public.cairn_migration WHERE version=111;

UPDATE cairn.restore_admission SET paused=paused WHERE singleton;

CREATE TABLE cairn.recall_window (
 window_id uuid PRIMARY KEY,
 caller text NOT NULL,
 repo text NOT NULL,
 task_id text NOT NULL,
 run_id text NOT NULL,
 generation_key text NOT NULL,
 limit_bytes integer NOT NULL CHECK(limit_bytes BETWEEN 256 AND 1000000),
 charged_bytes bigint NOT NULL DEFAULT 0 CHECK(charged_bytes>=0),
 created_at timestamptz NOT NULL DEFAULT transaction_timestamp(),
 updated_at timestamptz NOT NULL DEFAULT transaction_timestamp(),
 UNIQUE(caller,repo,task_id,run_id,generation_key)
);

CREATE TABLE cairn.recall_charge (
 charge_id uuid PRIMARY KEY,
 window_id uuid NOT NULL REFERENCES cairn.recall_window(window_id),
 receipt_id uuid REFERENCES cairn.retrieval_receipt(receipt_id),
 kind text NOT NULL CHECK(kind IN ('index','expand','expand_evidence','compile')),
 bytes integer NOT NULL CHECK(bytes>=0),
 created_at timestamptz NOT NULL DEFAULT transaction_timestamp()
);
CREATE INDEX recall_charge_window ON cairn.recall_charge(window_id,created_at);
CREATE INDEX recall_charge_receipt ON cairn.recall_charge(receipt_id);

ALTER TABLE cairn.index_session ADD COLUMN window_id uuid REFERENCES cairn.recall_window(window_id);
