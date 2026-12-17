#!/usr/bin/env python3
"""Check that the Cairn skill in skills/cairn can ship unchanged to every harness.

Every harness package gets an exact copy of skills/cairn, including on machines
that have only the memory tools. So the Markdown files must:

- have front matter with exactly one `name: cairn` and one single-line
  description, and nothing else;
- name no harness, tool-name prefix, personal or machine path, address or host;
- link only to https URLs or to files and headings inside skills/cairn, with
  every reference-style link defined, and name no other skill;
- name only tools Cairn serves, and guard everything that needs the messaging
  tools. A guard is an explicit statement such as "needs Cairn's messaging
  tools". In SKILL.md it must come earlier in the same section or in the same
  paragraph. A reference file whose introduction carries the guard is
  guarded as a whole, and SKILL.md may link to it only from guarded text.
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
PLAIN_START = tuple('[]{}&*!|>\'"%@`#,?-:')


def anchors(text):
    """GitHub heading anchors for one Markdown file."""
    found = set()
    for heading in re.findall(r'^#{1,6} +(.+?) *$', text, re.M):
        found.add(re.sub(r'[^\w\- ]', '', heading.strip().lower()).replace(' ', '-'))
    return found


def frontmatter_problems(text):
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
        if value.startswith('"'):
            try:
                decoded = json.loads(value)
            except ValueError:
                problems.append(f'SKILL.md:{number}: {key} is not one valid double-quoted string')
                continue
            seen[key] = decoded
        elif value.startswith(PLAIN_START) or ': ' in value or ' #' in value:
            problems.append(f'SKILL.md:{number}: quote the {key} value')
    if set(seen) != {'name', 'description'}:
        problems.append(f'SKILL.md: front matter must hold only name and description, not {sorted(seen)}')
    if seen.get('name') != 'cairn':
        problems.append('SKILL.md: front matter name must be cairn')
    if not 0 < len(str(seen.get('description', '')).strip()) <= 1024:
        problems.append('SKILL.md: the description must be 1 to 1024 characters')
    return problems


def blocks(text):
    """Yield (first line number, lines) for each paragraph, list item, heading and code block."""
    current, start, fenced = [], 1, False
    for number, line in enumerate(text.splitlines(), 1):
        if line.startswith('```'):
            if not fenced and current:
                yield start, current
                current = []
            if not current:
                start = number
            current.append(line)
            fenced = not fenced
            if not fenced:
                yield start, current
                current = []
            continue
        if fenced:
            current.append(line)
            continue
        new_block = not line.strip() or line.startswith('#') or re.match(r' {0,3}(?:[-*+]|\d+\.) ', line)
        if new_block and current:
            yield start, current
            current = []
        if line.strip():
            if not current:
                start = number
            current.append(line)
            if line.startswith('#'):
                yield start, current
                current = []
    if current:
        yield start, current


def check(skill=SKILL):
    skill = Path(skill)
    files = {path.relative_to(skill).as_posix(): path.read_text() for path in sorted(skill.rglob('*.md'))}
    problems = frontmatter_problems(files.get('SKILL.md', ''))
    # A reference whose introduction (before its first section) carries the guard.
    gated_files = {name for name, text in files.items()
                   if name != 'SKILL.md' and GUARD.search(re.split(r'^## ', text, maxsplit=1, flags=re.M)[0])}
    edges = {}
    for name, text in files.items():
        where = PurePosixPath(name).parent
        definitions = {}
        for number, line in enumerate(text.splitlines(), 1):
            match = DEFINITION.match(line)
            if match:
                definitions[match.group(1).lower()] = (number, match.group(2))
        file_guard = name in gated_files
        section = ''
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

        for start, lines in blocks(text):
            if lines[0].startswith('## ') and name == 'SKILL.md':
                section = ''
            section += '\n'.join(lines) + '\n'
            guarded = file_guard or bool(GUARD.search(section))
            fenced = lines[0].startswith('```')
            for offset, line in enumerate(lines):
                spot = f'{name}:{start + offset}'
                for pattern, kind in FORBIDDEN:
                    match = pattern.search(line)
                    if match:
                        problems.append(f'{spot}: contains a {kind} ({match.group(0)!r})')
                for tool in TOOL.findall(line):
                    if tool not in KNOWN:
                        problems.append(f'{spot}: names {tool}, which Cairn does not serve')
                    elif tool in MESSAGING_ONLY and not guarded:
                        problems.append(f'{spot}: names {tool} before the text says it needs the messaging tools')
                for match in SKILL_NAME.finditer(line):
                    other = match.group(1) or match.group(2)
                    if other != 'cairn':
                        problems.append(f'{spot}: names the {other} skill, which this package does not ship')
                if fenced:
                    continue
                prose = CODE_SPAN.sub('', line)
                links = INLINE.findall(prose) + AUTOLINK.findall(prose)
                for label_text, label in FULL_REFERENCE.findall(prose):
                    label = (label or label_text).lower()
                    if label not in definitions:
                        problems.append(f'{spot}: reference link [{label}] has no definition')
                    else:
                        links.append(definitions[label][1])
                links += [m for m in MENTION.findall(line)]
                match = DEFINITION.match(line)
                if match:
                    links.append(match.group(2))
                for link in links:
                    problem = target_problem(spot, link, guarded)
                    if problem:
                        problems.append(problem)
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
    skill = Path(argv[1]) if len(argv) > 1 else SKILL
    problems = check(skill)
    if problems:
        print(f'{skill} cannot ship unchanged to every harness:', file=sys.stderr)
        for problem in problems:
            print(f'  {problem}', file=sys.stderr)
        return 1
    print(f'{skill.relative_to(REPO) if skill.is_relative_to(REPO) else skill}: '
          f'text is harness-neutral and reads with memory tools only.')
    return 0


if __name__ == '__main__':
    sys.exit(main(sys.argv))
