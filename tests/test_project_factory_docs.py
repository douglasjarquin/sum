"""Static contract checks for the native GitHub Projects factory documentation."""

from pathlib import Path
import unittest

ROOT = Path(__file__).resolve().parents[1]
OPERATIONS = ROOT / "skills/sum-project-factory/references/operations.md"
WALKTHROUGH = ROOT / "docs/verification/issue-378.md"


class ProjectFactoryDocsTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.operations = OPERATIONS.read_text()
        cls.walkthrough = WALKTHROUGH.read_text()
        cls.factory_skill = (ROOT / "skills/sum-project-factory/SKILL.md").read_text()

    def test_enrollment_and_claim_contract_is_documented(self):
        for phrase in (
            "Authorize a named board and exact repository allowlist",
            "do not infer a board from an issue, repository, or prior run",
            "limits apply to active build, repair, review, and monitoring assignments together",
            "Before claiming a `Ready` issue, check the live issue, board item, repository, existing delivery evidence, current owner or assignees, declared dependencies, and open PRs",
            "whether factory-registered or externally owned",
            "move it to `In progress`, then read back before dispatch",
            "Use a distinct worktree for every concurrent writer",
            "one writer per isolated checkout",
        ):
            self.assertIn(phrase, self.operations)
        self.assertIn(
            "Unless the operator asked this pass to reconcile another lane first, pick open `Ready` issues in board query order.",
            self.factory_skill,
        )
        self.assertIn(
            "It remains available for user and native messages while assignments run",
            self.factory_skill,
        )

    def test_cofactor_project_7_is_reference_not_default(self):
        self.assertIn("### Cofactor Project 7 reference case", self.operations)
        for phrase in (
            "12 total active lanes",
            "at most two active lanes per repository",
            "then process `Ready` cards in board order unless the operator requested another lane first",
            "verify the Devin SWE-2 High preset",
            "explicitly authorized bypass permission mode",
            "`/lfg` and `/ce-babysit-pr posture:target`",
            "never global defaults",
            "choose and verify each value explicitly",
        ):
            self.assertIn(phrase, self.operations)

    def test_draft_pr_review_gate_is_documented(self):
        for phrase in (
            "register the exact PR URL in the task note",
            "`Closes #N` only when the candidate meets all issue acceptance",
            "`Refs #N` and state that remaining acceptance explicitly",
            "checks outside GitHub Actions",
            "required test omitted by the default CI lane",
            "Do not promote a draft merely to make a check run",
            "exact check, provider, evidence, and concrete blocker",
            "separate native thread and returns its verdict and findings to the coordinator",
            "Record that verdict, report path, and exact reviewed head in the task note before promotion",
            "Keep the PR draft while independent review, required checks, or blocking findings remain outstanding",
            "recheck affected CI and dispatch fresh independent review",
            "head still equals the reviewed frozen head",
            "read back the non-draft state",
        ):
            self.assertIn(phrase, self.operations)
        self.assertIn("A human operator or separately authorized process merges.", self.operations)

    def test_terminal_events_and_refill_are_documented(self):
        for phrase in (
            "## Terminal events and refill",
            "Monitor terminal events only for PR URLs registered in factory task notes",
            "exact open/merged/closed state, base, head SHA, merge commit SHA",
            "Process each confirmed merge once",
            "duplicate merge event as already processed",
            "refill at most one eligible `Ready` card",
            "without exceeding the cap",
            "closed without merge, preserve the branch, checkout, reports, review, CI, and closing evidence",
            "record the genuine remaining acceptance",
            "keep pending receipts and uncertain effects available to [Resume]",
        ):
            self.assertIn(phrase, self.operations)

    def test_native_procedures_link_the_factory_contract(self):
        expectations = {
            "sum-work": "../sum-project-factory/references/operations.md",
            "sum-review": "../sum-project-factory/references/operations.md#review-and-promotion",
            "sum-finish": "../sum-project-factory/references/operations.md#review-and-promotion",
            "sum-resume": "../sum-project-factory/references/operations.md#terminal-events-and-refill",
        }
        for skill, target in expectations.items():
            text = (ROOT / "skills" / skill / "SKILL.md").read_text()
            self.assertIn(target, text, skill)

    def test_issue_378_walkthroughs_cover_the_required_scenarios(self):
        for heading in (
            "## Contract walkthrough: draft correction and owner merge",
            "## Contract walkthrough: duplicate merge event",
            "## Contract walkthrough: closure without merge",
            "## Contract walkthrough: refill delayed by the cap",
            "## Boundary checks",
            "## Remaining live acceptance",
        ):
            self.assertIn(heading, self.walkthrough)
        for phrase in (
            "blocking review finding keeps the PR in draft",
            "replacement head",
            "green re-review",
            "human or separately authorized process merges",
            "same receipt and causes no second",
            "preserves the branch, checkout, reports",
            "no card is admitted",
            "do not prove live factory behavior",
        ):
            self.assertIn(phrase, self.walkthrough)

    def test_legacy_factory_separation_is_explicit(self):
        self.assertIn("legacy Grok Bot factory contract remains separate", self.walkthrough)
        self.assertIn("[the legacy documentation](../legacy.md)", self.walkthrough)


if __name__ == "__main__":
    unittest.main()
