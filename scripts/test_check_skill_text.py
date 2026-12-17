"""Tests for scripts/check_skill_text.py: the Cairn skill ships unchanged everywhere."""
from pathlib import Path
import shutil
import sys
import tempfile
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parent))
import check_skill_text  # noqa: E402


class SkillTextTest(unittest.TestCase):
    def setUp(self):
        scratch = tempfile.TemporaryDirectory(prefix='cairn-skill-text-')
        self.addCleanup(scratch.cleanup)
        self.skill = Path(scratch.name) / 'cairn'
        shutil.copytree(check_skill_text.SKILL, self.skill)

    def change(self, name, old, new):
        path = self.skill / name
        text = path.read_text()
        self.assertIn(old, text)
        path.write_text(text.replace(old, new, 1))

    def assertProblem(self, needle):
        problems = check_skill_text.check(self.skill)
        self.assertTrue(any(needle in problem for problem in problems), problems)

    def test_repository_skill_passes(self):
        self.assertEqual(check_skill_text.check(), [])

    def test_frontmatter_holds_only_name_and_description(self):
        self.change('SKILL.md', 'name: cairn\n', 'name: memory\n')
        self.assertProblem('front matter must hold only name: cairn')
        self.change('SKILL.md', 'name: memory\n', 'name: cairn\nlicense: MIT\n')
        self.assertProblem('front matter must hold only name: cairn')

    def test_forbidden_text(self):
        for text, kind in (('In Agy, call it.', 'harness name'), ('Codex users', 'harness name'),
                           ('`mcp__cairn__cairn_search`', 'tool-name prefix'),
                           ('`call_mcp_tool`', 'tool-name prefix'),
                           ('~/.local/share/cairn/x.token', 'machine path'), ('$HOME/git/cairn', 'machine path'),
                           ('/home/someone', 'machine path'), ('box.example.ts.net', 'host name'),
                           ('10.1.2.3', 'IP address'), ('someone@example.com', 'email address')):
            with self.subTest(kind=kind, text=text):
                path = self.skill / 'references/operator.md'
                original = path.read_text()
                path.write_text(original + f'\nSee {text}.\n')
                self.assertProblem(f'contains a {kind}')
                path.write_text(original)

    def test_unknown_tool(self):
        self.change('references/operator.md', 'Cairn operator commands', 'Cairn operator commands and `cairn_bogus`')
        self.assertProblem('names cairn_bogus, which Cairn does not serve')

    def test_messaging_tool_in_a_memory_section(self):
        self.change('SKILL.md', 'For an exact record ID and version, use `cairn_history`.',
                    'For an exact record ID and version, use `cairn_history`. Check `cairn_inbox` too.')
        self.assertProblem('names cairn_inbox before the section says it needs the messaging tools')

    def test_reference_link_in_a_memory_section(self):
        self.change('SKILL.md', 'Refresh an expired search.',
                    'Refresh an expired search. See [events](references/events.md).')
        self.assertProblem('points to references/events.md before the section says it needs the messaging tools')

    def test_links_must_stay_inside_the_skill(self):
        self.change('references/operator.md', 'Cairn operator commands', 'Cairn operator [commands](../../docs/x.md)')
        self.assertProblem('points to ../../docs/x.md, which is not inside the skill')

    def test_missing_reference_and_heading(self):
        self.change('references/events.md', '## Bounded recovery', '## Recovery')
        self.assertProblem('names a heading that does not exist')
        (self.skill / 'references/operator.md').unlink()
        self.assertProblem('points to references/operator.md, which is not inside the skill')

    def test_other_skills_are_not_named(self):
        self.change('SKILL.md', 'Refresh an expired search.', 'Refresh an expired search. Use the `handoff` skill.')
        self.assertProblem('names the handoff skill')


if __name__ == '__main__':
    unittest.main()
