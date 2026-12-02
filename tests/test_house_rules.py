from pathlib import Path
import unittest

ROOT = Path(__file__).resolve().parents[1]
HOUSE_RULES = "compound-packs/house-rules/development.md"


class HouseRulesTest(unittest.TestCase):
    def test_mise_file_tasks_are_the_command_standard(self):
        text = (ROOT / HOUSE_RULES).read_text()
        for required in (
            "Use an existing mise task for repository commands.",
            "If the command needs a new entry point, add a file task under `mise-tasks/`.",
            "Do not create one-off scripts.",
            "Keep reusable implementation code and tests with the code they support.",
        ):
            self.assertIn(required, text)

    def test_typescript_is_the_javascript_family_default(self):
        text = (ROOT / HOUSE_RULES).read_text()
        for required in (
            "Use TypeScript for new code you would otherwise write in JavaScript, including scripts, tests, and tooling.",
            "Do not add hand-written `.mjs` files.",
            "Use the repository's supported TypeScript runtime and type-checking workflow.",
        ):
            self.assertIn(required, text)

    def test_repository_workers_load_house_rules(self):
        for relative in ("AGENTS.md", "skills/sum-develop/SKILL.md"):
            self.assertIn(HOUSE_RULES, (ROOT / relative).read_text(), relative)

    def test_harness_entrypoints_remain_agents_symlinks(self):
        for relative in ("CLAUDE.md", "GEMINI.md"):
            path = ROOT / relative
            self.assertTrue(path.is_symlink(), relative)
            self.assertEqual(path.resolve(), ROOT / "AGENTS.md", relative)


if __name__ == "__main__":
    unittest.main()
