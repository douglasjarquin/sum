"""Static contract checks for the native GitHub Projects factory documentation."""

from pathlib import Path
import unittest

ROOT = Path(__file__).resolve().parents[1]
OPERATIONS = ROOT / "skills/sum-project-factory/references/operations.md"
WALKTHROUGH = ROOT / "docs/verification/issue-378.md"
VERIFICATION = ROOT / "docs/verification/project-factory.md"


class ProjectFactoryDocsTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.operations = OPERATIONS.read_text()
        cls.walkthrough = WALKTHROUGH.read_text()
        cls.verification = VERIFICATION.read_text()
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
            "Keep the PR draft while independent review, required checks, or blocking findings remain outstanding, including a ready-only required check that cannot run while the PR is draft",
            "recheck affected CI and dispatch fresh independent review",
            "head still equals the reviewed frozen head",
            "read back the non-draft state",
        ):
            self.assertIn(phrase, self.operations)
        self.assertIn("A human operator or separately authorized process merges.", self.operations)

        hold_row = next(
            (line for line in self.operations.splitlines() if line.startswith("| Pre-promotion checks")),
            "",
        )
        self.assertIn("any required check remains outstanding", hold_row)
        self.assertIn("record the exact check, provider, evidence, and concrete blocker", hold_row)
        self.assertIn("never mark the PR ready merely to start it", hold_row)

        promotion_rows = []
        for line in self.operations.splitlines():
            action = line.split("|")[-2] if line.startswith("|") else line
            action_without_negation = action.replace("never mark the PR ready merely to start it", "")
            if "mark the PR ready" in action_without_negation:
                promotion_rows.append(line)
        self.assertTrue(promotion_rows)
        for row in promotion_rows:
            self.assertIn("every required check has a current passing result for the reviewed frozen head", row)
            self.assertNotIn("pending", row)
            self.assertNotIn("ready-only required check", row)

    def test_ready_only_required_check_never_authorizes_promotion(self):
        row = next(
            (line for line in self.verification.splitlines() if line.startswith("| Review and delivery |")),
            "",
        )
        self.assertIn("ready-only required check that cannot run while the PR is draft", row)
        self.assertIn("does not cause promotion", row)
        self.assertNotIn("Ready-only required CI starts", row)

    def test_durable_lane_occupancy_includes_active_monitoring(self):
        self.assertIn(
            "Build, review, repair, and active babysitting or monitoring assignments occupy one global lane and one lane in their repository.",
            self.operations,
        )
        self.assertIn(
            "A passive wait for hosted CI, a human merge, or a decision does not occupy a lane",
            self.operations,
        )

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

        lines = self.operations.splitlines()
        receipt_line = next((line for line in lines if "durable terminal receipt" in line), "")
        self.assertTrue(receipt_line.startswith("Only after the applicable effects read back as complete"))
        self.assertIn("with the effects it covers", receipt_line)

        duplicate_line = next((line for line in lines if "duplicate merge event" in line), "")
        self.assertTrue(duplicate_line.startswith("If the receipt already exists"))
        self.assertIn(
            "only when the live PR and board state still match the effects recorded in that receipt",
            duplicate_line,
        )
        self.assertIn(
            "complete any missing effects idempotently, and then write the receipt",
            self.operations,
        )

        cap_delay_line = next((line for line in lines if "cap prevents admission" in line), "")
        self.assertIn("owning task note or another persistent factory record", cap_delay_line)
        self.assertIn("not only in `last-pass.md`", cap_delay_line)

    def test_native_procedures_link_the_factory_contract(self):
        expectations = {
            "sum-work": ("../sum-project-factory/references/operations.md",),
            "sum-review": ("../sum-project-factory/references/operations.md#review-and-promotion",),
            "sum-finish": (
                "../sum-project-factory/references/operations.md#review-and-promotion",
                "../sum-project-factory/references/operations.md#terminal-events-and-refill",
            ),
            "sum-resume": ("../sum-project-factory/references/operations.md#terminal-events-and-refill",),
        }
        for skill, targets in expectations.items():
            text = (ROOT / "skills" / skill / "SKILL.md").read_text()
            for target in targets:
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
            "only when the live PR and board state still match",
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
