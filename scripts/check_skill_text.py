#!/usr/bin/env python3
"""Check that the Cairn skill in skills/cairn can ship unchanged to every harness.

Every harness package gets an exact copy of skills/cairn, including on machines
that have only the memory tools. So the Markdown files must:

- have front matter with only `name: cairn` and a description;
- name no harness, tool-name prefix, personal or machine path, address or host;
- link and point only to files and headings inside skills/cairn, and name no
  other skill;
- name only tools Cairn serves; and in SKILL.md, say that a section needs the
  messaging tools before it names one or links to a reference that needs them.

Standalone: python3 -B scripts/check_skill_text.py [SKILL_DIR]
"""
from pathlib import Path, PurePosixPath
import re
import sys

sys.path.insert(0, str(Path(__file__).resolve().parent))
from check_skill_profiles import MEMORY, MESSAGING  # noqa: E402

REPO = Path(__file__).resolve().parent.parent
SKILL = REPO / 'skills/cairn'
KNOWN = frozenset(MEMORY + MESSAGING)
MESSAGING_ONLY = frozenset(MESSAGING)
TOOL = re.compile(r'(?<![$\w])(cairn_[a-z_]+)\b(?!\s*=)')
LINK = re.compile(r'\]\(([^)\s]+)\)')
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


def anchors(text):
    """GitHub heading anchors for one Markdown file."""
    found = set()
    for heading in re.findall(r'^#{1,6} +(.+?) *$', text, re.M):
        slug = re.sub(r'[^\w\- ]', '', heading.strip().lower()).replace(' ', '-')
        found.add(slug)
    return found


def frontmatter(text):
    match = re.match(r'---\n(.*?)\n---\n', text, re.S)
    if not match:
        return None
    return dict(line.partition(':')[::2] for line in match.group(1).splitlines())


def check(skill=SKILL):
    skill = Path(skill)
    files = {path.relative_to(skill).as_posix(): path.read_text() for path in sorted(skill.rglob('*.md'))}
    problems = []
    fields = frontmatter(files.get('SKILL.md', ''))
    if fields is None or sorted(fields) != ['description', 'name'] or fields['name'].strip() != 'cairn':
        problems.append('SKILL.md: front matter must hold only name: cairn and a description')
    elif not 0 < len(fields['description'].strip().strip('"')) <= 1024:
        problems.append('SKILL.md: the description must be 1 to 1024 characters')
    for name, text in files.items():
        where = PurePosixPath(name).parent
        gated = False  # In SKILL.md, whether the current section has said it needs messaging.
        for number, line in enumerate(text.splitlines(), 1):
            spot = f'{name}:{number}'
            if line.startswith('## '):
                gated = False
            if 'messaging' in line.lower():
                gated = True
            for pattern, kind in FORBIDDEN:
                match = pattern.search(line)
                if match:
                    problems.append(f'{spot}: contains a {kind} ({match.group(0)!r})')
            for tool in TOOL.findall(line):
                if tool not in KNOWN:
                    problems.append(f'{spot}: names {tool}, which Cairn does not serve')
                elif name == 'SKILL.md' and tool in MESSAGING_ONLY and not gated:
                    problems.append(f'{spot}: names {tool} before the section says it needs the messaging tools')
            for match in SKILL_NAME.finditer(line):
                other = match.group(1) or match.group(2)
                if other != 'cairn':
                    problems.append(f'{spot}: names the {other} skill, which this package does not ship')
            # Markdown links resolve from their file; a plain references/X.md
            # mention means the skill's own references directory.
            targets = [(link, where) for link in LINK.findall(line)]
            targets += [(mention, PurePosixPath('.')) for mention in MENTION.findall(line)]
            for link, base in targets:
                if re.match(r'[a-z]+:', link):
                    continue
                path, _, anchor = link.partition('#')
                resolved = (base / path).as_posix() if path else name
                if '..' in PurePosixPath(resolved).parts or resolved not in files:
                    problems.append(f'{spot}: points to {link}, which is not inside the skill')
                elif anchor and anchor not in anchors(files[resolved]):
                    problems.append(f'{spot}: {link} names a heading that does not exist')
                elif name == 'SKILL.md' and resolved.startswith('references/') and not gated:
                    problems.append(f'{spot}: points to {link} before the section says it needs the messaging tools')
    return problems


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
