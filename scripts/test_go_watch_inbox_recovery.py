#!/usr/bin/env python3
"""Run the InboxRecovery matrix with watch_inbox delegated to compiled Go watch."""
import importlib.util
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[1]
RECOVERY_TEST = Path(__file__).resolve().with_name('test_inbox_recovery.py')
spec = importlib.util.spec_from_file_location('test_inbox_recovery_base', RECOVERY_TEST)
test_inbox_recovery = importlib.util.module_from_spec(spec)
sys.modules[spec.name] = test_inbox_recovery
spec.loader.exec_module(test_inbox_recovery)

coordination = test_inbox_recovery.coordination

WATCH_SESSION_ERROR_RE = re.compile(
    r'^Cairn presence [^:\n]+: (?:[A-Z][A-Z0-9_]*: .*|.*; presence may expire)$',
    re.M,
)


class GoWatchInboxRecovery(test_inbox_recovery.InboxRecovery):
    go_watch_calls = 0
    _bin_dir = None
    _bin_path = None
    _orig_watch_inbox = None

    @classmethod
    def setUpClass(cls):
        super().setUpClass()
        cls.go_watch_calls = 0
        cls._bin_dir = tempfile.TemporaryDirectory(prefix='cairn338-go-watch-')
        cls._bin_path = Path(cls._bin_dir.name) / 'cairn-lifecycle'
        subprocess.run(
            ['go', 'build', '-buildvcs=false', '-o', str(cls._bin_path), './cmd/cairn-lifecycle'],
            cwd=str(ROOT),
            check=True,
        )
        cls._orig_watch_inbox = coordination.watch_inbox
        coordination.watch_inbox = cls._go_watch_inbox

    @classmethod
    def tearDownClass(cls):
        try:
            if cls._orig_watch_inbox is not None:
                coordination.watch_inbox = cls._orig_watch_inbox
            if cls._bin_dir is not None:
                cls._bin_dir.cleanup()
        finally:
            super().tearDownClass()
        sys.stderr.write(f'Go watch_inbox calls: {cls.go_watch_calls}\n')
        sys.stderr.flush()
        if cls.go_watch_calls <= 0:
            raise AssertionError(f'expected calls to reach the Go watcher, got {cls.go_watch_calls}')

    @classmethod
    def _go_watch_inbox(cls, config, state, path):
        root = Path(config['cairn']).parent
        replies_path = root / 'replies.json'
        log_path = root / 'log.jsonl'
        saved_agent = json.loads(json.dumps(state.get('agent')))
        saved_process = json.loads(json.dumps(state.get('process')))
        had_process = 'process' in state
        had_pending = 'inbox_pending' in state

        state_copy = json.loads(json.dumps(state))
        state_copy['process'] = coordination.process_reference(os.getpid())
        if isinstance(state_copy.get('agent'), dict) and 'metadata' not in state_copy['agent']:
            state_copy['agent'] = dict(
                state_copy['agent'], metadata=dict(state='busy', delivery_mode='')
            )
        coordination.write_state(path, state_copy)

        replies = (
            json.loads(replies_path.read_text(encoding='utf-8'))
            if replies_path.exists()
            else {}
        )
        replies['agent-heartbeat'] = [
            dict(ok=True, status='OK', data=state_copy['agent'])
        ]
        replies_path.write_text(json.dumps(replies), encoding='utf-8')

        cfg_dir = Path(config['state_dir']).parent / 'go_watch_cfg'
        cfg_dir.mkdir(parents=True, exist_ok=True)
        cfg_file = cfg_dir / 'binding.json'
        cfg_file.write_text(json.dumps(config), encoding='utf-8')
        proc = subprocess.run(
            [str(cls._bin_path), 'coordination', 'watch', '--config-dir', str(cfg_dir), '--once'],
            capture_output=True,
            text=True,
            check=False,
        )
        if proc.stderr:
            sys.stderr.write(proc.stderr)
        if proc.returncode != 0:
            raise AssertionError(
                f'go watch exited {proc.returncode}:\nstderr:\n{proc.stderr}\nstdout:\n{proc.stdout}'
            )
        if WATCH_SESSION_ERROR_RE.search(proc.stderr):
            raise AssertionError(f'go watch reported session error:\n{proc.stderr}')
        cls.go_watch_calls += 1

        # Remove the synthetic watchSessionOnce agent-heartbeat log entry so unit tests
        # asserting watch_inbox's direct calls see exact parity.
        if log_path.exists():
            lines = [
                line
                for line in log_path.read_text(encoding='utf-8').splitlines()
                if json.loads(line).get('operation') != 'agent-heartbeat'
            ]
            log_path.write_text(
                '\n'.join(lines) + ('\n' if lines else ''), encoding='utf-8'
            )

        updated = json.loads(path.read_text(encoding='utf-8'))
        if saved_agent is not None:
            updated['agent'] = saved_agent
        if not had_process:
            updated.pop('process', None)
        else:
            updated['process'] = saved_process
        if not had_pending:
            updated.pop('inbox_pending', None)
        coordination.write_state(path, updated)
        state.clear()
        state.update(updated)
        return None


# Inherited InboxRecovery tests that never call coordination.watch_inbox,
# directly or through a fixture helper (released_with_pending_reply calls it):
# in process they reach no watcher (watch_once is the only other caller, and
# only main() runs it), and their subprocesses run coordination.py unpatched. Under
# this class they would repeat the Python run of test_inbox_recovery.py without
# starting the Go binary, so they are not collected here. A new base test runs
# under Go unless it is listed.
PYTHON_ONLY_INHERITED = (
    'test_only_requests_cue_memory_after_exact_task_source_read',
    'test_opted_in_notice_inlines_checked_source_with_short_settlement_handle',
    'test_compact_handle_reads_exact_source_and_journals_explicit_settlement',
    'test_compact_capability_rollback_keeps_issued_handle_settleable',
    'test_committed_compact_settlement_does_not_reopen_forgotten_source',
    'test_committed_compact_settlement_refuses_forgotten_payload',
    'test_compact_handle_refuses_wrong_session_expiry_forgetting_and_restore',
    'test_compact_handle_rejects_rebound_context_before_api_access',
    'test_oversized_compact_source_requires_read_and_failed_settlement_is_idempotent',
    'test_compact_ignored_settlement_keeps_reason_code',
    'test_notice_batch_uses_new_handle_and_separate_settlements',
    'test_notice_batch_unavailable_source_can_settle_failed_explicitly',
    'test_context_routes_every_command_through_the_journal',
    'test_finish_reply_uses_committed_result_and_independent_identities',
    'test_finish_reply_both_intents_are_durable_before_completion',
    'test_finish_reply_lost_completion_replays_then_publishes',
    'test_finish_reply_recovers_after_completion_before_reply_and_lost_publish',
    'test_finish_reply_watcher_materializes_reply_after_completion_crash',
    'test_finish_reply_refusal_reports_committed_completion_without_closure',
    'test_finish_reply_completion_refusal_never_publishes',
    'test_finish_reply_does_not_close_on_mismatched_success_response',
    'test_new_admission_pins_result_scope_before_claim',
    'test_codex_user_prompt_claim_pins_exact_turn_and_rejects_takeover',
    'test_lost_new_claim_recovers_persisted_policy_and_overwrites_stale_marker',
    'test_existing_and_uncertain_admissions_remain_legacy',
    'test_matching_invalid_policy_refuses_context',
    'test_policy_cannot_bind_a_different_attempt_or_session',
    'test_old_watcher_cleanup_marker_does_not_scope_another_legacy_admission',
    'test_completion_is_durable_before_it_is_sent',
    'test_committed_command_replays_through_the_api_and_a_different_body_is_refused',
    'test_refused_command_keeps_its_identity',
    'test_definitive_refusal_is_final_and_reconciliation_proceeds',
    'test_reply_needs_the_committed_result_and_is_replayed_after_completion',
    'test_leave_waits_for_an_uncertain_command',
    'test_possibly_committed_reconciliation_keeps_its_reason_and_uuid',
    'test_active_delivery_refusal_frees_the_reason',
    'test_unacknowledged_turn_end_reminder_surfaces_exact_ack_and_avoids_looping',
    'test_reminder_revision_suppresses_identical_content_and_surfaces_changed_command',
    'test_legacy_attempt_only_reminder_marker_stays_suppressed',
    'test_legacy_reminder_marker_allows_new_source_failure_instruction_once',
    'test_acknowledging_after_turn_end_reminder_completes_cleanly',
    'test_stale_lease_turn_end_never_emits_actionable_reminder',
)
for _name in PYTHON_ONLY_INHERITED:
    setattr(GoWatchInboxRecovery, _name, None)


if __name__ == '__main__':
    unittest.main()
