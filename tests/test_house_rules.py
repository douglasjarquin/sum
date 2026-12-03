from pathlib import Path
import re
import unittest

ROOT = Path(__file__).resolve().parents[1]
HOUSE_RULES = "compound-packs/house-rules/development.md"
HTML_COMMENT = re.compile(r"<!--.*?-->", re.DOTALL)
MARKDOWN_LINK = re.compile(r"(?<!!)\[[^\]\n]+\]\(([^)\s]+)(?:\s+\"[^\"]*\")?\)")
PROHIBITIONS = ("do not", "never", "must not")


def visible_markdown(text):
    return HTML_COMMENT.sub("", text)


def markdown_link_targets(text):
    return [match.group(1) for match in MARKDOWN_LINK.finditer(visible_markdown(text))]


def resolved_local_markdown_links(relative):
    document = ROOT / relative
    resolved = []
    for target in markdown_link_targets(document.read_text()):
        if re.match(r"^[a-z][a-z0-9+.-]*:", target) or target.startswith("#"):
            continue
        path = target.split("#", 1)[0]
        if path:
            resolved.append((document.parent / path).resolve())
    return resolved


def policy_lines(text):
    return [" ".join(line.lower().split()) for line in text.splitlines() if line.strip()]


def has_policy_line(text, *terms, any_of=()):
    for line in policy_lines(text):
        if all(term in line for term in terms) and (not any_of or any(term in line for term in any_of)):
            return True
    return False


class HouseRulesTest(unittest.TestCase):
    def test_visible_markdown_link_helper_ignores_html_comments(self):
        text = "<!--\n[hidden](compound-packs/house-rules/development.md)\n-->\n[shown](visible.md)"
        self.assertEqual(markdown_link_targets(text), ["visible.md"])
        hidden_only = "<!-- [hidden](compound-packs/house-rules/development.md) -->"
        self.assertEqual(markdown_link_targets(hidden_only), [])

    def test_mise_file_tasks_are_the_command_standard(self):
        text = (ROOT / HOUSE_RULES).read_text()
        self.assertTrue(has_policy_line(text, "mise task", "repository commands"))
        self.assertTrue(has_policy_line(text, "file task", "mise-tasks/"))
        self.assertTrue(has_policy_line(text, "one-off scripts", any_of=PROHIBITIONS))
        self.assertTrue(has_policy_line(text, "reusable implementation code", "tests"))

    def test_typescript_is_the_javascript_family_default(self):
        text = (ROOT / HOUSE_RULES).read_text()
        self.assertTrue(has_policy_line(text, "typescript", "new code", "javascript"))
        self.assertTrue(has_policy_line(text, ".mjs", "hand-written", any_of=PROHIBITIONS))

    def test_repository_workers_load_house_rules(self):
        expected = (ROOT / HOUSE_RULES).resolve()
        for relative in ("AGENTS.md", "skills/sum-develop/SKILL.md"):
            self.assertIn(expected, resolved_local_markdown_links(relative), relative)

    def test_website_instructions_keep_typescript_default_without_mjs_gate(self):
        text = visible_markdown((ROOT / "web/AGENTS.md").read_text())
        self.assertTrue(has_policy_line(text, "typescript", "new javascript-family code"))
        self.assertTrue(has_policy_line(text, ".mjs", "hand-written", any_of=PROHIBITIONS))
        self.assertNotRegex(text, r"(?i)separate(?:ly)? approv")

    def test_harness_entrypoints_remain_agents_symlinks(self):
        for relative in ("CLAUDE.md", "GEMINI.md"):
            path = ROOT / relative
            self.assertTrue(path.is_symlink(), relative)
            self.assertEqual(path.resolve(), ROOT / "AGENTS.md", relative)


if __name__ == "__main__":
    unittest.main()
