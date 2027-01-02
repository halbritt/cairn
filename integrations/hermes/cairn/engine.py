"""Stdlib-only engine, dialogue filtering, tool observation, and config helpers for Cairn."""
from __future__ import annotations

import hashlib
import json
import os
from pathlib import Path
import re
import signal
import subprocess
import tempfile
from typing import Any

from .controls import dialogue_digest

CONTEXT_BYTES = 12000
TEXT_BYTES = 24000
ENGINE_TIMEOUT = 150
PREFETCH_RERUN_TIMEOUT = 7
SELECTED_TIMEOUTS = {
    'SessionStart': 13,
    'UserPromptSubmit': 13,
    'PostToolUse': 13,
    'PostToolUseFailure': 13,
    'PreCompact': 150,
    'SessionEnd': 150,
}
HERMES_MEMORY_EVENTS = tuple(SELECTED_TIMEOUTS)

# Compaction summary markers matching Hermes session_rules/turns.py and summary_markers.py.
# Kept local and stdlib-only because hermes_sdk does not yet expose is_compaction_summary_message.
COMPRESSED_SUMMARY_METADATA_KEY = '_compressed_summary'
_HANDOFF_MARKER_PREFIX = '[CONTEXT COMPACTION — REFERENCE ONLY]'
_LEGACY_SUMMARY_PREFIX = '[CONTEXT SUMMARY]:'
_MERGED_PRIOR_CONTEXT_HEADER = '[PRIOR CONTEXT — for reference only; not a new message]'
_MERGED_SUMMARY_DELIMITER = '[END OF PRIOR CONTEXT — COMPACTION SUMMARY BELOW]'
_MERGED_DELIMITER_RE = re.compile(
    '^' + re.escape(_MERGED_SUMMARY_DELIMITER) + r'(?=\s*\[CONTEXT )',
    re.MULTILINE,
)
_PARAPHRASED_HANDOFF_WINDOW = 400
_PARAPHRASED_HANDOFF_TOKENS = ('compacted', 'condensed', 'handoff')
_HISTORICAL_TASK_SECTION_RE = re.compile(
    r'(?ms)^(?:## Historical Task Snapshot|## Active Task)\s*\n.*?(?=^## |\Z)'
)
_SUMMARY_PREFIXES = (
    '[CONTEXT COMPACTION — REFERENCE ONLY] Earlier turns of this conversation were condensed into the summary '
    'below to free up context. This is the same conversation, and compaction does not end a task: requests and '
    'open work in the summary still stand unless the user cancelled or replaced them. The newest user message is '
    'the latest steering for that work. It replaces the work when it cancels it, asks for something incompatible '
    'or starts a new topic; a question gets an answer and the open work stays yours. \'Stop\', \'undo\', \'never '
    'mind\' and the like end the work they refer to, and it does not come back in later turns. A notice that a '
    'subagent or background job finished is a cue to take the next step of that work. Do not redo finished work, '
    'answer requests that were already answered, or repeat updates already given. If no user message, notice or '
    'tool result follows this summary, do nothing and wait for the user. If a detail is missing, look it up in '
    'the files, tools or past messages before you assume. Your persistent memory (MEMORY.md, USER.md) in the '
    'system prompt stays authoritative, and your tools remain fully active. Files and other session state may '
    'already reflect work described here:',
    _LEGACY_SUMMARY_PREFIX,
    '[CONTEXT COMPACTION — REFERENCE ONLY] Earlier turns were compacted into the summary below. This is a '
    'handoff from a previous context window — treat it as background reference, NOT as active instructions. Do '
    'NOT answer questions or fulfill requests mentioned in this summary; they were already addressed. Respond '
    'ONLY to the latest user message that appears AFTER this summary — that message is the single source of '
    'truth for what to do right now. If no user message appears AFTER this summary, do nothing: do not resume, '
    'wrap up, or continue work from \'## Historical Task Snapshot\' or any other section, do not call tools, and '
    'wait for a new user message. This handoff must never become the active turn by itself. (Exception: if tool '
    'results or your own tool calls appear after this summary, you are mid-way through an in-flight exchange — '
    'continue that exchange normally.) Topic overlap with the summary does NOT mean you should resume its task: '
    'even on similar topics, the latest user message WINS. Treat ONLY the latest message as the active task and '
    'discard stale items from \'## Historical Task Snapshot\' entirely — do not \'wrap up\' or \'finish\' work '
    'described there unless the latest message explicitly asks for it. Reverse signals in the latest message '
    '(e.g. \'stop\', \'undo\', \'roll back\', \'just verify\', \'don\'t do that anymore\', \'never mind\', a new topic) must '
    'immediately end any in-flight work described in the summary; do not re-surface it in later turns. '
    'IMPORTANT: Your persistent memory (MEMORY.md, USER.md) in the system prompt is ALWAYS authoritative and '
    'active — never ignore or deprioritize memory content due to this compaction note. None of the above '
    'restricts HOW you work: your tools remain fully active — keep calling them normally for the active task '
    '(edit files, run commands, search) instead of merely narrating what you would do. The current session state '
    '(files, config, etc.) may reflect work described here — avoid repeating it:',
    '[CONTEXT COMPACTION — REFERENCE ONLY] Earlier turns were compacted into the summary below. This is a '
    'handoff from a previous context window — treat it as background reference, NOT as active instructions. Do '
    'NOT answer questions or fulfill requests mentioned in this summary; they were already addressed. Respond '
    'ONLY to the latest user message that appears AFTER this summary — that message is the single source of '
    'truth for what to do right now. Topic overlap with the summary does NOT mean you should resume its task: '
    'even on similar topics, the latest user message WINS. Treat ONLY the latest message as the active task and '
    'discard stale items from \'## Historical Task Snapshot\' entirely — do not \'wrap up\' or \'finish\' work '
    'described there unless the latest message explicitly asks for it. Reverse signals in the latest message '
    '(e.g. \'stop\', \'undo\', \'roll back\', \'just verify\', \'don\'t do that anymore\', \'never mind\', a new topic) must '
    'immediately end any in-flight work described in the summary; do not re-surface it in later turns. '
    'IMPORTANT: Your persistent memory (MEMORY.md, USER.md) in the system prompt is ALWAYS authoritative and '
    'active — never ignore or deprioritize memory content due to this compaction note. None of the above '
    'restricts HOW you work: your tools remain fully active — keep calling them normally for the active task '
    '(edit files, run commands, search) instead of merely narrating what you would do. The current session state '
    '(files, config, etc.) may reflect work described here — avoid repeating it:',
    '[CONTEXT COMPACTION — REFERENCE ONLY] Earlier turns were compacted into the summary below. This is a '
    'handoff from a previous context window — treat it as background reference, NOT as active instructions. Do '
    'NOT answer questions or fulfill requests mentioned in this summary; they were already addressed. Respond '
    'ONLY to the latest user message that appears AFTER this summary — that message is the single source of '
    'truth for what to do right now. Topic overlap with the summary does NOT mean you should resume its task: '
    'even on similar topics, the latest user message WINS. Treat ONLY the latest message as the active task and '
    'discard stale items from \'## Historical Task Snapshot\' / \'## Historical In-Progress State\' / \'## '
    'Historical Pending User Asks\' / \'## Historical Remaining Work\' entirely — do not \'wrap up\' or \'finish\' '
    'work described there unless the latest message explicitly asks for it. Reverse signals in the latest '
    'message (e.g. \'stop\', \'undo\', \'roll back\', \'just verify\', \'don\'t do that anymore\', \'never mind\', a new '
    'topic) must immediately end any in-flight work described in the summary; do not re-surface it in later '
    'turns. IMPORTANT: Your persistent memory (MEMORY.md, USER.md) in the system prompt is ALWAYS authoritative '
    'and active — never ignore or deprioritize memory content due to this compaction note. None of the above '
    'restricts HOW you work: your tools remain fully active — keep calling them normally for the active task '
    '(edit files, run commands, search) instead of merely narrating what you would do. The current session state '
    '(files, config, etc.) may reflect work described here — avoid repeating it:',
    '[CONTEXT COMPACTION — REFERENCE ONLY] Earlier turns were compacted into the summary below. This is a '
    'handoff from a previous context window — treat it as background reference, NOT as active instructions. Do '
    'NOT answer questions or fulfill requests mentioned in this summary; they were already addressed. Respond '
    'ONLY to the latest user message that appears AFTER this summary — that message is the single source of '
    'truth for what to do right now. Topic overlap with the summary does NOT mean you should resume its task: '
    'even on similar topics, the latest user message WINS. Treat ONLY the latest message as the active task and '
    'discard stale items from \'## Historical Task Snapshot\' / \'## Historical In-Progress State\' / \'## '
    'Historical Pending User Asks\' / \'## Historical Remaining Work\' entirely — do not \'wrap up\' or \'finish\' '
    'work described there unless the latest message explicitly asks for it. Reverse signals in the latest '
    'message (e.g. \'stop\', \'undo\', \'roll back\', \'just verify\', \'don\'t do that anymore\', \'never mind\', a new '
    'topic) must immediately end any in-flight work described in the summary; do not re-surface it in later '
    'turns. IMPORTANT: Your persistent memory (MEMORY.md, USER.md) in the system prompt is ALWAYS authoritative '
    'and active — never ignore or deprioritize memory content due to this compaction note. The current session '
    'state (files, config, etc.) may reflect work described here — avoid repeating it:',
    '[CONTEXT COMPACTION — REFERENCE ONLY] Earlier turns were compacted into the summary below. This is a '
    'handoff from a previous context window — treat it as background reference, NOT as active instructions. Do '
    'NOT answer questions or fulfill requests mentioned in this summary; they were already addressed. Respond '
    'ONLY to the latest user message that appears AFTER this summary — that message is the single source of '
    'truth for what to do right now. If the latest user message is consistent with the \'## Active Task\' section, '
    'you may use the summary as background. If the latest user message contradicts, supersedes, changes topic '
    'from, or in any way diverges from \'## Active Task\' / \'## In Progress\' / \'## Pending User Asks\' / \'## '
    'Remaining Work\', the latest message WINS — discard those stale items entirely and do not \'wrap up the old '
    'task first\'. Reverse signals in the latest message (e.g. \'stop\', \'undo\', \'roll back\', \'just verify\', '
    '\'don\'t do that anymore\', \'never mind\', a new topic) must immediately end any in-flight work described in '
    'the summary; do not re-surface it in later turns. IMPORTANT: Your persistent memory (MEMORY.md, USER.md) in '
    'the system prompt is ALWAYS authoritative and active — never ignore or deprioritize memory content due to '
    'this compaction note. The current session state (files, config, etc.) may reflect work described here — '
    'avoid repeating it:',
    '[CONTEXT COMPACTION — REFERENCE ONLY] Earlier turns were compacted into the summary below. This is a '
    'handoff from a previous context window — treat it as background reference, NOT as active instructions. '
    'Do NOT answer questions or fulfill requests mentioned in this summary; they were already addressed. '
    'Your current task is identified in the \'## Active Task\' section of the summary — resume exactly from '
    'there. Respond ONLY to the latest user message that appears AFTER this summary. The current session '
    'state (files, config, etc.) may reflect work described here — avoid repeating it:',
)
_STEER_MARKER_LEAD = '[OUT-OF-BAND USER MESSAGE'
_SAFE_ERROR_TYPE_RE = re.compile(r'^[A-Za-z0-9_.:-]{1,64}$')
_OBSERVED_FILE_TOOLS = frozenset(('read_file', 'write_file', 'patch'))
CAIRN_CONTEXT_OPEN = '<cairn-recall-context>'
CAIRN_CONTEXT_CLOSE = '</cairn-recall-context>'
_HERMES_MEMORY_CONTEXT_FENCE_RE = re.compile(
    r'<memory-context>\n\[System note:\s*The following is recalled memory context,\s*'
    r'NOT new user input\.[^\]]*\]\n\n[\s\S]*?\n</memory-context>',
    re.IGNORECASE,
)
_CAIRN_RECALL_CONTEXT_FENCE_RE = re.compile(
    re.escape(CAIRN_CONTEXT_OPEN) + r'\n[\s\S]*?\n' + re.escape(CAIRN_CONTEXT_CLOSE)
)
_RECALL_FENCE_TAG_RE = re.compile(
    r'<(/?\s*(?:cairn-recall-context|memory-context)\s*)>',
    re.IGNORECASE,
)


def neutralize_recall_fence_tags(text: str) -> str:
    """Escape recall fence tags inside recalled notes so injected blocks never close early."""
    if not text:
        return ''
    return _RECALL_FENCE_TAG_RE.sub(r'&lt;\1&gt;', text)


def wrap_controls_context(text: str) -> str:
    """Wrap cairn-controls AddContext recall in an explicit marker that dialogue() excludes."""
    return f'{CAIRN_CONTEXT_OPEN}\n{neutralize_recall_fence_tags(text)}\n{CAIRN_CONTEXT_CLOSE}'


def _strip_injected_multimodal_context(text: str) -> str:
    """Exclude Hermes/Cairn injected recall blocks from a multimodal text part.

    Preserves user-typed text, including messages that merely mention
    <memory-context> or <cairn-recall-context> tags.
    """
    stripped = text.strip()
    if not stripped:
        return ''
    without_cairn = _CAIRN_RECALL_CONTEXT_FENCE_RE.sub('', stripped)
    without_both = _HERMES_MEMORY_CONTEXT_FENCE_RE.sub('', without_cairn)
    if not without_both.strip():
        return ''
    # If Hermes combined another plugin's text + a trailing <memory-context> or
    # <cairn-recall-context> block in one appended part, only drop the exact
    # fenced blocks and preserve any remaining text intact.
    if without_both != stripped:
        return without_both.strip()
    return text


def _part_text(item: Any) -> str | None:
    if isinstance(item, str):
        return item
    if isinstance(item, dict):
        text = item.get('text')
        if isinstance(text, str):
            return text
    return None


def _content_text(content: Any) -> str:
    if isinstance(content, list):
        return '\n'.join(t for t in map(_part_text, content) if isinstance(t, str) and t)
    if content is None:
        return ''
    return content if isinstance(content, str) else str(content)


def _starts_with_summary_prefix(text: str, paraphrased: bool = False) -> bool:
    if text.startswith(_SUMMARY_PREFIXES):
        return True
    if not paraphrased or not text.startswith(_HANDOFF_MARKER_PREFIX):
        return False
    head_end = len(_HANDOFF_MARKER_PREFIX)
    window = text[head_end:head_end + _PARAPHRASED_HANDOFF_WINDOW].lower()
    return any(tok in window for tok in _PARAPHRASED_HANDOFF_TOKENS) and bool(_HISTORICAL_TASK_SECTION_RE.search(text))


def _classify_summary_content(content: Any, paraphrased: bool = False) -> str | None:
    text = _content_text(content).lstrip()
    match = _MERGED_DELIMITER_RE.search(text)
    if match is not None:
        after = text[match.end():].lstrip()
        return 'merged' if _starts_with_summary_prefix(after, paraphrased) else None
    return 'standalone' if _starts_with_summary_prefix(text, paraphrased) else None


def is_compaction_summary_message(message: Any) -> bool:
    """Return True when *message* is a Hermes context-compaction handoff summary."""
    if not isinstance(message, dict):
        return _classify_summary_content(message, paraphrased=False) is not None
    if bool(message.get(COMPRESSED_SUMMARY_METADATA_KEY)):
        return True
    if message.get('role') == 'tool':
        text = _content_text(message.get('content')).lstrip()
        return text.startswith(_MERGED_PRIOR_CONTEXT_HEADER) and _classify_summary_content(text) == 'merged'
    paraphrased = message.get('role') == 'assistant' and not message.get('tool_calls')
    return _classify_summary_content(message.get('content'), paraphrased=paraphrased) is not None


def _encoded_dialogue(value: Any) -> str:
    return json.dumps(value, ensure_ascii=False, separators=(',', ':'))


def bounded_dialogue(messages: list[dict[str, Any]]) -> list[dict[str, str]]:
    if not isinstance(messages, list) or any(
            not isinstance(m, dict) or m.get('role') not in ('user', 'assistant')
            or not isinstance(m.get('text'), str) for m in messages):
        raise ValueError('invalid host dialogue')
    selected: list[dict[str, str]] = []
    for message in reversed(messages):
        candidate = [message, *selected]
        if len(_encoded_dialogue(candidate).encode('utf-8')) <= TEXT_BYTES:
            selected = candidate
            continue
        text = message['text']
        while text:
            text = text[:len(text) // 2]
            candidate = [dict(message, text='[excerpt truncated]\n' + text), *selected]
            if len(_encoded_dialogue(candidate).encode('utf-8')) <= TEXT_BYTES:
                selected = candidate
                break
        break
    return selected


def dialogue(messages: list[dict[str, Any]]) -> list[dict[str, str]]:
    """Original dialogue only; api_content is deliberately never inspected."""
    result: list[dict[str, str]] = []
    for message in messages[-64:]:
        if (not isinstance(message, dict) or message.get('role') not in ('user', 'assistant')
                or message.get('tool_calls') or is_compaction_summary_message(message)):
            continue
        content = message.get('content')
        if isinstance(content, list):
            parts = []
            for b in content:
                if isinstance(b, dict) and b.get('type') == 'text' and isinstance(b.get('text'), str):
                    cleaned = _strip_injected_multimodal_context(b['text'])
                    if cleaned and cleaned.strip():
                        parts.append(cleaned)
            content = '\n'.join(parts)
        if isinstance(content, str) and content.strip():
            result.append(dict(role=message['role'], text=content))
    return bounded_dialogue(result)


def selected_dialogue(messages: list[dict[str, Any]], *, turn_capture: bool = False) -> list[dict[str, str]]:
    if turn_capture:
        start = next(
            (i for i in range(len(messages) - 1, -1, -1)
             if isinstance(messages[i], dict) and messages[i].get('role') == 'user'),
            len(messages),
        )
        messages = messages[start:]
    return dialogue(messages)


def extract_prompt_text(user_message: Any) -> str:
    """Flatten a string or multimodal text-block user message to plain text."""
    if isinstance(user_message, str):
        return user_message
    if isinstance(user_message, list):
        return '\n'.join(
            b['text'] for b in user_message
            if isinstance(b, dict) and b.get('type') == 'text' and isinstance(b.get('text'), str)
        )
    return ''


def is_resume_prompt(prompt: Any) -> bool:
    """True for bare continue/resume prompts recognized by Cairn."""
    return isinstance(prompt, str) and prompt.strip().lower().rstrip('.!') in ('continue', 'resume')


def _is_turn_start_user_message(message: Any) -> bool:
    if not isinstance(message, dict) or message.get('role') != 'user':
        return False
    if is_compaction_summary_message(message):
        return False
    if message.get('display_kind') == 'steer':
        return False
    text = extract_prompt_text(message.get('content')).lstrip()
    if text.startswith(_STEER_MARKER_LEAD):
        return False
    return bool(text.strip())


def _safe_error_type(value: Any) -> str:
    if isinstance(value, str):
        cleaned = value.strip()
        if _SAFE_ERROR_TYPE_RE.match(cleaned):
            return cleaned
    return ''


def _tool_result_failure(message: Any) -> tuple[bool, str]:
    """Detect whether a tool result message represents a failure without exposing raw output."""
    if not isinstance(message, dict):
        return False, ''
    explicit_error_type = _safe_error_type(message.get('error_type'))
    if message.get('is_error') is True or message.get('status') == 'error':
        return True, explicit_error_type
    content = message.get('content')
    parsed = None
    if isinstance(content, dict):
        parsed = content
    elif isinstance(content, str):
        stripped = content.strip()
        if stripped.startswith('{') and stripped.endswith('}'):
            try:
                loaded = json.loads(stripped)
            except ValueError:
                loaded = None
            if isinstance(loaded, dict):
                parsed = loaded
    if isinstance(parsed, dict):
        failed = (
            parsed.get('status') == 'error'
            or parsed.get('ok') is False
            or parsed.get('success') is False
            or bool(parsed.get('error'))
        )
        if failed:
            return True, explicit_error_type or _safe_error_type(parsed.get('error_type'))
    return False, ''


def extract_turn_tool_observations(messages: list[dict[str, Any]]) -> list[tuple[str, dict[str, Any]]]:
    """Derive PostToolUse and PostToolUseFailure events from the latest turn's messages only.

    Raw tool outputs are never returned. Only file paths for read_file/write_file/patch
    and safe error_type tokens for failed tool calls are emitted.
    """
    if not isinstance(messages, list) or not messages:
        return []
    start = next(
        (i for i in range(len(messages) - 1, -1, -1) if _is_turn_start_user_message(messages[i])),
        -1,
    )
    if start < 0:
        return []
    turn_messages = messages[start + 1:]
    results_by_id: dict[str, dict[str, Any]] = {}
    unmatched_results: list[dict[str, Any]] = []
    for msg in turn_messages:
        if isinstance(msg, dict) and msg.get('role') == 'tool':
            call_id = msg.get('tool_call_id')
            if isinstance(call_id, str) and call_id:
                results_by_id[call_id] = msg
            else:
                unmatched_results.append(msg)

    matched_ids: set[str] = set()
    observations: list[tuple[str, dict[str, Any]]] = []
    for msg in turn_messages:
        if not isinstance(msg, dict) or msg.get('role') != 'assistant':
            continue
        calls = msg.get('tool_calls')
        if not isinstance(calls, list):
            continue
        for call in calls:
            if not isinstance(call, dict):
                continue
            call_id = call.get('id')
            func = call.get('function') if isinstance(call.get('function'), dict) else call
            tool_name = func.get('name') if isinstance(func, dict) else ''
            raw_args = func.get('arguments') if isinstance(func, dict) else None
            args: dict[str, Any] = {}
            if isinstance(raw_args, dict):
                args = raw_args
            elif isinstance(raw_args, str):
                try:
                    loaded = json.loads(raw_args)
                    if isinstance(loaded, dict):
                        args = loaded
                except ValueError:
                    args = {}
            result_msg = None
            if isinstance(call_id, str) and call_id in results_by_id:
                result_msg = results_by_id[call_id]
                matched_ids.add(call_id)
            failed, error_type = _tool_result_failure(result_msg)
            if failed:
                observations.append(('PostToolUseFailure', {'error': error_type}))
            elif tool_name in _OBSERVED_FILE_TOOLS:
                path = args.get('path')
                if isinstance(path, str) and path:
                    observations.append(('PostToolUse', {'tool_name': 'Read', 'tool_input': {'file_path': path}}))

    for call_id, result_msg in results_by_id.items():
        if call_id not in matched_ids:
            failed, error_type = _tool_result_failure(result_msg)
            if failed:
                observations.append(('PostToolUseFailure', {'error': error_type}))
    for result_msg in unmatched_results:
        failed, error_type = _tool_result_failure(result_msg)
        if failed:
            observations.append(('PostToolUseFailure', {'error': error_type}))
    return observations


def project_for(cwd: str | Path) -> Path:
    path = Path(cwd).resolve()
    return next((parent for parent in (path, *path.parents) if (parent / '.git').exists()), path)


def is_memory_active(
    cwd: str | Path,
    binding: dict[str, Any] | None = None,
    *,
    enabled: bool = True,
) -> bool:
    if not enabled or os.environ.get('CAIRN_LIFECYCLE_DISABLED') == '1' or os.environ.get('CAIRN_LIFECYCLE_CHILD') == '1':
        return False
    cwd_path = Path(cwd)
    roots = (cwd_path, project_for(cwd_path), Path(binding['project_path']) if binding else cwd_path)
    return not any((path / '.cairn-no-memory').exists() for path in roots)


def config_path(home: str | Path, package_dir: Path | None = None) -> Path:
    base = Path(package_dir) if package_dir is not None else Path(__file__).resolve().parent
    installed = base / 'installation.json'
    return installed if installed.is_file() else Path(home) / 'cairn-lifecycle.json'


def infer_hermes_home(package_dir: Path | None = None) -> Path:
    """Resolve the active Hermes home when no explicit home argument is passed."""
    base = (Path(package_dir) if package_dir is not None else Path(__file__).resolve().parent).resolve()
    if base.parent.name == 'plugins':
        return base.parent.parent
    env_home = os.environ.get('HERMES_HOME', '').strip()
    if env_home:
        return Path(env_home).expanduser()
    return Path.home() / '.hermes'


def engine_command(config: Any, event: str) -> tuple[list[str], int]:
    if type(config) is not dict:
        raise ValueError('invalid memory command configuration')
    commands = config.get('commands')
    argv = commands.get(event) if type(commands) is dict else None
    if (event not in SELECTED_TIMEOUTS or type(argv) is not list or not argv
            or any(type(value) is not str or not value or '\0' in value for value in argv)):
        raise ValueError('invalid selected memory command')
    timeout = SELECTED_TIMEOUTS[event]
    if config.get('id'):
        # An installed package waits as long as the hook budgets for the
        # event; the installer writes these limits from the hook's table.
        limits = config.get('timeouts')
        timeout = limits.get(event) if type(limits) is dict else None
        if type(timeout) is not int or timeout <= 0:
            raise ValueError('invalid selected memory command')
    return list(argv), timeout


def run_engine(command: list[str], payload: dict[str, Any], timeout: int = ENGINE_TIMEOUT) -> subprocess.CompletedProcess:
    # The engine starts a selector child. Own the entire group on timeout so
    # a timed-out hook cannot leave selection running after the turn returns.
    with subprocess.Popen(
        command,
        stdin=subprocess.PIPE,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
        encoding='utf-8',
        start_new_session=True,
    ) as process:
        if type(process.pid) is not int or process.pid <= 1:
            raise RuntimeError('invalid owned engine process identity')
        try:
            stdout, stderr = process.communicate(json.dumps(payload), timeout=timeout)
        except BaseException:
            # Preserve the host's interruption while joining this invocation's
            # engine/selector group. No other provider's child is addressed.
            try:
                os.killpg(process.pid, signal.SIGKILL)
            except ProcessLookupError:
                pass  # The child exited between the deadline and cancellation.
            process.communicate(timeout=5)
            raise
        return subprocess.CompletedProcess(command, process.returncode, stdout, stderr)


def installer_lifecycle_binding(home: Path, current: Any) -> bool:
    """Whether cairn-lifecycle.json has the form an unselected installer/setup run writes."""
    if not isinstance(current, dict) or not set(current) <= {'commands', 'engine_config', 'binary'}:
        return False
    engine = str(home / 'cairn/engine.json')
    staged = home / 'cairn/go-selection'
    commands = current.get('commands')
    if current.get('engine_config') != engine or not isinstance(commands, dict) or not commands:
        return False
    for argv in commands.values():
        if not isinstance(argv, list) or not argv or not all(isinstance(a, str) for a in argv):
            return False
        if argv[1:] == ['memory', '--config', engine]:
            continue
        if len(argv) == 1 and Path(argv[0]).is_relative_to(staged):
            continue
        return False
    return True


def write_json_atomic_0600(path: Path, value: dict[str, Any]) -> None:
    """Atomically write JSON with mode 0600 from creation (no permission TOCTOU)."""
    path.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
    fd, tmp_name = tempfile.mkstemp(dir=path.parent, prefix='.' + path.name + '.', suffix='.tmp')
    temporary = Path(tmp_name)
    try:
        os.fchmod(fd, 0o600)
        with os.fdopen(fd, 'w', encoding='utf-8') as out:
            json.dump(value, out, indent=2, ensure_ascii=False)
            out.write('\n')
        temporary.replace(path)
    finally:
        temporary.unlink(missing_ok=True)


def _clean_text_field(values: dict[str, Any], key: str, *, required: bool = True) -> str:
    raw = values.get(key)
    if raw is None or (isinstance(raw, str) and not raw.strip()):
        if required:
            raise ValueError(f'missing required Cairn setup field: {key}')
        return ''
    if not isinstance(raw, str):
        raise ValueError(f'Cairn setup field {key} must be a string')
    cleaned = raw.strip()
    if any(ch in cleaned for ch in '\r\n\0'):
        raise ValueError(f'Cairn setup field {key} must be a single line without NUL bytes')
    return cleaned


def _clean_path_field(values: dict[str, Any], key: str, *, required: bool = True) -> str:
    cleaned = _clean_text_field(values, key, required=required)
    if not cleaned:
        return ''
    return str(Path(cleaned).expanduser())


def save_setup_config(
    values: dict[str, Any],
    hermes_home: str | Path,
    *,
    package_dir: Path | None = None,
) -> dict[str, Any]:
    """Write cairn/engine.json and cairn-lifecycle.json atomically (mode 0600).

    Refuses to overwrite when installation.json manages the plugin or when an
    existing cairn-lifecycle.json was written by another tool (such as a Go
    rollout or immutable R-02 selection). Never accepts or stores a raw token.
    """
    if not isinstance(values, dict):
        raise ValueError('Cairn setup values must be a mapping')
    home = Path(hermes_home).expanduser().resolve()
    base = Path(package_dir) if package_dir is not None else Path(__file__).resolve().parent
    if (base / 'installation.json').is_file() or (home / 'plugins/cairn/installation.json').is_file():
        raise ValueError(
            'Cairn is managed by installation.json (cairn plugin install); '
            'update it with cairn plugin install rather than hermes memory setup'
        )
    lifecycle_path = home / 'cairn-lifecycle.json'
    if lifecycle_path.exists():
        try:
            current = json.loads(lifecycle_path.read_text(encoding='utf-8'))
        except ValueError as exc:
            raise ValueError(f'{lifecycle_path} is not valid JSON; repair or remove it first') from exc
        if isinstance(current, dict) and 'lifecycle_selection' in current:
            raise ValueError(
                f'{lifecycle_path} uses a selected lifecycle generation and cannot be overwritten by setup'
            )
        if not installer_lifecycle_binding(home, current):
            raise ValueError(
                f'{lifecycle_path} was written by another tool; refusing to overwrite it'
            )

    cairn_bin = _clean_path_field(values, 'cairn')
    lifecycle_bin = _clean_path_field(values, 'cairn_lifecycle')
    socket_path = _clean_path_field(values, 'socket')
    token_file = _clean_path_field(values, 'token_file')
    repo = _clean_text_field(values, 'repo')
    claude_bin = _clean_path_field(values, 'claude')
    model = _clean_text_field(values, 'model', required=False)

    if any(ch.isspace() for ch in model):
        raise ValueError('Cairn setup field model must not contain whitespace')
    if not Path(token_file).is_file():
        raise ValueError(
            'token_file must be an existing regular file path to a Cairn profile token file, '
            'never a raw token value'
        )

    engine_path = home / 'cairn/engine.json'
    existing_engine: dict[str, Any] = {}
    if engine_path.exists():
        try:
            loaded = json.loads(engine_path.read_text(encoding='utf-8'))
            if isinstance(loaded, dict):
                existing_engine = loaded
        except ValueError as exc:
            raise ValueError(f'{engine_path} is not valid JSON; repair or remove it first') from exc

    engine: dict[str, Any] = dict(existing_engine)
    engine.update(
        cairn=cairn_bin,
        socket=socket_path,
        token_file=token_file,
        repo=repo,
        harness='hermes',
        semantic_fallback=True,
        claude=claude_bin,
        capture_observations=existing_engine.get('capture_observations', True),
        state_dir=existing_engine.get('state_dir', str(home / 'cairn/state')),
    )
    if model:
        engine['model'] = model
    elif 'model' in values and not model:
        engine.pop('model', None)

    lifecycle = {
        'commands': {
            event: [lifecycle_bin, 'memory', '--config', str(engine_path)]
            for event in HERMES_MEMORY_EVENTS
        },
        'engine_config': str(engine_path),
        'binary': lifecycle_bin,
    }
    write_json_atomic_0600(engine_path, engine)
    write_json_atomic_0600(lifecycle_path, lifecycle)
    return lifecycle


__all__ = [
    'CAIRN_CONTEXT_CLOSE',
    'CAIRN_CONTEXT_OPEN',
    'COMPRESSED_SUMMARY_METADATA_KEY',
    'CONTEXT_BYTES',
    'ENGINE_TIMEOUT',
    'HERMES_MEMORY_EVENTS',
    'PREFETCH_RERUN_TIMEOUT',
    'SELECTED_TIMEOUTS',
    'TEXT_BYTES',
    'bounded_dialogue',
    'config_path',
    'dialogue',
    'dialogue_digest',
    'engine_command',
    'extract_prompt_text',
    'extract_turn_tool_observations',
    'infer_hermes_home',
    'installer_lifecycle_binding',
    'is_compaction_summary_message',
    'is_memory_active',
    'is_resume_prompt',
    'project_for',
    'run_engine',
    'save_setup_config',
    'selected_dialogue',
    'wrap_controls_context',
    'write_json_atomic_0600',
]
