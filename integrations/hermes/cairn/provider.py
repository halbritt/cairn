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
    config_path,
    engine_command,
    extract_turn_tool_observations,
    infer_hermes_home,
    is_memory_active,
    is_resume_prompt,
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
        self._turn_generation = 0
        self._last_captured_key: tuple[str, str] | None = None
        self.platform = 'cli'
        self.gateway_session_key = ''
        self.control_key = ''
        self._cwd = ''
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

    @staticmethod
    def config_path(home: str | Path) -> Path:
        return config_path(home, PACKAGE_DIR)

    def is_available(self) -> bool:
        home = self.home if self.home is not None else infer_hermes_home(PACKAGE_DIR)
        return self.config_path(home).is_file()

    def unavailable_reason(self) -> str:
        return (
            "Cairn lifecycle configuration not found; run 'hermes memory setup cairn' "
            "or 'cairn plugin install --harness hermes'."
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
                'description': 'Cairn collection name for this profile (e.g. /fluff).',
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

    def capture_result(self, result: dict[str, Any] | None, messages: list[dict[str, str]] | None = None) -> None:
        attempted = self.last_dialogue if messages is None else messages
        self.capture_pending = result is None
        self.pending_dialogue = list(attempted) if result is None else None
        digest_source = self.pending_dialogue if self.pending_dialogue is not None else self.last_dialogue
        self.update_control(
            pending=self.capture_pending,
            session_id=self.session_id,
            cwd=self.cwd(),
            platform=self.platform,
            pending_digest=dialogue_digest(digest_source),
        )

    def cwd(self) -> str:
        return self._cwd or os.environ.get('TERMINAL_CWD') or os.getcwd()

    def active(self) -> bool:
        return is_memory_active(self.cwd(), self.binding, enabled=self.enabled and not self._closed)

    def discard_dialogue(self, disabled: bool = True) -> None:
        self._turn_generation += 1
        self.context = ''
        self._pending_recall_count = 0
        self._last_recall_status = None
        self.last_dialogue = []
        self.pending_dialogue = None
        self.capture_pending = False
        self._last_captured_key = None
        if disabled:
            self.update_control(pending=False, last_capture=dict(outcome='disabled', at=time.time()))

    def engine_command(self, event: str) -> tuple[list[str], int]:
        return engine_command(self.config, event)

    def invoke(self, event: str, **fields: Any) -> dict[str, Any] | None:
        if not self.active():
            return None
        if isinstance(self.config, dict) and self.config.get('id') and event not in self.config.get('commands', {}):
            return None
        started = time.monotonic()
        try:
            payload: dict[str, Any] = dict(hook_event_name=event, session_id=self.session_id, cwd=self.cwd())
            payload.update(fields)
            if self.binding:
                payload.update(self.binding)
            command, timeout = self.engine_command(event)
            if isinstance(self.config, dict) and self.config.get('id'):
                payload['hook_event_name'] = command[-1]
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
        except (OSError, subprocess.TimeoutExpired, ValueError, KeyError, RuntimeError):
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

    def _run_recall(self, session_id: str, prompt: str, source: str) -> dict[str, Any] | None:
        """Run UserPromptSubmit without holding self.lock across the subprocess so a late
        recall never blocks a subsequent turn and can be discarded via _turn_generation."""
        with self.lock:
            if not self.active():
                return None
            if isinstance(self.config, dict) and self.config.get('id') and 'UserPromptSubmit' not in self.config.get('commands', {}):
                return None
            cwd = self.cwd()
            binding = dict(self.binding) if isinstance(self.binding, dict) else None
            config = self.config
        started = time.monotonic()
        try:
            payload: dict[str, Any] = dict(hook_event_name='UserPromptSubmit', session_id=session_id, cwd=cwd,
                                           prompt=prompt, source=source)
            if binding:
                payload.update(binding)
            command, timeout = engine_command(config, 'UserPromptSubmit')
            if isinstance(config, dict) and config.get('id'):
                payload['hook_event_name'] = command[-1]
            process = run_engine(command, payload, timeout=timeout)
            if process.returncode:
                raise RuntimeError('memory operation failed; selected save or retrieval not confirmed')
            result = json.loads(process.stdout)
            if not isinstance(result, dict):
                raise ValueError('invalid engine response')
            status = result.get('cairn_status', {})
            if isinstance(status, dict) and 'last_recall' in status:
                self.update_control(last_recall=dict(status['last_recall'], seconds=time.monotonic() - started))
            if isinstance(status, dict) and status.get('workstream'):
                self.update_control(workstream=status['workstream'])
            logger.info('Cairn UserPromptSubmit completed in %.3fs', time.monotonic() - started)
            self.show_warning(result)
            return result
        except (OSError, subprocess.TimeoutExpired, ValueError, KeyError, RuntimeError):
            warning = 'Cairn UserPromptSubmit failed or timed out; use explicit memory tools or retry the checkpoint.'
            logger.warning(warning)
            self.update_control(last_recall=dict(outcome='failed', seconds=time.monotonic() - started, at=time.time()))
            if callable(self.warning_callback):
                try:
                    self.warning_callback(warning)
                except Exception:
                    pass
            return None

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
            self.capture_pending = True
            if my_session_id not in self._started_sessions:
                if self._supports_session_start():
                    self.invoke('SessionStart', source='startup', prompt='')
                self._started_sessions.add(my_session_id)
            prompt = message if isinstance(message, str) else ''
            # Hermes skips prefetch() for trivial prompts (including bare "continue").
            # Skip UserPromptSubmit here so cairn-controls can handle bare "continue"
            # without recalling twice, and so unused recall is never cached.
            if is_trivial_prompt(prompt):
                return
            source = 'resume' if is_resume_prompt(prompt) else ''
            use_invoke_override = type(self).invoke is not CairnProvider.invoke or 'invoke' in self.__dict__

        # Run recall without holding self.lock when using the default invoke path so a
        # late recall cannot block or leak into a newer turn.
        if use_invoke_override:
            result = self.invoke('UserPromptSubmit', prompt=prompt, source=source) or {}
        else:
            result = self._run_recall(my_session_id, prompt, source) or {}

        with self.lock:
            if self._closed or self._turn_generation != my_gen or self.session_id != my_session_id:
                return
            context = result.get('hookSpecificOutput', {}).get('additionalContext', '')
            if isinstance(context, str) and context and len(context.encode('utf-8')) <= CONTEXT_BYTES:
                self.context = context
                records = result.get('cairn_status', {}).get('last_recall', {}).get('records')
                self._pending_recall_count = len(records) if isinstance(records, list) else 0

    def prefetch(self, query: str, *, session_id: str = '') -> str:
        with self.lock:
            self._last_recall_status = None
            if self._closed or not self.active():
                self.context = ''
                self._pending_recall_count = 0
                return ''
            if session_id and session_id != self.session_id:
                return ''
            context = self.context
            count = self._pending_recall_count
            self.context = ''
            self._pending_recall_count = 0
            if not context or len(context.encode('utf-8')) > CONTEXT_BYTES:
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
            if session_id and session_id != self.session_id:
                if session_id not in self.session_ids:
                    return
                self.session_id = session_id
            self.load_context()
            if not self.active():
                self.discard_dialogue()
                return
            if isinstance(messages, list):
                for event_name, fields in extract_turn_tool_observations(messages):
                    self.invoke(event_name, **fields)
                target_dialogue = self.selected_dialogue(messages)
            else:
                fallback = []
                if isinstance(user_content, str) and user_content.strip():
                    fallback.append({'role': 'user', 'content': user_content})
                if isinstance(assistant_content, str) and assistant_content.strip():
                    fallback.append({'role': 'assistant', 'content': assistant_content})
                target_dialogue = self.selected_dialogue(fallback)
            self.last_dialogue = target_dialogue
            capture_key = (self.session_id, dialogue_digest(target_dialogue))
            if self._last_captured_key == capture_key:
                # Already captured (e.g. on_session_end ran before shutdown drained sync_turn).
                self.capture_pending = False
                self.pending_dialogue = None
                return
            result = self.invoke('SessionEnd', messages=target_dialogue)
            self.capture_result(result, messages=target_dialogue)
            if result is not None:
                self._last_captured_key = capture_key

    def on_pre_compress(self, messages: list[dict[str, Any]]) -> str:
        with self.lock:
            if self._closed:
                return ''
            self.load_context()
            if not self.active():
                self.discard_dialogue()
                return ''
            self._turn_generation += 1
            self.last_dialogue = self.selected_dialogue(messages)
            result = self.invoke('PreCompact', messages=self.last_dialogue)
            self.capture_result(result)
            if result is not None:
                self._last_captured_key = (self.session_id, dialogue_digest(self.last_dialogue))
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
            if record.get('pending_digest') != dialogue_digest(self.pending_dialogue):
                return True
            return False
        # No recorded failed capture on this instance yet; skip only if the control record
        # explicitly marks this exact dialogue snapshot as already resolved (not pending).
        return record.get('pending') is False and record.get('pending_digest') == dialogue_digest(candidate)

    def on_session_end(self, messages: list[dict[str, Any]]) -> None:
        with self.lock:
            if self._closed:
                return
            self.load_context()
            if not self.active():
                self.discard_dialogue()
                return
            snapshot = self.selected_dialogue(messages or [])
            # /new's queued old-session callback may arrive after /resume or a
            # new owner turn. Completed turns already saved synchronously; only
            # capture/retry the current pending turn, never rebind old text to a new ID.
            if self.compaction_attempted:
                snapshot = self.last_dialogue
            if not self.capture_pending or not snapshot:
                return
            # When sync_turn has not run yet (e.g. one-shot CLI exiting before the
            # background sync worker runs), last_dialogue is still empty; capture
            # the non-empty snapshot so the last turn is never silently dropped.
            if self.last_dialogue and snapshot[:len(self.last_dialogue)] != self.last_dialogue:
                return
            capture_key = (self.session_id, dialogue_digest(snapshot))
            if self._last_captured_key == capture_key:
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
                self._last_captured_key = capture_key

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
            self._turn_generation += 1
            self.session_ids = [s for s in self.session_ids if s != new_session_id][-31:] + [new_session_id]
            self.session_id = new_session_id
            self.context = ''
            self._pending_recall_count = 0
            self._last_recall_status = None
            self._last_turn_number = None
            self._turn_session_id = ''
            if reset:
                self.last_dialogue = []
                self.pending_dialogue = None
                self.capture_pending = False
                self.compaction_attempted = False
                self._last_captured_key = None
            elif kwargs.get('reason') == 'compression':
                if not self.compaction_attempted:
                    self._started_sessions.discard(new_session_id)
                self.compaction_attempted = False

    def shutdown(self) -> None:
        with self.lock:
            self._closed = True
            self.enabled = False
            self.discard_dialogue(disabled=False)
