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
        self.assertProblem('front matter name must be cairn')
        self.change('SKILL.md', 'name: memory\n', 'name: cairn\nlicense: MIT\n')
        self.assertProblem('front matter must hold only name and description')

    def test_frontmatter_keys_and_values_are_plain(self):
        for old, new, needle in (
                ('name: cairn\n', 'name: cairn\nname: memory\n', 'front matter repeats name'),
                ('name: cairn\n', 'name: cairn\ndescription: "Other text."\n', 'front matter repeats description'),
                ('description: "', 'description: >\n  "', 'not a single-line'),
                ('description: "', 'description: Use it: "', 'description must be one double-quoted string'),
                ('description: "', 'description: true\nx: "', 'description must be one double-quoted string'),
                ('description: "', 'description: "\\q', 'description must be one double-quoted string')):
            with self.subTest(new=new):
                path = self.skill / 'SKILL.md'
                original = path.read_text()
                self.change('SKILL.md', old, new)
                self.assertProblem(needle)
                path.write_text(original)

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
        self.assertProblem('names cairn_inbox before the text says it needs the messaging tools')

    def test_the_word_messaging_is_not_a_guard(self):
        for text in ('Check messaging with `cairn_inbox`.',
                     'This does not need the messaging tools: use `cairn_inbox`.'):
            with self.subTest(text=text):
                path = self.skill / 'SKILL.md'
                original = path.read_text()
                self.change('SKILL.md', 'Refresh an expired search.', 'Refresh an expired search. ' + text)
                self.assertProblem('names cairn_inbox before the text says it needs the messaging tools')
                path.write_text(original)

    def test_a_guard_must_be_prose_before_the_mention(self):
        for text in ('Check `cairn_inbox`; it needs Cairn\'s messaging tools.',
                     '\n\n```text\nThis needs Cairn\'s messaging tools.\n```\n\nThen use `cairn_inbox`.'):
            with self.subTest(text=text):
                path = self.skill / 'SKILL.md'
                original = path.read_text()
                self.change('SKILL.md', 'Refresh an expired search.', 'Refresh an expired search. ' + text)
                self.assertProblem('names cairn_inbox before the text says it needs the messaging tools')
                path.write_text(original)

    def test_messaging_commands_need_a_guard(self):
        self.change('SKILL.md', 'Refresh an expired search.', 'Refresh an expired search. Run `cairn inbox next`.')
        self.assertProblem('names `cairn inbox` before the text says it needs the messaging tools')

    def test_a_guard_in_the_same_paragraph_counts(self):
        self.change('SKILL.md', 'Refresh an expired search.',
                    'Refresh an expired search. With a session that has the messaging tools present only '
                    'when enabled, `cairn_inbox` also works.')
        self.assertEqual(check_skill_text.check(self.skill), [])

    def test_reference_link_in_a_memory_section(self):
        self.change('SKILL.md', 'Refresh an expired search.',
                    'Refresh an expired search. See [events](references/events.md).')
        self.assertProblem('points to references/events.md before the text says it needs the messaging tools')

    def test_unguarded_reference_file(self):
        self.change('references/events.md', "This reference needs Cairn's messaging tools", 'This reference uses')
        self.assertProblem('names cairn_inbox before the text says it needs the messaging tools')

    def test_reference_style_links(self):
        for line, needle in (
                ('See [docs][d].\n\n[d]: http://example.com/docs', 'only https URLs may leave the skill'),
                ('See [docs][d].\n\n[d]: ../../docs/x.md', 'which is not inside the skill'),
                ('See [docs][d].\n\n[d]: events.md#no-such-heading', 'names a heading that does not exist'),
                ('See [docs][missing].', 'reference link [missing] has no definition'),
                ('See [docs].\n\n[docs]: file:///etc/passwd', 'only https URLs may leave the skill'),
                ('See <ftp://example.com/x>.', 'only https URLs may leave the skill')):
            with self.subTest(line=line):
                path = self.skill / 'references/operator.md'
                original = path.read_text()
                path.write_text(original + '\n' + line + '\n')
                self.assertProblem(needle)
                path.write_text(original)

    def test_every_file_is_reachable(self):
        (self.skill / 'references/extra.md').write_text('# Extra\n\nMore memory detail.\n')
        self.assertProblem('references/extra.md: nothing links to it from SKILL.md')

    def test_an_unused_link_definition_reaches_nothing(self):
        (self.skill / 'references/extra.md').write_text('# Extra\n\nMore memory detail.\n')
        path = self.skill / 'SKILL.md'
        path.write_text(path.read_text() + '\n[extra]: references/extra.md\n')
        self.assertProblem('link definition [extra] is never used')
        self.assertProblem('references/extra.md: nothing links to it from SKILL.md')

    def test_links_must_stay_inside_the_skill(self):
        self.change('references/operator.md', 'Cairn operator commands', 'Cairn operator [commands](../../docs/x.md)')
        self.assertProblem('points to ../../docs/x.md, which is not inside the skill')

    def test_missing_reference_and_heading(self):
        self.change('references/events.md', '## Bounded recovery', '## Recovery')
        self.assertProblem('names a heading that does not exist')
        (self.skill / 'references/handoffs.md').unlink()
        self.assertProblem('points to references/handoffs.md, which is not inside the skill')

    def test_other_skills_are_not_named(self):
        self.change('SKILL.md', 'Refresh an expired search.', 'Refresh an expired search. Use the `handoff` skill.')
        self.assertProblem('names the handoff skill')

    def test_repository_coordinator_skill_passes(self):
        self.assertEqual(check_skill_text.check(check_skill_text.COORDINATOR_SKILL), [])

    def test_coordinator_skill_checks_content_and_links(self):
        scratch = tempfile.TemporaryDirectory(prefix='cairn-coordinator-text-')
        self.addCleanup(scratch.cleanup)
        coord = Path(scratch.name) / 'cairn-coordinator'
        shutil.copytree(check_skill_text.COORDINATOR_SKILL, coord)
        skill_md = coord / 'SKILL.md'
        original = skill_md.read_text()
        for old, new, needle in (
                ('name: cairn-coordinator\n', 'name: other\n', 'front matter name must be cairn-coordinator'),
                ('Keep the user\'s objective', 'In Codex, keep the user\'s objective', 'contains a harness name'),
                ('Keep the user\'s objective', 'Check ~/.local/share/cairn first.', 'contains a machine path'),
                ('`cairn_agents`', '`cairn_bogus`', 'names cairn_bogus, which Cairn does not serve'),
                ('Keep the user\'s objective', 'See [missing](references/missing.md).', 'is not inside the skill'),
                ('Keep the user\'s objective', 'Use the `cairn` skill.', 'names the cairn skill'),
        ):
            with self.subTest(needle=needle):
                self.assertIn(old, original)
                skill_md.write_text(original.replace(old, new, 1))
                problems = check_skill_text.check(coord)
                self.assertTrue(any(needle in problem for problem in problems), problems)
                skill_md.write_text(original)
        (coord / 'extra.md').write_text('# Extra\n')
        problems = check_skill_text.check(coord)
        self.assertTrue(any('extra.md: nothing links to it from SKILL.md' in problem for problem in problems), problems)


if __name__ == '__main__':
    unittest.main()
