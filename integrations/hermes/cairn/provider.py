"""SDK-compliant Cairn MemoryProvider for Hermes Agent."""
from __future__ import annotations

import json
import logging
import os
from pathlib import Path
import subprocess
import threading
import time
from typing import Any

from hermes_sdk.memory import MemoryProvider, RecallStatus, is_trivial_prompt

from .controls import change_control, conversation_key, dialogue_digest, read_control
from .engine import (
    CONTEXT_BYTES,
    PREFETCH_RERUN_TIMEOUT,
    config_path,
    engine_command,
    extract_turn_tool_observations,
    infer_hermes_home,
    is_memory_active,
    is_resume_prompt,
    neutralize_recall_fence_tags,
    run_engine,
    save_setup_config,
    selected_dialogue,
)

logger = logging.getLogger(__name__)
PACKAGE_DIR = Path(__file__).resolve().parent


class CairnProvider(MemoryProvider):
    """Hermes MemoryProvider backed by Cairn's local lifecycle engine."""

    name = 'cairn'

    def __init__(self) -> None:
        self.home: Path | None = None
        self.config: dict[str, Any] | None = None
        self.session_id = ''
        self.session_ids: list[str] = []
        self.lock = threading.RLock()
        self.context = ''
        self._pending_recall_count = 0
        self._last_recall_status: RecallStatus | None = None
        self._last_turn_number: int | None = None
        self._turn_session_id = ''
        self._turn_prompt = ''
        self._turn_active = False
        self._turn_generation = 0
        self._captured_digests: dict[str, str] = {}
        self._pre_adopted_sessions: set[str] = set()
        self.platform = 'cli'
        self.gateway_session_key = ''
        self.control_key = ''
        self._cwd = ''
        self._recorded_cwds: dict[str, str] = {}
        self.enabled = False
        self._closed = False
        self.compaction_attempted = False
        self.warning_callback: Any = None
        self.last_dialogue: list[dict[str, str]] = []
        self.pending_dialogue: list[dict[str, str]] | None = None
        self.capture_pending = False
        self.binding: dict[str, Any] | None = None
        self.turn_capture = False
        self._started_sessions: set[str] = set()

    def _supports_session_start(self) -> bool:
        commands = self.config.get('commands') if type(self.config) is dict else None
        return isinstance(commands, dict) and 'SessionStart' in commands

    def _remember_session_id(self, session_id: str) -> None:
        self.session_ids = [s for s in self.session_ids if s != session_id][-31:] + [session_id]

    def _record_captured(self, session_id: str, digest: str) -> None:
        self._captured_digests.pop(session_id, None)
        self._captured_digests[session_id] = digest
        while len(self._captured_digests) > 32:
            oldest = next(iter(self._captured_digests))
            del self._captured_digests[oldest]

    @staticmethod
    def config_path(home: str | Path) -> Path:
        return config_path(home, PACKAGE_DIR)

    def is_available(self) -> bool:
        home = self.home if self.home is not None else infer_hermes_home(PACKAGE_DIR)
        return self.config_path(home).is_file()

    def unavailable_reason(self) -> str:
        return (
            "Cairn lifecycle configuration not found; run 'hermes memory setup cairn' "
            "or 'cairn plugin install hermes'."
        )

    def initialize(self, session_id: str, **kwargs: Any) -> None:
        with self.lock:
            self._closed = False
            self.home = Path(kwargs['hermes_home'])
            self.config = json.loads(self.config_path(self.home).read_text(encoding='utf-8'))
            self.session_id = session_id
            self.session_ids = [session_id]
            self.platform = kwargs.get('platform', 'cli') or 'cli'
            self.gateway_session_key = kwargs.get('gateway_session_key', '') or ''
            self._cwd = kwargs.get('cwd', '') or ''
            self.control_key = conversation_key(
                'cli' if self.platform == 'cli' else 'gateway',
                self.gateway_session_key or session_id,
            )
            self.load_context()
            parent_session_id = kwargs.get('parent_session_id', '') or ''
            self.enabled = (
                kwargs.get('agent_context', 'primary') == 'primary'
                and self.platform not in ('cron', 'subagent', 'flush', 'auxiliary')
                and not parent_session_id
            )
            self.warning_callback = kwargs.get('warning_callback')

    def get_tool_schemas(self) -> list[dict[str, Any]]:
        return []  # Explicit tools belong to Cairn's ordinary authenticated MCP facade.

    def get_config_schema(self) -> list[dict[str, Any]]:
        return [
            {
                'key': 'cairn',
                'label': 'Cairn executable',
                'type': 'text',
                'required': True,
                'description': 'Path to the cairn CLI executable.',
                'default': 'cairn',
            },
            {
                'key': 'cairn_lifecycle',
                'label': 'cairn-lifecycle executable',
                'type': 'text',
                'required': True,
                'description': 'Path to the cairn-lifecycle executable.',
                'default': 'cairn-lifecycle',
            },
            {
                'key': 'socket',
                'label': 'API socket path',
                'type': 'text',
                'required': True,
                'description': 'Path to the local Cairn Unix API socket (e.g. ~/.local/share/cairn/api.sock).',
            },
            {
                'key': 'token_file',
                'label': 'Profile token file path',
                'type': 'text',
                'required': True,
                'description': 'Path to an existing Cairn profile token file (never enter a raw token value).',
            },
            {
                'key': 'repo',
                'label': 'Collection',
                'type': 'text',
                'required': True,
                'description': 'Cairn collection name for this profile (e.g. /example/project).',
            },
            {
                'key': 'claude',
                'label': 'Selector executable',
                'type': 'text',
                'required': True,
                'description': 'Path to the local selector CLI executable used by cairn-lifecycle.',
                'default': 'claude',
            },
            {
                'key': 'model',
                'label': 'Selector model',
                'type': 'text',
                'required': False,
                'description': 'Optional selector model identifier.',
            },
        ]

    def save_config(self, values: dict[str, Any], hermes_home: str) -> None:
        save_setup_config(values, hermes_home, package_dir=PACKAGE_DIR)

    def load_context(self) -> None:
        if self.home is None or not self.control_key:
            return
        record = read_control(self.home, self.control_key)
        self.binding = record.get('binding')
        self.turn_capture = record.get('turn_capture', False)
        raw_cwds = record.get('session_cwds')
        self._recorded_cwds = (
            {k: v for k, v in raw_cwds.items() if isinstance(k, str) and isinstance(v, str) and v}
            if isinstance(raw_cwds, dict) else {}
        )

    def _rekey_control(self, new_session_id: str) -> None:
        """Keep control_key aligned with cairn-controls after a session switch without a gateway key."""
        if self.platform == 'cli' or self.gateway_session_key or not new_session_id:
            return
        new_key = conversation_key('gateway', new_session_id)
        old_key = self.control_key
        if new_key == old_key:
            return
        self.control_key = new_key
        if self.home is None or not old_key:
            return
        try:
            old_record = read_control(self.home, old_key)
            if not old_record:
                return
            transferred_pending = False
            with change_control(self.home, new_key) as new_record:
                if 'binding' not in new_record and old_record.get('binding') is not None:
                    new_record['binding'] = old_record['binding']
                if 'turn_capture' not in new_record and old_record.get('turn_capture'):
                    new_record['turn_capture'] = True
                old_cwds = old_record.get('session_cwds')
                if isinstance(old_cwds, dict) and old_cwds:
                    raw_new_cwds = new_record.get('session_cwds')
                    merged = {
                        k: v for k, v in old_cwds.items()
                        if isinstance(k, str) and isinstance(v, str) and v
                    }
                    if isinstance(raw_new_cwds, dict):
                        for k, v in raw_new_cwds.items():
                            if isinstance(k, str) and isinstance(v, str) and v:
                                merged.pop(k, None)
                                merged[k] = v
                    while len(merged) > 32:
                        del merged[next(iter(merged))]
                    if merged:
                        new_record['session_cwds'] = merged
                if old_record.get('pending') and not new_record.get('pending'):
                    new_record.update(
                        pending=True,
                        session_id=old_record.get('session_id'),
                        cwd=old_record.get('cwd'),
                        platform=old_record.get('platform', self.platform),
                        pending_digest=old_record.get('pending_digest'),
                    )
                    if 'last_capture' not in new_record and old_record.get('last_capture') is not None:
                        new_record['last_capture'] = old_record['last_capture']
                    transferred_pending = True
            if transferred_pending:
                with change_control(self.home, old_key) as stale_record:
                    if stale_record.get('pending') and stale_record.get('pending_digest') == old_record.get('pending_digest'):
                        stale_record['pending'] = False
        except (OSError, ValueError):
            logger.warning('Cairn control state could not be carried over after session switch')

    def selected_dialogue(self, messages: list[dict[str, Any]]) -> list[dict[str, str]]:
        return selected_dialogue(messages, turn_capture=self.turn_capture)

    def update_control(self, **fields: Any) -> None:
        if self.home is None or not self.control_key:
            return
        try:
            with change_control(self.home, self.control_key) as record:
                record.update(fields)
        except (OSError, ValueError):
            logger.warning('Cairn status could not be stored; memory outcome is unavailable in /cairn status')

    def capture_result(
        self,
        result: dict[str, Any] | None,
        messages: list[dict[str, str]] | None = None,
        *,
        session_id: str | None = None,
    ) -> None:
        target_session = session_id if session_id is not None else self.session_id
        is_current = target_session == self.session_id
        attempted = self.last_dialogue if messages is None else messages
        failed = result is None
        if is_current:
            self.capture_pending = failed
            self.pending_dialogue = list(attempted) if failed else None
            digest_source = self.pending_dialogue if self.pending_dialogue is not None else self.last_dialogue
        else:
            digest_source = attempted
        digest = dialogue_digest(digest_source)
        target_cwd = self.cwd(target_session)
        if self.home is None or not self.control_key:
            return
        try:
            with change_control(self.home, self.control_key) as record:
                existing_pending = bool(record.get('pending'))
                existing_session = record.get('session_id')
                other_session_pending = (
                    existing_pending
                    and isinstance(existing_session, str)
                    and bool(existing_session)
                    and existing_session != target_session
                )
                if failed:
                    # The control record holds one pending capture: never let a late
                    # non-current session overwrite a pending capture for another session.
                    if not is_current and other_session_pending:
                        return
                    record.update(
                        pending=True,
                        session_id=target_session,
                        cwd=target_cwd,
                        platform=self.platform,
                        pending_digest=digest,
                    )
                else:
                    # Preserve an unconfirmed pending capture belonging to another session
                    # until it is retried, discarded, or replaced by a current-session failure.
                    if other_session_pending:
                        return
                    if is_current or (existing_pending and existing_session == target_session):
                        record.update(
                            pending=False,
                            session_id=target_session,
                            cwd=target_cwd,
                            platform=self.platform,
                            pending_digest=digest,
                        )
        except (OSError, ValueError):
            logger.warning('Cairn status could not be stored; memory outcome is unavailable in /cairn status')

    def cwd(self, session_id: str | None = None) -> str:
        sid = session_id if session_id is not None else self.session_id
        recorded = self._recorded_cwds.get(sid) if sid else ''
        return recorded or self._cwd or os.environ.get('TERMINAL_CWD') or os.getcwd()

    def active(self, session_id: str | None = None) -> bool:
        return is_memory_active(self.cwd(session_id), self.binding, enabled=self.enabled and not self._closed)

    def discard_dialogue(self, disabled: bool = True) -> None:
        self._turn_generation += 1
        self._turn_active = False
        self._turn_prompt = ''
        self.context = ''
        self._pending_recall_count = 0
        self._last_recall_status = None
        self.last_dialogue = []
        self.pending_dialogue = None
        self.capture_pending = False
        self._captured_digests.pop(self.session_id, None)
        if disabled:
            if self.home is None or not self.control_key:
                return
            try:
                with change_control(self.home, self.control_key) as record:
                    existing_session = record.get('session_id')
                    other_session_pending = (
                        bool(record.get('pending'))
                        and isinstance(existing_session, str)
                        and bool(existing_session)
                        and existing_session != self.session_id
                    )
                    if not other_session_pending:
                        record['pending'] = False
                    record['last_capture'] = dict(outcome='disabled', at=time.time())
            except (OSError, ValueError):
                logger.warning('Cairn status could not be stored; memory outcome is unavailable in /cairn status')

    def engine_command(self, event: str) -> tuple[list[str], int]:
        return engine_command(self.config, event)

    def _prepare_engine_call(
        self,
        event: str,
        *,
        session_id: str | None = None,
        timeout_cap: float | None = None,
        fields: dict[str, Any],
    ) -> tuple[list[str], dict[str, Any], int | float] | None:
        self.load_context()
        target_session = session_id if session_id is not None else self.session_id
        if not self.active(target_session):
            return None
        if isinstance(self.config, dict) and self.config.get('id') and event not in self.config.get('commands', {}):
            return None
        payload: dict[str, Any] = dict(hook_event_name=event, session_id=target_session, cwd=self.cwd(target_session))
        payload.update(fields)
        if self.binding:
            payload.update(self.binding)
        command, timeout = self.engine_command(event)
        if isinstance(self.config, dict) and self.config.get('id'):
            payload['hook_event_name'] = command[-1]
        effective_timeout: int | float = timeout
        if timeout_cap is not None:
            effective_timeout = max(0.5, min(float(timeout), float(timeout_cap)))
        return command, payload, effective_timeout

    def _execute_engine_call(
        self,
        event: str,
        command: list[str],
        payload: dict[str, Any],
        timeout: int | float,
        started: float,
    ) -> dict[str, Any] | None:
        process = run_engine(command, payload, timeout=timeout)
        if process.returncode:
            raise RuntimeError('memory operation failed; selected save or retrieval not confirmed')
        result = json.loads(process.stdout)
        if not isinstance(result, dict):
            raise ValueError('invalid engine response')
        field = 'last_recall' if event == 'UserPromptSubmit' else 'last_capture'
        status = result.get('cairn_status', {})
        if event in ('UserPromptSubmit', 'PreCompact', 'SessionEnd') and isinstance(status, dict) and field in status:
            self.update_control(**{field: dict(status[field], seconds=time.monotonic() - started)})
        if isinstance(status, dict) and status.get('workstream'):
            self.update_control(workstream=status['workstream'])
        logger.info('Cairn %s completed in %.3fs', event, time.monotonic() - started)
        self.show_warning(result)
        return result

    def _handle_engine_failure(self, event: str, started: float) -> None:
        # Subprocess output can contain private dialogue. Only report operation/status.
        warning = f'Cairn {event} failed or timed out; use explicit memory tools or retry the checkpoint.'
        logger.warning(warning)
        if event in ('UserPromptSubmit', 'PreCompact', 'SessionEnd'):
            field = 'last_recall' if event == 'UserPromptSubmit' else 'last_capture'
            self.update_control(**{field: dict(outcome='failed', seconds=time.monotonic() - started, at=time.time())})
        if callable(self.warning_callback):
            try:
                self.warning_callback(warning)
            except Exception:
                pass

    def invoke(
        self,
        event: str,
        *,
        session_id: str | None = None,
        hold_lock: bool = True,
        timeout_cap: float | None = None,
        **fields: Any,
    ) -> dict[str, Any] | None:
        started = time.monotonic()
        try:
            if hold_lock:
                with self.lock:
                    prepared = self._prepare_engine_call(
                        event, session_id=session_id, timeout_cap=timeout_cap, fields=fields
                    )
                    if prepared is None:
                        return None
                    return self._execute_engine_call(event, *prepared, started)
            with self.lock:
                prepared = self._prepare_engine_call(
                    event, session_id=session_id, timeout_cap=timeout_cap, fields=fields
                )
            if prepared is None:
                return None
            return self._execute_engine_call(event, *prepared, started)
        except (OSError, subprocess.TimeoutExpired, ValueError, KeyError, RuntimeError):
            self._handle_engine_failure(event, started)
            return None

    def show_warning(self, result: dict[str, Any]) -> None:
        """Show the user a warning the hook replied with.

        Hermes has no place for a hook's systemMessage, so a background save
        that failed, was skipped or could not be confirmed is shown through
        Hermes's warning callback. The hook marks such a warning shown when
        it replies, so it is shown once.
        """
        message = result.get('systemMessage')
        if not isinstance(message, str) or not message.strip():
            return
        for warning in message.strip().splitlines():
            logger.warning(warning)
            if callable(self.warning_callback):
                try:
                    self.warning_callback(warning)
                except Exception:
                    pass

    @staticmethod
    def _extract_recall(result: dict[str, Any] | None) -> tuple[str, int]:
        if not isinstance(result, dict):
            return '', 0
        context = result.get('hookSpecificOutput', {}).get('additionalContext', '')
        if isinstance(context, str) and context:
            escaped = neutralize_recall_fence_tags(context)
            if len(escaped.encode('utf-8')) <= CONTEXT_BYTES:
                records = result.get('cairn_status', {}).get('last_recall', {}).get('records')
                return escaped, len(records) if isinstance(records, list) else 0
        return '', 0

    def on_turn_start(self, turn_number: int, message: str, **kwargs: Any) -> None:
        with self.lock:
            if self._closed:
                return
            if (
                turn_number is not None
                and turn_number == self._last_turn_number
                and self._turn_session_id == self.session_id
            ):
                return
            self._turn_generation += 1
            my_gen = self._turn_generation
            my_session_id = self.session_id
            self._last_turn_number = turn_number
            self._turn_session_id = my_session_id
            self.context = ''
            self._pending_recall_count = 0
            self._last_recall_status = None
            self.compaction_attempted = False
            if kwargs.get('cwd'):
                self._cwd = str(kwargs['cwd'])
            self.load_context()
            if not self.active():
                self.discard_dialogue()
                return
            prompt = message if isinstance(message, str) else ''
            self._turn_prompt = prompt
            self._turn_active = True
            self.capture_pending = True
            if my_session_id not in self._started_sessions:
                if self._supports_session_start():
                    self.invoke('SessionStart', session_id=my_session_id, source='startup', prompt='')
                self._started_sessions.add(my_session_id)
            # Hermes skips prefetch() for trivial prompts (including bare "continue").
            # Skip UserPromptSubmit here so cairn-controls can handle bare "continue"
            # without recalling twice, and so unused recall is never cached.
            if is_trivial_prompt(prompt):
                return
            source = 'resume' if is_resume_prompt(prompt) else ''

        # Run recall outside self.lock so a late recall cannot block or leak into a newer turn.
        result = self.invoke('UserPromptSubmit', session_id=my_session_id, hold_lock=False,
                             prompt=prompt, source=source)
        context, count = self._extract_recall(result)
        with self.lock:
            if self._closed or self._turn_generation != my_gen or self.session_id != my_session_id:
                return
            if context:
                self.context = context
                self._pending_recall_count = count

    def prefetch(self, query: str, *, session_id: str = '') -> str:
        deadline = time.monotonic() + PREFETCH_RERUN_TIMEOUT
        rerun_prompt = ''
        rerun_gen = 0
        with self.lock:
            self._last_recall_status = None
            if self._closed:
                self.context = ''
                self._pending_recall_count = 0
                self._turn_active = False
                return ''
            if session_id and session_id != self.session_id:
                # Never return another session's cached recall. When on_turn_start ran
                # before a queued /new on_session_switch, adopt the new session_id,
                # align control_key for non-gateway surfaces, and rerun recall inside
                # Hermes's 8 s prefetch limit.
                if not self._turn_active:
                    return ''
                self._turn_generation += 1
                rerun_gen = self._turn_generation
                self._remember_session_id(session_id)
                self.session_id = session_id
                self._turn_session_id = session_id
                self._pre_adopted_sessions.add(session_id)
                self._rekey_control(session_id)
                self.load_context()
                self.context = ''
                self._pending_recall_count = 0
                self._turn_active = False
                self.last_dialogue = []
                self.pending_dialogue = None
                self.compaction_attempted = False
                if not self.active(session_id):
                    self.discard_dialogue()
                    return ''
                self.capture_pending = True
                rerun_prompt = query if isinstance(query, str) and query else self._turn_prompt
            else:
                self.load_context()
                effective_session = session_id or self.session_id
                if not self.active(effective_session):
                    self.context = ''
                    self._pending_recall_count = 0
                    self._turn_active = False
                    return ''
                context = self.context
                count = self._pending_recall_count
                self.context = ''
                self._pending_recall_count = 0
                self._turn_active = False
                if not context or len(context.encode('utf-8')) > CONTEXT_BYTES:
                    return ''
                self._last_recall_status = RecallStatus(provider_label='Cairn', count=count)
                return context

        if not rerun_prompt or is_trivial_prompt(rerun_prompt):
            return ''
        with self.lock:
            needs_start = session_id not in self._started_sessions and self._supports_session_start()
        if needs_start:
            rem = deadline - time.monotonic()
            if rem >= 1.0:
                self.invoke('SessionStart', session_id=session_id, hold_lock=False,
                            timeout_cap=rem, source='startup', prompt='')
                with self.lock:
                    self._started_sessions.add(session_id)
        rem = deadline - time.monotonic()
        if rem < 0.5:
            return ''
        source = 'resume' if is_resume_prompt(rerun_prompt) else ''
        result = self.invoke('UserPromptSubmit', session_id=session_id, hold_lock=False,
                             timeout_cap=rem, prompt=rerun_prompt, source=source)
        context, count = self._extract_recall(result)
        with self.lock:
            if self._closed or self._turn_generation != rerun_gen or self.session_id != session_id:
                return ''
            if not context:
                return ''
            self._last_recall_status = RecallStatus(provider_label='Cairn', count=count)
            return context

    def recall_status(self) -> RecallStatus | None:
        with self.lock:
            return self._last_recall_status

    def sync_turn(
        self,
        user_content: str,
        assistant_content: str,
        *,
        session_id: str = '',
        messages: list[dict[str, Any]] | None = None,
        turn_author: dict[str, Any] | None = None,
    ) -> None:
        with self.lock:
            if self._closed:
                return
            target_session = session_id or self.session_id
            is_current = target_session == self.session_id
            if not is_current and target_session not in self.session_ids:
                return
            self.load_context()
            if not self.active(target_session):
                if is_current:
                    self.discard_dialogue()
                return
            if isinstance(messages, list):
                for event_name, fields in extract_turn_tool_observations(messages):
                    self.invoke(event_name, session_id=target_session, **fields)
                target_dialogue = self.selected_dialogue(messages)
            else:
                fallback = []
                if isinstance(user_content, str) and user_content.strip():
                    fallback.append({'role': 'user', 'content': user_content})
                if isinstance(assistant_content, str) and assistant_content.strip():
                    fallback.append({'role': 'assistant', 'content': assistant_content})
                target_dialogue = self.selected_dialogue(fallback)
            digest = dialogue_digest(target_dialogue)
            if self._captured_digests.get(target_session) == digest:
                # Already captured (e.g. on_session_end ran before shutdown drained sync_turn).
                if is_current:
                    self.last_dialogue = target_dialogue
                    self.capture_pending = False
                    self.pending_dialogue = None
                return
            result = self.invoke('SessionEnd', session_id=target_session, messages=target_dialogue)
            if result is not None:
                self._record_captured(target_session, digest)
            if is_current:
                self.last_dialogue = target_dialogue
            self.capture_result(result, messages=target_dialogue, session_id=target_session)

    def on_pre_compress(self, messages: list[dict[str, Any]]) -> str:
        with self.lock:
            if self._closed:
                return ''
            self.load_context()
            if not self.active():
                self.discard_dialogue()
                return ''
            self._turn_generation += 1
            self._turn_active = False
            self.last_dialogue = self.selected_dialogue(messages)
            result = self.invoke('PreCompact', messages=self.last_dialogue)
            self.capture_result(result)
            if result is not None:
                self._record_captured(self.session_id, dialogue_digest(self.last_dialogue))
            if self._supports_session_start():
                self.invoke('SessionStart', source='compact', prompt='')
                self._started_sessions.add(self.session_id)
            self.context = ''
            self._pending_recall_count = 0
            self.compaction_attempted = True
        return ''

    def _already_resolved_externally(self, candidate: list[dict[str, str]]) -> bool:
        """Check whether /cairn retry or /cairn discard already resolved this pending snapshot."""
        if self.home is None or not self.control_key:
            return False
        try:
            record = read_control(self.home, self.control_key)
        except (OSError, ValueError):
            return False
        if self.pending_dialogue is not None:
            if not record.get('pending'):
                return True
            if record.get('session_id') not in (None, '', self.session_id):
                return True
            if record.get('pending_digest') != dialogue_digest(self.pending_dialogue):
                return True
            return False
        return (
            record.get('pending') is False
            and record.get('session_id') in (None, '', self.session_id)
            and record.get('pending_digest') == dialogue_digest(candidate)
        )

    def on_session_end(self, messages: list[dict[str, Any]]) -> None:
        with self.lock:
            if self._closed:
                return
            self.load_context()
            if not self.active():
                self.discard_dialogue()
                return
            if self.session_id in self._pre_adopted_sessions and not self.last_dialogue:
                # A queued /new end callback for the previous session arrived after
                # prefetch already adopted the new session_id; never rebind old text.
                return
            snapshot = self.selected_dialogue(messages or [])
            if self.compaction_attempted:
                snapshot = self.last_dialogue
            if not self.capture_pending or not snapshot:
                return
            # When sync_turn has not run yet (e.g. one-shot CLI exiting before the
            # background sync worker runs), last_dialogue is still empty; capture
            # the non-empty snapshot so the last turn is never silently dropped.
            if self.last_dialogue and snapshot[:len(self.last_dialogue)] != self.last_dialogue:
                return
            digest = dialogue_digest(snapshot)
            if self._captured_digests.get(self.session_id) == digest:
                self.capture_pending = False
                self.pending_dialogue = None
                return
            if self._already_resolved_externally(snapshot):
                self.capture_pending = False
                self.pending_dialogue = None
                return
            self.last_dialogue = snapshot
            result = self.invoke('SessionEnd', messages=snapshot)
            self.capture_result(result, messages=snapshot)
            if result is not None:
                self._record_captured(self.session_id, digest)

    def on_session_switch(
        self,
        new_session_id: str,
        *,
        parent_session_id: str = '',
        reset: bool = False,
        rewound: bool = False,
        **kwargs: Any,
    ) -> None:
        with self.lock:
            self._remember_session_id(new_session_id)
            if new_session_id == self.session_id and new_session_id in self._pre_adopted_sessions:
                # Already adopted when prefetch raced ahead of a queued /new switch;
                # preserve the active turn's state rather than wiping it.
                self._pre_adopted_sessions.discard(new_session_id)
                return
            self._turn_generation += 1
            self._turn_active = False
            self._turn_prompt = ''
            previous_session_id = self.session_id
            self.session_id = new_session_id
            self._rekey_control(new_session_id)
            self.load_context()
            self.context = ''
            self._pending_recall_count = 0
            self._last_recall_status = None
            self._last_turn_number = None
            self._turn_session_id = ''
            if kwargs.get('reason') == 'compression':
                if not self.compaction_attempted:
                    self._started_sessions.discard(new_session_id)
                self.compaction_attempted = False
            elif reset or new_session_id != previous_session_id:
                self.last_dialogue = []
                self.pending_dialogue = None
                self.capture_pending = False
                self.compaction_attempted = False

    def shutdown(self) -> None:
        with self.lock:
            self._closed = True
            self.enabled = False
            self.discard_dialogue(disabled=False)
