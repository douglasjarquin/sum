"""Static contract checks for bounded workspace-trust launch handling."""

from pathlib import Path
import subprocess
import unittest

ROOT = Path(__file__).resolve().parents[1]

BANNED_BLANKET_PHRASES = (
    "must not accept trust dialogs",
    "type through trust/authentication/permission dialogs",
    "type through a permission/trust/authentication dialog",
    "never force input through dialogs",
    "bypass a permission dialog",
)


def tracked_markdown():
    output = subprocess.check_output(
        ["git", "ls-files", "*.md"], cwd=ROOT, text=True
    ).splitlines()
    return [
        ROOT / name
        for name in output
        if not name.startswith(("grok-bots/", "web/"))
    ]


class WorkspaceTrustContractTest(unittest.TestCase):
    def test_no_blanket_workspace_trust_prohibition_remains(self):
        offenders = []
        for path in tracked_markdown():
            text = path.read_text().lower()
            for phrase in BANNED_BLANKET_PHRASES:
                if phrase in text:
                    offenders.append((path.relative_to(ROOT), phrase))
        self.assertEqual(offenders, [])

    def test_work_defines_the_deterministic_handoff(self):
        text = (ROOT / "skills/sum-work/SKILL.md").read_text()
        for phrase in (
            "### Workspace trust at launch",
            "Workspace trust for the exact approved task checkout or worktree is launch readiness, not broader permission elevation.",
            "Devin supports `--respect-workspace-trust false`, and Grok supports `--trust`",
            "If `hc read <addr>` shows a dialog",
            "strictly a workspace/directory trust prompt",
            "exact canonical approved launch directory",
            "trusting that directory only",
            "use `hc keys <addr> ...` only for the prompt's required navigation and confirmation keys",
            "Never use `--force`",
            "deliver the initial brief once with `hc send --if idle <addr>",
            "neither lost nor duplicated",
            "Authentication or login prompts, billing/account dialogs, unrelated permission elevations, broad workspace trust, and ambiguous or unrecognized terminal states remain fail-closed.",
        ):
            self.assertIn(phrase, text)

    def test_native_docs_and_factory_settings_reference_the_same_boundary(self):
        expectations = {
            "docs/native-hc.md": (
                "workspace/directory trust prompt for the exact approved task checkout",
                "only through [Work's bounded procedure]",
            ),
            "docs/decisions/hc-runtime.md": (
                "only a workspace/directory trust prompt for the exact approved launch directory",
                "unrecognized states remain fail-closed",
            ),
            "docs/ACCEPTANCE.md": (
                "| Workspace trust handoff |",
                "one idle-guarded brief delivery",
                "ambiguous states remain operator blockers",
            ),
            "skills/sum-project-factory/references/operations.md": (
                "Devin `--respect-workspace-trust false` or Grok `--trust`",
                "never substitutes for the approved permission mode",
                "[Work's bounded workspace-trust handoff]",
            ),
        }
        for name, phrases in expectations.items():
            text = (ROOT / name).read_text()
            for phrase in phrases:
                self.assertIn(phrase, text, (name, phrase))

    def test_routing_documents_recognized_and_unverified_trust_controls(self):
        text = (ROOT / "docs/routing.md").read_text()
        for phrase in (
            "Permission evidence is one of three honest states.",
            "they do not by themselves evidence a permission posture",
            "Devin's optional-value `--respect-workspace-trust` launch control",
            "Grok's bare `--trust` launch control is recognized and serializes as `trust`",
            "bare occurrence serializes as `respect-workspace-trust=true`",
            "neither implies or replaces any permission mode",
            "No general interactive Claude or Codex workspace-trust flag is currently verified",
            "unknown trust options remain malformed",
        ):
            self.assertIn(phrase, text)


if __name__ == "__main__":
    unittest.main()
