"""Profile-level Cairn controls and bare-continue resume recall."""
from __future__ import annotations

import json
import logging
import os
from pathlib import Path
import shlex
import sqlite3
import subprocess
import time
from typing import Any

from hermes_sdk import CommandContext, HookContext, Plugin, turn
from hermes_sdk.hooks import AddContext, TurnInput
from hermes_sdk.memory import is_trivial_prompt

from .controls import (
    change_control,
    conversation_key,
    describe_status,
    dialogue_digest,
    read_control,
    set_context,
)
from .engine import (
    CONTEXT_BYTES,
    config_path,
    engine_command,
    extract_prompt_text,
    is_memory_active,
    is_resume_prompt,
    run_engine,
    selected_dialogue,
)

logger = logging.getLogger(__name__)
plugin = Plugin()


def _parse_yaml_mapping(text: str) -> dict[str, Any] | None:
    """Parse Hermes config.yaml (JSON, ruamel.yaml as shipped in Hermes, or PyYAML)."""
    try:
        loaded = json.loads(text)
    except ValueError:
        loaded = None
    if loaded is None:
        try:
            from ruamel.yaml import YAML

            loaded = YAML(typ='safe').load(text)
        except ImportError:
            try:
                import yaml

                loaded = yaml.safe_load(text)
            except ImportError:
                return None
        except Exception:
            return None
    return loaded if isinstance(loaded, dict) else None


def _cairn_provider_selected(home: Path) -> bool:
    """True unless config.yaml explicitly selects another memory provider or none.

    SDK gap: hermes_sdk services.backends.selected('memory') and
    services.has_provider('memory', 'cairn') do not yet support the memory family,
    so cairn-controls reads profile_home/config.yaml directly.
    """
    cfg_file = home / 'config.yaml'
    if not cfg_file.is_file():
        return True
    try:
        loaded = _parse_yaml_mapping(cfg_file.read_text(encoding='utf-8'))
    except OSError:
        return False
    if not isinstance(loaded, dict):
        return False
    memory = loaded.get('memory')
    if not isinstance(memory, dict):
        return False
    return memory.get('provider') == 'cairn'


def _load_lifecycle_config(home: Path) -> dict[str, Any] | None:
    path = config_path(home, home / 'plugins/cairn')
    if not path.is_file():
        return None
    loaded = json.loads(path.read_text(encoding='utf-8'))
    return loaded if isinstance(loaded, dict) else None


def _invoke_lifecycle(
    home: Path,
    key: str,
    config: dict[str, Any],
    event: str,
    *,
    session_id: str,
    cwd: str,
    binding: dict[str, Any] | None = None,
    **fields: Any,
) -> dict[str, Any] | None:
    if config.get('id') and event not in config.get('commands', {}):
        return None
    started = time.monotonic()
    try:
        payload: dict[str, Any] = dict(hook_event_name=event, session_id=session_id, cwd=cwd)
        payload.update(fields)
        if binding:
            payload.update(binding)
        command, timeout = engine_command(config, event)
        if config.get('id'):
            payload['hook_event_name'] = command[-1]
        process = run_engine(command, payload, timeout=timeout)
        if process.returncode:
            raise RuntimeError('memory operation failed; selected save or retrieval not confirmed')
        result = json.loads(process.stdout)
        if not isinstance(result, dict):
            raise ValueError('invalid engine response')
        field = 'last_recall' if event == 'UserPromptSubmit' else 'last_capture'
        status = result.get('cairn_status', {})
        updates: dict[str, Any] = {}
        if event in ('UserPromptSubmit', 'PreCompact', 'SessionEnd') and isinstance(status, dict) and field in status:
            updates[field] = dict(status[field], seconds=time.monotonic() - started)
        if isinstance(status, dict) and status.get('workstream'):
            updates['workstream'] = status['workstream']
        if updates:
            try:
                with change_control(home, key) as record:
                    record.update(updates)
            except (OSError, ValueError):
                logger.warning('Cairn status could not be stored; memory outcome is unavailable in /cairn status')
        return result
    except (OSError, subprocess.TimeoutExpired, ValueError, KeyError, RuntimeError):
        logger.warning('Cairn %s failed or timed out; use explicit memory tools or retry the checkpoint.', event)
        if event in ('UserPromptSubmit', 'PreCompact', 'SessionEnd'):
            field = 'last_recall' if event == 'UserPromptSubmit' else 'last_capture'
            try:
                with change_control(home, key) as record:
                    record[field] = dict(outcome='failed', seconds=time.monotonic() - started, at=time.time())
            except (OSError, ValueError):
                pass
        return None


def _read_session_history(home: Path, session_id: str) -> list[dict[str, Any]]:
    """Read active session rows for exact dialogue_digest verification.

    Private Hermes import (SDK gap; hermes_state is deprecated and scheduled for
    removal in Hermes v1.3.0): hermes_sdk.services.SessionReader.transcript()
    returns SessionMessage without tool_calls or raw content blocks, so exact
    dialogue_digest verification cannot exclude tool-calling assistant narration via SDK.
    """
    from hermes_state import SessionDB

    try:
        db = SessionDB(db_path=home, read_only=True)
    except Exception as exc:
        raise OSError('Cairn session history unavailable') from exc
    try:
        return db.get_messages(session_id, limit=64, latest=True)
    except Exception as exc:
        raise OSError('Cairn session history unavailable') from exc
    finally:
        db.close()


def retry(home: Path, key: str) -> str:
    record = read_control(home, key)
    if not record.get('pending'):
        return describe_status(record)
    session_id = record.get('session_id')
    if not isinstance(session_id, str) or not session_id:
        return 'Cairn retry unavailable: no session ID recorded for the pending capture.'
    config = _load_lifecycle_config(home)
    if config is None:
        return 'Cairn retry unavailable: lifecycle configuration not found.'
    history = _read_session_history(home, session_id)
    snapshot = selected_dialogue(history, turn_capture=bool(record.get('turn_capture', False)))
    if not snapshot or dialogue_digest(snapshot) != record.get('pending_digest'):
        return 'Cairn retry unavailable: the exact pending turn is no longer in active history. Use explicit memory tools.'
    cwd = record.get('cwd') or os.environ.get('TERMINAL_CWD') or os.getcwd()
    binding = record.get('binding')
    if not is_memory_active(cwd, binding):
        with change_control(home, key) as updated:
            updated.update(pending=False, last_capture=dict(outcome='disabled', at=time.time()))
        return describe_status(read_control(home, key))
    result = _invoke_lifecycle(
        home,
        key,
        config,
        'SessionEnd',
        session_id=session_id,
        cwd=cwd,
        binding=binding,
        messages=snapshot,
    )
    with change_control(home, key) as updated:
        updated.update(
            pending=result is None,
            session_id=session_id,
            cwd=cwd,
            platform=record.get('platform', 'cli'),
            pending_digest=dialogue_digest(snapshot),
        )
    return describe_status(read_control(home, key))


@plugin.command(
    'cairn',
    description='Cairn context, status and capture retry',
    args_hint='status | retry | discard | context [project-directory] [workstream]',
)
def command(ctx: CommandContext, arguments: str) -> str:
    home = ctx.services.profile_home
    surface = 'cli' if ctx.platform == 'cli' else 'gateway'
    key = conversation_key(surface, ctx.session_key or ctx.session_id)
    try:
        parts = shlex.split(arguments)
        if parts and parts[0] == 'context':
            return set_context(home, key, parts[1:])
        if not parts or parts == ['status']:
            return describe_status(read_control(home, key))
        if parts == ['retry']:
            return retry(home, key)
        if parts == ['discard']:
            with change_control(home, key) as record:
                record.update(pending=False, last_capture=dict(outcome='discarded'))
            return 'Pending Cairn retry discarded. Existing shared notes are unchanged.'
    except (OSError, ValueError, sqlite3.Error):
        return 'Cairn controls unavailable; inspect the local control record or use explicit memory tools.'
    return 'Use: /cairn status | retry | discard | context [<project-directory> [workstream] | clear]'


@plugin.on(turn.before_start)
def resume_recall(ctx: HookContext, event: TurnInput) -> AddContext | None:
    """Recall Cairn context for bare continue/resume prompts when Hermes skips prefetch."""
    prompt = extract_prompt_text(event.user_message)
    if not is_resume_prompt(prompt) or not is_trivial_prompt(prompt):
        return None
    platform = (event.platform or 'cli').strip() or 'cli'
    if event.parent_session_id or platform in ('cron', 'subagent', 'flush', 'auxiliary'):
        return None
    home = ctx.services.profile_home
    if not _cairn_provider_selected(home):
        return None
    try:
        config = _load_lifecycle_config(home)
    except (OSError, ValueError):
        return None
    if config is None:
        return None
    session_id = event.session_id or ''
    gateway_key = ''
    cwd = ''
    try:
        gateway_key = ctx.session.key or ''
    except RuntimeError:
        gateway_key = ''
    try:
        cwd = ctx.session.cwd or ''
    except RuntimeError:
        cwd = ''
    cwd = cwd or os.environ.get('TERMINAL_CWD') or os.getcwd()
    try:
        key = conversation_key('cli' if platform == 'cli' else 'gateway', gateway_key or session_id)
        record = read_control(home, key)
    except (OSError, ValueError):
        return None
    binding = record.get('binding')
    if not is_memory_active(cwd, binding):
        return None
    result = _invoke_lifecycle(
        home,
        key,
        config,
        'UserPromptSubmit',
        session_id=session_id,
        cwd=cwd,
        binding=binding,
        prompt=prompt,
        source='resume',
    )
    if not result:
        return None
    context = result.get('hookSpecificOutput', {}).get('additionalContext', '')
    if isinstance(context, str) and context and len(context.encode('utf-8')) <= CONTEXT_BYTES:
        return AddContext(context)
    return None
