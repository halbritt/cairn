#!/usr/bin/env python3
"""Check that the Cairn skill in skills/cairn can ship unchanged to every harness.

Every harness package gets an exact copy of skills/cairn, including on machines
that have only the memory tools. So the Markdown files must:

- have front matter with exactly one `name: cairn` and one single-line
  description, and nothing else;
- name no harness, tool-name prefix, personal or machine path, address or host;
- link only to https URLs or to files and headings inside skills/cairn, with
  every reference-style link defined, and name no other skill;
- name only tools Cairn serves, and guard every messaging tool, messaging
  command and link to a messaging reference. A guard is an explicit prose
  statement such as "needs Cairn's messaging tools" before the mention in the
  same section; code blocks do not count. A reference file whose introduction
  carries the guard is guarded as a whole.
- leave no file that SKILL.md does not reach through links.

Standalone: python3 -B scripts/check_skill_text.py [SKILL_DIR]
"""
import json
from pathlib import Path, PurePosixPath
import re
import sys

sys.path.insert(0, str(Path(__file__).resolve().parent))
from check_skill_profiles import MEMORY, MESSAGING  # noqa: E402

REPO = Path(__file__).resolve().parent.parent
SKILL = REPO / 'skills/cairn'
COORDINATOR_SKILL = REPO / 'skills/cairn-coordinator'
SKILLS = (SKILL, COORDINATOR_SKILL)
KNOWN = frozenset(MEMORY + MESSAGING)
MESSAGING_ONLY = frozenset(MESSAGING)
GUARD = re.compile(r"(?<!not )(?<!n't )\b(?:needs?|requires?)\b[^.]{0,20}\bmessaging tools\b"
                   r"|\bmessaging tools\b[^.]{0,120}\bpresent only\b", re.I)
TOOL = re.compile(r'(?<![$\w])(cairn_[a-z_]+)\b(?!\s*=)')
INLINE = re.compile(r'\]\(\s*<?([^)\s>]+)>?(?:\s+"[^"]*")?\s*\)')
FULL_REFERENCE = re.compile(r'\[([^\]]+)\]\[([^\]]*)\]')
DEFINITION = re.compile(r'^ {0,3}\[([^\]]+)\]:\s*<?(\S+?)>?(?:\s+.*)?$')
AUTOLINK = re.compile(r'<([a-zA-Z][a-zA-Z0-9+.-]*:[^>\s]*)>')
CODE_SPAN = re.compile(r'(`+)(?:(?!\1).)+\1')
MENTION = re.compile(r'(?<![\w/.-])(references/[\w.-]+\.md)')
SHORTCUT = re.compile(r'\[([^\]]+)\](?!\s*[\[(:])')
# Command-line operations that need Cairn's messaging connection.
MESSAGING_CLI = re.compile(r'\bcairn (?:agent (?:\S+ )*?send|inbox|publish|complete|ack|renew|retry|subscribe'
                           r'|unsubscribe|agents|campaign|ledger|response-groups?|team)\b')
SKILL_NAME = re.compile(r'`([\w-]+)` skill|\bskill `([\w-]+)`')
FORBIDDEN = [
    (re.compile(r'\b(claude|codex|openai|antigravity|agy|gemini|muse|opencode|open code|hermes)\b', re.I),
     'harness name'),
    (re.compile(r'\bmcp__|\bcall_mcp_tool\b|\bplugin_[\w-]+_cairn__'), 'tool-name prefix'),
    (re.compile(r'/home/|/Users/|[A-Za-z]:\\|(?<![\w$])~/|\$HOME\b|\$\{HOME\}|\.local/share|/tmp/|/var/'), 'machine path'),
    (re.compile(r'\.ts\.net\b|\blocalhost\b'), 'host name'),
    (re.compile(r'\b(?:\d{1,3}\.){3}\d{1,3}\b'), 'IP address'),
    (re.compile(r'\b[\w.+-]+@[\w-]+\.[\w.]+\b'), 'email address'),
]


def anchors(text):
    """GitHub heading anchors for one Markdown file."""
    found = set()
    for heading in re.findall(r'^#{1,6} +(.+?) *$', text, re.M):
        found.add(re.sub(r'[^\w\- ]', '', heading.strip().lower()).replace(' ', '-'))
    return found


def frontmatter_problems(text, expected_name='cairn', require_quoted_description=True):
    match = re.match(r'---\n(.*?)\n---\n', text, re.S)
    if not match:
        return ['SKILL.md: has no front matter']
    problems, seen = [], {}
    for number, line in enumerate(match.group(1).splitlines(), 2):
        field = re.fullmatch(r'([a-z][\w-]*): (\S.*)', line)
        if not field:
            problems.append(f'SKILL.md:{number}: front matter line is not a single-line `key: value`')
            continue
        key, value = field.groups()
        if key in seen:
            problems.append(f'SKILL.md:{number}: front matter repeats {key}')
        seen[key] = value
        if key == 'description':
            if value.startswith('"'):
                try:
                    seen[key] = json.loads(value)
                except ValueError:
                    seen[key] = None
            elif require_quoted_description or value.startswith(('>', '|', "'", '{', '[')) or ': ' in value or ' #' in value:
                seen[key] = None
            if not isinstance(seen[key], str):
                message = 'description must be one double-quoted string' if require_quoted_description else 'description must be one plain or double-quoted string'
                problems.append(f'SKILL.md:{number}: {message}')
                seen[key] = ''
    if set(seen) != {'name', 'description'}:
        problems.append(f'SKILL.md: front matter must hold only name and description, not {sorted(seen)}')
    if seen.get('name') != expected_name:
        problems.append(f'SKILL.md: front matter name must be {expected_name}')
    if not 0 < len(str(seen.get('description', '')).strip()) <= 1024:
        problems.append('SKILL.md: the description must be 1 to 1024 characters')
    return problems


def guard_scan(text):
    """Yield (line number, line, fenced, prose before the line) for one file.

    The prose before a line is the earlier text of the same section outside
    code fences, joined with spaces so a guard can wrap across lines.
    """
    fenced, prose = False, ''
    for number, line in enumerate(text.splitlines(), 1):
        if line.startswith('```'):
            fenced = not fenced
            yield number, line, True, prose
            continue
        if not fenced and line.startswith('## '):
            prose = ''
        yield number, line, fenced, prose
        if not fenced:
            prose += ' ' + line


def check(skill=SKILL, messaging_required=None):
    skill = Path(skill)
    if messaging_required is None:
        messaging_required = skill.name == 'cairn-coordinator'
    expected_name = 'cairn-coordinator' if messaging_required else 'cairn'
    files = {path.relative_to(skill).as_posix(): path.read_text() for path in sorted(skill.rglob('*.md'))}
    problems = frontmatter_problems(
        files.get('SKILL.md', ''),
        expected_name=expected_name,
        require_quoted_description=not messaging_required,
    )
    # A reference whose introduction, before its first section, carries the guard in prose.
    gated_files = set()
    if not messaging_required:
        for name, text in files.items():
            intro = ''.join(' ' + line for _, line, fenced, _ in guard_scan(text.split('\n## ', 1)[0]) if not fenced)
            if name != 'SKILL.md' and GUARD.search(intro):
                gated_files.add(name)
    edges = {}
    for name, text in files.items():
        where = PurePosixPath(name).parent
        definitions, used = {}, set()
        for number, line in enumerate(text.splitlines(), 1):
            match = DEFINITION.match(line)
            if match:
                definitions[match.group(1).lower()] = (number, match.group(2))
        edges[name] = set()

        def target_problem(spot, link, guarded):
            scheme = re.match(r'([a-zA-Z][a-zA-Z0-9+.-]*):', link)
            if scheme:
                return None if scheme.group(1).lower() == 'https' else f'{spot}: links to {link}; only https URLs may leave the skill'
            path, _, anchor = link.partition('#')
            resolved = (where / path).as_posix() if path else name
            if '..' in PurePosixPath(resolved).parts or resolved not in files:
                return f'{spot}: points to {link}, which is not inside the skill'
            edges[name].add(resolved)
            if anchor and anchor not in anchors(files[resolved]):
                return f'{spot}: {link} names a heading that does not exist'
            if resolved in gated_files and not guarded:
                return f'{spot}: points to {link} before the text says it needs the messaging tools'
            return None

        for number, line, fenced, before in guard_scan(text):
            spot = f'{name}:{number}'
            def guarded(position):
                return messaging_required or name in gated_files or bool(GUARD.search(before + ' ' + ('' if fenced else line[:position])))
            for pattern, kind in FORBIDDEN:
                match = pattern.search(line)
                if match:
                    problems.append(f'{spot}: contains a {kind} ({match.group(0)!r})')
            for match in TOOL.finditer(line):
                tool = match.group(1)
                if tool not in KNOWN:
                    problems.append(f'{spot}: names {tool}, which Cairn does not serve')
                elif tool in MESSAGING_ONLY and not guarded(match.start()):
                    problems.append(f'{spot}: names {tool} before the text says it needs the messaging tools')
            for match in MESSAGING_CLI.finditer(line):
                if not guarded(match.start()):
                    problems.append(f'{spot}: names `{match.group(0)}` before the text says it needs the messaging tools')
            for match in SKILL_NAME.finditer(line):
                other = match.group(1) or match.group(2)
                if other != expected_name:
                    problems.append(f'{spot}: names the {other} skill, which this package does not ship')
            if fenced or DEFINITION.match(line):
                continue
            prose = CODE_SPAN.sub(lambda m: ' ' * len(m.group(0)), line)
            links = [(m.start(), m.group(1)) for pattern in (INLINE, AUTOLINK) for m in pattern.finditer(prose)]
            links += [(m.start(), m.group(1)) for m in MENTION.finditer(line)]
            for match in FULL_REFERENCE.finditer(prose):
                label = (match.group(2) or match.group(1)).lower()
                if label not in definitions:
                    problems.append(f'{spot}: reference link [{label}] has no definition')
                else:
                    used.add(label)
                    links.append((match.start(), definitions[label][1]))
            for match in SHORTCUT.finditer(prose):
                label = match.group(1).lower()
                if label in definitions:
                    used.add(label)
                    links.append((match.start(), definitions[label][1]))
            for position, link in links:
                problem = target_problem(spot, link, guarded(position))
                if problem:
                    problems.append(problem)
        for label, (number, _) in definitions.items():
            if label not in used:
                problems.append(f'{name}:{number}: link definition [{label}] is never used')
    reached, pending = set(), ['SKILL.md']
    while pending:
        name = pending.pop()
        if name not in reached:
            reached.add(name)
            pending.extend(edges.get(name, ()))
    for name in sorted(set(files) - reached):
        problems.append(f'{name}: nothing links to it from SKILL.md, so agents never read it')
    return list(dict.fromkeys(problems))


def main(argv):
    targets = [Path(argv[1])] if len(argv) > 1 else list(SKILLS)
    failed = False
    for skill in targets:
        problems = check(skill)
        if problems:
            failed = True
            print(f'{skill} cannot ship unchanged to every harness:', file=sys.stderr)
            for problem in problems:
                print(f'  {problem}', file=sys.stderr)
        else:
            label = skill.relative_to(REPO) if skill.is_relative_to(REPO) else skill
            scope = 'messaging tools' if skill.name == 'cairn-coordinator' else 'memory tools only'
            print(f'{label}: text is harness-neutral and reads with {scope}.')
    return 1 if failed else 0


if __name__ == '__main__':
    sys.exit(main(sys.argv))
