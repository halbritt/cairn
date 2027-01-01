"""SDK-compliant Cairn MemoryProvider for Hermes Agent."""
from __future__ import annotations

import json
import logging
import os
from pathlib import Path
import re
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
    extract_prompt_text,
    extract_turn_tool_observations,
    infer_hermes_home,
    is_compaction_summary_message,
    is_memory_active,
    is_resume_prompt,
    neutralize_recall_fence_tags,
    run_engine,
    save_setup_config,
    selected_dialogue,
)

logger = logging.getLogger(__name__)
PACKAGE_DIR = Path(__file__).resolve().parent
_MAX_TURN_CONTEXTS = 64
_MEDIA_PREFIX_RE = re.compile(r'^(?:\[\d+\s+(?:images?|audio clips?)\]\s*)+', re.IGNORECASE)
_STEER_MARKER_LEAD = '[OUT-OF-BAND USER MESSAGE'


class _TurnContext:
    """Per-turn pinned routing context captured when a turn begins."""

    __slots__ = ('session_id', 'turn_number', 'prompt', 'cwd', 'binding', 'turn_capture', 'generation')

    def __init__(
        self,
        *,
        session_id: str,
        turn_number: int | None,
        prompt: str,
        cwd: str,
        binding: dict[str, Any] | None,
        turn_capture: bool,
        generation: int,
    ) -> None:
        self.session_id = session_id
        self.turn_number = turn_number
        self.prompt = prompt
        self.cwd = cwd
        self.binding = binding
        self.turn_capture = turn_capture
        self.generation = generation

    def routing_key(self) -> tuple[Any, ...]:
        binding_key = tuple(sorted(self.binding.items())) if isinstance(self.binding, dict) else None
        return (self.cwd, binding_key, self.turn_capture)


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
        self._recall_deferred = False
        self._turn_generation = 0
        self._turn_contexts: list[_TurnContext] = []
        self._last_session_context: dict[str, _TurnContext] = {}
        self._turn_count_offset: dict[str, int | None] = {}
        self._pending_turn_context: _TurnContext | None = None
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

    def _record_turn_context(self, ctx: _TurnContext) -> None:
        self._turn_contexts.append(ctx)
        if len(self._turn_contexts) > _MAX_TURN_CONTEXTS:
            del self._turn_contexts[:-_MAX_TURN_CONTEXTS]
        self._last_session_context.pop(ctx.session_id, None)
        self._last_session_context[ctx.session_id] = ctx
        while len(self._last_session_context) > 32:
            del self._last_session_context[next(iter(self._last_session_context))]

    def _drop_turn_context_generation(self, generation: int) -> None:
        dropped_sessions = {tc.session_id for tc in self._turn_contexts if tc.generation == generation}
        self._turn_contexts = [tc for tc in self._turn_contexts if tc.generation != generation]
        for sid in dropped_sessions:
            if self._last_session_context.get(sid) and self._last_session_context[sid].generation == generation:
                prev = next((tc for tc in reversed(self._turn_contexts) if tc.session_id == sid), None)
                if prev is not None:
                    self._last_session_context[sid] = prev
                else:
                    self._last_session_context.pop(sid, None)

    def _set_turn_offset(self, session_id: str, offset: int | None) -> None:
        self._turn_count_offset.pop(session_id, None)
        self._turn_count_offset[session_id] = offset
        while len(self._turn_count_offset) > 32:
            del self._turn_count_offset[next(iter(self._turn_count_offset))]

    @staticmethod
    def _user_message_count(messages: list[dict[str, Any]] | None) -> int | None:
        if not isinstance(messages, list):
            return None
        count = 0
        for msg in messages:
            if not isinstance(msg, dict) or msg.get('role') != 'user':
                continue
            if msg.get('display_kind') == 'steer':
                continue
            if extract_prompt_text(msg.get('content')).lstrip().startswith(_STEER_MARKER_LEAD):
                continue
            count += 1
        return count

    @staticmethod
    def _last_user_prompt(messages: list[dict[str, Any]] | None) -> str:
        if not isinstance(messages, list):
            return ''
        for msg in reversed(messages):
            if not isinstance(msg, dict) or msg.get('role') != 'user':
                continue
            if is_compaction_summary_message(msg) or msg.get('display_kind') == 'steer':
                continue
            text = extract_prompt_text(msg.get('content'))
            if text.strip() and not text.lstrip().startswith(_STEER_MARKER_LEAD):
                return text
        return ''

    @staticmethod
    def _prompt_matches(pinned_prompt: str, user_content: str, last_user: str) -> bool:
        candidates: list[str] = []
        if isinstance(user_content, str) and user_content:
            candidates.append(user_content)
            stripped_media = _MEDIA_PREFIX_RE.sub('', user_content)
            if stripped_media and stripped_media not in candidates:
                candidates.append(stripped_media)
        if last_user and last_user not in candidates:
            candidates.append(last_user)
        if not candidates:
            return False
        if pinned_prompt in candidates:
            return True
        pinned_stripped = pinned_prompt.strip()
        return bool(pinned_stripped) and any(c.strip() == pinned_stripped for c in candidates)

    def _live_turn_context(self, session_id: str, prompt: str = '') -> _TurnContext:
        return _TurnContext(
            session_id=session_id,
            turn_number=None,
            prompt=prompt,
            cwd=self.cwd(session_id),
            binding=dict(self.binding) if isinstance(self.binding, dict) else None,
            turn_capture=bool(self.turn_capture),
            generation=self._turn_generation,
        )

    def _consume_turn_context(self, match_idx: int, session_id: str, *, prune_earlier: bool) -> None:
        if prune_earlier:
            self._turn_contexts = [
                tc for idx, tc in enumerate(self._turn_contexts)
                if idx > match_idx or (idx < match_idx and tc.session_id != session_id)
            ]
        else:
            del self._turn_contexts[match_idx]

    def _resolve_turn_context(
        self,
        session_id: str,
        user_content: str,
        messages: list[dict[str, Any]] | None,
        *,
        consume: bool = True,
        prefer_pending: bool = False,
    ) -> tuple[_TurnContext | None, bool]:
        """Resolve the pinned context for this turn.

        Returns ``(context, ambiguous)``. When multiple candidates remain with
        differing ``(cwd, binding, turn_capture)`` and neither turn position nor
        prompt text identifies the turn, returns ``(None, True)`` so the caller
        fails closed instead of saving into the wrong project.
        """
        candidates = [(idx, tc) for idx, tc in enumerate(self._turn_contexts) if tc.session_id == session_id]
        if not candidates:
            if (
                prefer_pending
                and self._pending_turn_context is not None
                and self._pending_turn_context.session_id == session_id
            ):
                return self._pending_turn_context, False
            if session_id != self.session_id and session_id in self._last_session_context:
                return self._last_session_context[session_id], False
            return self._live_turn_context(session_id, user_content if isinstance(user_content, str) else ''), False

        user_count = self._user_message_count(messages)
        offset = self._turn_count_offset.get(session_id, 0)
        last_user = self._last_user_prompt(messages)
        turn_matches: list[tuple[int, _TurnContext]] = []

        # 1. Primary signal: turn_number matched against transcript user-turn position,
        # with prompt text as a sanity check (handles merged/dropped interrupted turns
        # without breaking rewritten/image/skill prompts, and fails closed when a later
        # candidate with a different routing_key also matches the prompt).
        if user_count is not None and offset is not None:
            expected_turn = user_count + offset
            turn_matches = [(idx, tc) for idx, tc in candidates if tc.turn_number == expected_turn]
            if len(turn_matches) == 1:
                idx, matched = turn_matches[0]
                pos = next(k for k, (i, _) in enumerate(candidates) if i == idx)
                merged_target = None
                if last_user and last_user != matched.prompt:
                    combined = matched.prompt
                    for cand_idx, cand in candidates[pos + 1:]:
                        if not cand.prompt:
                            break
                        combined = (combined + '\n\n' + cand.prompt) if combined else cand.prompt
                        if last_user == combined or last_user.strip() == combined.strip():
                            merged_target = (cand_idx, cand)
                            break
                if merged_target is not None:
                    idx, matched = merged_target
                elif self._prompt_matches(matched.prompt, user_content, last_user):
                    later_conflict = [
                        (i, c) for i, c in candidates[pos + 1:]
                        if c.routing_key() != matched.routing_key()
                        and self._prompt_matches(c.prompt, user_content, last_user)
                    ]
                    if later_conflict:
                        return None, True
                else:
                    later_exact = [
                        (i, c) for i, c in candidates[pos + 1:]
                        if self._prompt_matches(c.prompt, user_content, last_user)
                    ]
                    if len(later_exact) == 1:
                        idx, matched = later_exact[0]
                    elif len(later_exact) > 1 and len({c.routing_key() for _, c in later_exact}) > 1:
                        return None, True
                if consume:
                    self._consume_turn_context(idx, session_id, prune_earlier=True)
                if matched.turn_number is not None:
                    self._set_turn_offset(session_id, matched.turn_number - user_count)
                return matched, False

        # 2. Secondary signal: prompt text check when turn position is unavailable or non-unique.
        pool = turn_matches if turn_matches else candidates
        prompt_matches = [
            (idx, tc) for idx, tc in pool
            if self._prompt_matches(tc.prompt, user_content, last_user)
        ]
        if len(prompt_matches) == 1:
            idx, matched = prompt_matches[0]
            if consume:
                self._consume_turn_context(idx, session_id, prune_earlier=True)
            if user_count is not None and matched.turn_number is not None:
                self._set_turn_offset(session_id, matched.turn_number - user_count)
            return matched, False
        if prompt_matches and len({tc.routing_key() for _, tc in prompt_matches}) == 1:
            idx, matched = prompt_matches[0]
            if consume:
                self._consume_turn_context(idx, session_id, prune_earlier=False)
            return matched, False

        # 3. Rule 1: if all remaining candidates share identical routing context, any is safe.
        if len({tc.routing_key() for _, tc in pool}) == 1:
            idx, matched = pool[0]
            if consume:
                self._consume_turn_context(idx, session_id, prune_earlier=len(pool) == 1)
            if len(pool) == 1 and user_count is not None and matched.turn_number is not None:
                self._set_turn_offset(session_id, matched.turn_number - user_count)
            return matched, False

        # 4. Rule 2: candidates disagree on project/folder/turn_capture -> fail closed.
        return None, True

    def _record_ambiguous_turn(self, event: str) -> None:
        warning = (
            f'Cairn {event} skipped: could not determine which project or directory '
            'this turn belonged to after a concurrent change; use explicit memory tools.'
        )
        logger.warning(warning)
        self.update_control(last_capture=dict(outcome='ambiguous_turn', at=time.time()))
        if callable(self.warning_callback):
            try:
                self.warning_callback(warning)
            except Exception:
                pass

    def _is_pinned_active(self, pinned: _TurnContext) -> bool:
        if not is_memory_active(pinned.cwd, pinned.binding, enabled=self.enabled and not self._closed):
            return False
        latest = self._recorded_cwds.get(pinned.session_id)
        if latest and not is_memory_active(latest, pinned.binding, enabled=self.enabled and not self._closed):
            return False
        return True

    def _latest_recorded_cwd_opted_out(self) -> bool:
        """True on shared conversation records (CLI or gateway key) when the newest recorded folder is opted out."""
        if self.platform != 'cli' and not self.gateway_session_key:
            return False
        if not self._recorded_cwds:
            return False
        latest = next(reversed(self._recorded_cwds.values()))
        return bool(latest) and not is_memory_active(latest, self.binding, enabled=self.enabled and not self._closed)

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
                    if 'pending_binding' in old_record:
                        new_record['pending_binding'] = old_record['pending_binding']
                    if 'pending_turn_capture' in old_record:
                        new_record['pending_turn_capture'] = old_record['pending_turn_capture']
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
        pinned: _TurnContext | None = None,
        is_latest_turn: bool | None = None,
    ) -> None:
        target_session = session_id if session_id is not None else (pinned.session_id if pinned is not None else self.session_id)
        is_current = target_session == self.session_id
        latest_turn = is_current if is_latest_turn is None else bool(is_latest_turn)
        attempted = self.last_dialogue if messages is None else messages
        failed = result is None
        if latest_turn:
            self.capture_pending = failed
            self.pending_dialogue = list(attempted) if failed else None
            self._pending_turn_context = pinned if failed else None
            digest_source = self.pending_dialogue if self.pending_dialogue is not None else self.last_dialogue
        else:
            digest_source = attempted
        digest = dialogue_digest(digest_source)
        target_cwd = pinned.cwd if pinned is not None else self.cwd(target_session)
        target_binding = pinned.binding if pinned is not None else (dict(self.binding) if isinstance(self.binding, dict) else None)
        target_turn_capture = pinned.turn_capture if pinned is not None else bool(self.turn_capture)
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
                        pending_binding=target_binding,
                        pending_turn_capture=target_turn_capture,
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
                        record.pop('pending_binding', None)
                        record.pop('pending_turn_capture', None)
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
        self._pending_turn_context = None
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
        pinned: _TurnContext | None = None,
        fields: dict[str, Any],
    ) -> tuple[list[str], dict[str, Any], int | float] | None:
        self.load_context()
        target_session = pinned.session_id if pinned is not None else (session_id if session_id is not None else self.session_id)
        if pinned is not None:
            if not self._is_pinned_active(pinned):
                return None
            target_cwd = pinned.cwd
            target_binding = pinned.binding
        else:
            if not self.active(target_session):
                return None
            target_cwd = self.cwd(target_session)
            target_binding = self.binding
        if isinstance(self.config, dict) and self.config.get('id') and event not in self.config.get('commands', {}):
            return None
        payload: dict[str, Any] = dict(hook_event_name=event, session_id=target_session, cwd=target_cwd)
        payload.update(fields)
        if target_binding:
            payload.update(target_binding)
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
        pinned: _TurnContext | None = None,
        **fields: Any,
    ) -> dict[str, Any] | None:
        started = time.monotonic()
        try:
            if hold_lock:
                with self.lock:
                    prepared = self._prepare_engine_call(
                        event, session_id=session_id, timeout_cap=timeout_cap, pinned=pinned, fields=fields
                    )
                    if prepared is None:
                        return None
                    return self._execute_engine_call(event, *prepared, started)
            with self.lock:
                prepared = self._prepare_engine_call(
                    event, session_id=session_id, timeout_cap=timeout_cap, pinned=pinned, fields=fields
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
            prompt = message if isinstance(message, str) else ''
            if (
                turn_number is not None
                and turn_number == self._last_turn_number
                and self._turn_session_id == self.session_id
                and prompt == self._turn_prompt
                and self._turn_active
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
            self._recall_deferred = False
            self.compaction_attempted = False
            if kwargs.get('cwd'):
                self._cwd = str(kwargs['cwd'])
            self.load_context()
            if not self.active():
                self.discard_dialogue()
                return
            self._turn_prompt = prompt
            self._turn_active = True
            self.capture_pending = True
            pinned = _TurnContext(
                session_id=my_session_id,
                turn_number=turn_number,
                prompt=prompt,
                cwd=self.cwd(my_session_id),
                binding=dict(self.binding) if isinstance(self.binding, dict) else None,
                turn_capture=bool(self.turn_capture),
                generation=my_gen,
            )
            self._record_turn_context(pinned)
            # In a /new race on shared records (CLI or gateway key), cairn-controls may have
            # already recorded an opted-out folder for the new session before on_session_switch
            # runs. Defer recall to prefetch(), which receives the real session_id.
            if self._latest_recorded_cwd_opted_out():
                self._recall_deferred = True
                return
            if my_session_id not in self._started_sessions:
                if self._supports_session_start():
                    self.invoke('SessionStart', session_id=my_session_id, pinned=pinned, source='startup', prompt='')
                self._started_sessions.add(my_session_id)
            # Hermes skips prefetch() for trivial prompts (including bare "continue").
            # Skip UserPromptSubmit here so cairn-controls can handle bare "continue"
            # without recalling twice, and so unused recall is never cached.
            if is_trivial_prompt(prompt):
                return
            source = 'resume' if is_resume_prompt(prompt) else ''

        # Run recall outside self.lock so a late recall cannot block or leak into a newer turn.
        result = self.invoke('UserPromptSubmit', session_id=my_session_id, hold_lock=False,
                             pinned=pinned, prompt=prompt, source=source)
        context, count = self._extract_recall(result)
        with self.lock:
            if self._closed or self._turn_generation != my_gen or self.session_id != my_session_id:
                return
            if context:
                self.context = context
                self._pending_recall_count = count

    def prefetch(self, query: str, *, session_id: str = '') -> str:
        deadline = time.monotonic() + PREFETCH_RERUN_TIMEOUT
        rerun_session = ''
        rerun_prompt = ''
        rerun_gen = 0
        rerun_pinned: _TurnContext | None = None
        with self.lock:
            self._last_recall_status = None
            if self._closed:
                self.context = ''
                self._pending_recall_count = 0
                self._turn_active = False
                self._recall_deferred = False
                return ''
            if session_id and session_id != self.session_id:
                # Never return another session's cached recall. When on_turn_start ran
                # before a queued /new on_session_switch, adopt the new session_id,
                # align control_key for non-gateway surfaces, and rerun recall inside
                # Hermes's 8 s prefetch limit.
                if not self._turn_active:
                    return ''
                racing_gen = self._turn_generation
                self._drop_turn_context_generation(racing_gen)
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
                self._recall_deferred = False
                self.last_dialogue = []
                self.pending_dialogue = None
                self._pending_turn_context = None
                self.compaction_attempted = False
                if not self.active(session_id):
                    self.discard_dialogue()
                    return ''
                self.capture_pending = True
                rerun_session = session_id
                rerun_prompt = query if isinstance(query, str) and query else self._turn_prompt
                rerun_pinned = _TurnContext(
                    session_id=session_id,
                    turn_number=self._last_turn_number,
                    prompt=rerun_prompt,
                    cwd=self.cwd(session_id),
                    binding=dict(self.binding) if isinstance(self.binding, dict) else None,
                    turn_capture=bool(self.turn_capture),
                    generation=rerun_gen,
                )
                self._record_turn_context(rerun_pinned)
            else:
                self.load_context()
                effective_session = session_id or self.session_id
                if not self.active(effective_session):
                    self.context = ''
                    self._pending_recall_count = 0
                    self._turn_active = False
                    self._recall_deferred = False
                    return ''
                if self._recall_deferred:
                    self._recall_deferred = False
                    self._turn_active = False
                    rerun_session = effective_session
                    rerun_prompt = query if isinstance(query, str) and query else self._turn_prompt
                    rerun_gen = self._turn_generation
                    rerun_pinned = next(
                        (tc for tc in reversed(self._turn_contexts)
                         if tc.session_id == effective_session and tc.generation == rerun_gen),
                        None,
                    )
                else:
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
            needs_start = rerun_session not in self._started_sessions and self._supports_session_start()
        if needs_start:
            rem = deadline - time.monotonic()
            if rem >= 1.0:
                self.invoke('SessionStart', session_id=rerun_session, hold_lock=False,
                            timeout_cap=rem, pinned=rerun_pinned, source='startup', prompt='')
                with self.lock:
                    self._started_sessions.add(rerun_session)
        rem = deadline - time.monotonic()
        if rem < 0.5:
            return ''
        source = 'resume' if is_resume_prompt(rerun_prompt) else ''
        result = self.invoke('UserPromptSubmit', session_id=rerun_session, hold_lock=False,
                             timeout_cap=rem, pinned=rerun_pinned, prompt=rerun_prompt, source=source)
        context, count = self._extract_recall(result)
        with self.lock:
            if self._closed or self._turn_generation != rerun_gen or self.session_id != rerun_session:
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
            pinned, ambiguous = self._resolve_turn_context(target_session, user_content, messages, consume=True)
            if ambiguous or pinned is None:
                self._record_ambiguous_turn('SessionEnd')
                return
            is_latest_turn = is_current and pinned.generation == self._turn_generation
            if not self._is_pinned_active(pinned):
                if is_latest_turn:
                    self.discard_dialogue()
                return
            if isinstance(messages, list):
                for event_name, fields in extract_turn_tool_observations(messages):
                    self.invoke(event_name, session_id=target_session, pinned=pinned, **fields)
                target_dialogue = selected_dialogue(messages, turn_capture=pinned.turn_capture)
            else:
                fallback = []
                if isinstance(user_content, str) and user_content.strip():
                    fallback.append({'role': 'user', 'content': user_content})
                if isinstance(assistant_content, str) and assistant_content.strip():
                    fallback.append({'role': 'assistant', 'content': assistant_content})
                target_dialogue = selected_dialogue(fallback, turn_capture=pinned.turn_capture)
            digest = dialogue_digest(target_dialogue)
            if self._captured_digests.get(target_session) == digest:
                # Already captured (e.g. on_session_end ran before shutdown drained sync_turn).
                if is_latest_turn:
                    self.last_dialogue = target_dialogue
                    self.capture_pending = False
                    self.pending_dialogue = None
                    self._pending_turn_context = None
                return
            result = self.invoke('SessionEnd', session_id=target_session, pinned=pinned, messages=target_dialogue)
            if result is not None:
                self._record_captured(target_session, digest)
            if is_latest_turn:
                self.last_dialogue = target_dialogue
            self.capture_result(
                result,
                messages=target_dialogue,
                session_id=target_session,
                pinned=pinned,
                is_latest_turn=is_latest_turn,
            )

    def on_pre_compress(self, messages: list[dict[str, Any]]) -> str:
        with self.lock:
            if self._closed:
                return ''
            self.load_context()
            pinned, ambiguous = self._resolve_turn_context(
                self.session_id, '', messages, consume=False, prefer_pending=True
            )
            self._set_turn_offset(self.session_id, None)
            if ambiguous or pinned is None:
                self._record_ambiguous_turn('PreCompact')
                return ''
            if not self._is_pinned_active(pinned):
                self.discard_dialogue()
                return ''
            self._turn_generation += 1
            self._turn_active = False
            self._recall_deferred = False
            self.last_dialogue = selected_dialogue(messages, turn_capture=pinned.turn_capture)
            result = self.invoke('PreCompact', pinned=pinned, messages=self.last_dialogue)
            self.capture_result(result, pinned=pinned, is_latest_turn=True)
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
            if self.session_id in self._pre_adopted_sessions and not self.last_dialogue:
                # A queued /new end callback for the previous session arrived after
                # prefetch already adopted the new session_id; never rebind old text.
                return
            if not self.capture_pending:
                return
            pinned, ambiguous = self._resolve_turn_context(
                self.session_id, '', messages, consume=True, prefer_pending=True
            )
            if ambiguous or pinned is None:
                self._record_ambiguous_turn('SessionEnd')
                return
            if not self._is_pinned_active(pinned):
                self.discard_dialogue()
                return
            snapshot = selected_dialogue(messages or [], turn_capture=pinned.turn_capture)
            if self.compaction_attempted:
                snapshot = self.last_dialogue
            if not snapshot:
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
                self._pending_turn_context = None
                return
            if self._already_resolved_externally(snapshot):
                self.capture_pending = False
                self.pending_dialogue = None
                self._pending_turn_context = None
                return
            self.last_dialogue = snapshot
            result = self.invoke('SessionEnd', pinned=pinned, messages=snapshot)
            self.capture_result(result, messages=snapshot, pinned=pinned, is_latest_turn=True)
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
            self._recall_deferred = False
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
                self._set_turn_offset(new_session_id, None)
                self.compaction_attempted = False
            elif rewound:
                self._set_turn_offset(new_session_id, None)
                self._pending_turn_context = None
                self.compaction_attempted = False
            elif reset or new_session_id != previous_session_id:
                self.last_dialogue = []
                self.pending_dialogue = None
                self._pending_turn_context = None
                self.capture_pending = False
                self.compaction_attempted = False
                if reset:
                    self._set_turn_offset(new_session_id, 0)

    def shutdown(self) -> None:
        with self.lock:
            self._closed = True
            self.enabled = False
            self.discard_dialogue(disabled=False)
