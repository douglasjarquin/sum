"""Native catch-up/status instructions preserve scope, provenance, and decision boundaries."""
from pathlib import Path
import re
import unittest

ROOT = Path(__file__).resolve().parents[1]


def _markdown_section(text, heading):
    match = re.search(rf"^## {re.escape(heading)}\n(.*?)(?=^## |\Z)", text, re.M | re.S)
    if not match:
        raise AssertionError(f"missing section {heading}")
    return match.group(1)


def _fenced_blocks(text, language="markdown"):
    return re.findall(rf"```{language}\n(.*?)\n```", text, re.S)


class NativeCatchupTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.resume = (ROOT / "skills/sum-resume/SKILL.md").read_text()
        cls.catchup = _markdown_section(cls.resume, "Catch-up and status")
        cls.factory = (ROOT / "skills/sum-project-factory/SKILL.md").read_text()
        cls.operations = (ROOT / "skills/sum-project-factory/references/operations.md").read_text()
        cls.evidence = (ROOT / "docs/verification/issue-393.md").read_text()
        cls.feature_map = (ROOT / "docs/features/native.md").read_text()
        cls.acceptance = (ROOT / "docs/ACCEPTANCE.md").read_text()

    def test_natural_language_mode_is_discoverable_without_a_new_surface(self):
        for phrase in ("where are we?", "catch me up", "recap", "current status", "clear decisions", "let's clear pending decisions"):
            self.assertIn(phrase, self.catchup)
        self.assertIn("not a new command family", self.catchup)
        for forbidden in ("dashboard", "service", "task store", "inbox", "reminder ledger", "action engine", "automatic notification service", "presentation framework"):
            self.assertIn(forbidden, self.catchup)
        agents = (ROOT / "AGENTS.md").read_text()
        self.assertIn("catch-up or status", agents)
        self.assertIn("../sum-resume/SKILL.md#catch-up-and-status", self.factory)
        self.assertIn("../../sum-resume/SKILL.md#catch-up-and-status", self.operations)
        self.assertIn("native.catchup-contract", self.feature_map)
        self.assertIn("native.catchup-live", self.feature_map)
        self.assertIn("tests/test_native_catchup.py", self.feature_map)

    def test_output_sections_are_exactly_ordered(self):
        match = re.search(
            r"four sections with these exact headings:\n\n1\. `([^`]+)`\n2\. `([^`]+)`\n3\. `([^`]+)`\n4\. `([^`]+)`",
            self.catchup,
        )
        self.assertIsNotNone(match)
        self.assertEqual(
            list(match.groups()),
            ["Needs your decision", "Finished", "In progress", "Next / deferred"],
        )

    def test_saved_and_current_scopes_have_distinct_source_boundaries(self):
        saved = re.search(r"- A saved or session recap.*?(?=- A current-status request)", self.catchup, re.S)
        current = re.search(r"- A current-status request.*?(?=- Both scopes)", self.catchup, re.S)
        both = re.search(r"- Both scopes are strictly observational\.\n(.*?)\n\nA plain recap", self.catchup, re.S)
        self.assertIsNotNone(saved)
        self.assertIsNotNone(current)
        self.assertIsNotNone(both)
        for token in ("Label when each material fact was observed", "Do not silently poll", "never \"is running now\""):
            self.assertIn(token, saved.group(0))
        for token in ("Refresh only the relevant authorized sources", "Identify which sources were refreshed", "unverified, missing, stale, or unavailable"):
            self.assertIn(token, current.group(0))
        for token in ("never authorize unrelated work", "mutations", "worker dispatches", "never block already-authorized independent work"):
            self.assertIn(token, both.group(0))
        self.assertIn("does not mutate task notes merely to construct the view", self.catchup)

    def test_provenance_and_coverage_uncertainty_are_explicit(self):
        for token in (
            "worker claim",
            "checked candidate",
            "ready PR",
            "merged outcome",
            "Never describe a ready PR as merged",
            "full PR URL",
            "missing or lost report",
            "compacted-away recap boundary",
            "false empty state",
            "Disclose omitted coverage",
        ):
            self.assertIn(token, self.catchup)

    def test_decision_inventory_preserves_identity_and_application_boundaries(self):
        for token in (
            "unrelated later user message",
            "completed investigation never silently settles",
            "`Decision ID` and task identity",
            "exactly once",
            "distinct questions remain distinct",
            "Never invent missing answers",
            "answered-but-unapplied",
            "`Application evidence` empty",
            "Never equate a recorded answer with proof of application",
        ):
            self.assertIn(token, self.catchup)

    def test_deferral_consumption_does_not_create_a_second_policy_owner(self):
        self.assertIn("[the decision-deferral contract](../../docs/decision-deferrals.md)", self.catchup)
        self.assertIn("do not implement another date parser or reminder policy", self.catchup)
        future = self.catchup.index("Future-deferred decisions belong under `Next / deferred`")
        due = self.catchup.index("Due unresolved decisions belong under `Needs your decision`")
        self.assertLess(future, due)
        for token in ("Already-presented unanswered decisions remain discoverable", "legacy four-column task note", "occurrence-keyed presentation writes"):
            self.assertIn(token, self.catchup)

    def test_decision_clearing_is_optional_and_one_at_a_time(self):
        self.assertIn("never becomes a mandatory blocking interview", self.catchup)
        self.assertIn("Only when the user explicitly asks for help clearing decisions", self.catchup)
        self.assertIn("one consequential decision at a time", self.catchup)
        context = self.catchup.index("context, options, and recommendation")
        wait = self.catchup.index("wait for the user's answer")
        record = self.catchup.index("Record the actual answer and source")
        self.assertLess(context, wait)
        self.assertLess(wait, record)
        self.assertIn("never perform an unauthorized action", self.catchup)

    def test_factory_status_uses_last_pass_without_extra_effects(self):
        operator = _markdown_section(self.factory, "Operator catch-up and status")
        for token in ("`last-pass.md` as the concise pass index", "do not start an extra pass", "dispatch workers", "write board or PR state", "one-at-a-time"):
            self.assertIn(token, operator)
        self.assertIn("distinguish its recorded completion time from freshly refreshed sources", self.operations)
        self.assertIn("rather than expanding `last-pass.md` into a second task ledger", self.operations)

    def test_saved_recap_walkthrough_demonstrates_required_placement_and_provenance(self):
        blocks = _fenced_blocks(self.evidence)
        self.assertGreaterEqual(len(blocks), 3)
        saved = blocks[0]
        headings = re.findall(r"^### (.+)$", saved, re.M)
        self.assertEqual(headings, ["Needs your decision", "Finished", "In progress", "Next / deferred"])
        self.assertEqual(len(re.findall(r"^- `D1`", saved, re.M)), 1)
        self.assertIn("unrelated request", self.evidence)
        self.assertIn("legacy note", saved)
        self.assertIn("deferred until 2026-12-10", saved)
        self.assertIn("already presented once", saved)
        self.assertIn("uncertain whether its latest presentation became visible", saved)
        ready_line = next(line for line in saved.splitlines() if "pull/120" in line)
        self.assertIn("ready", ready_line)
        self.assertIn("not known to be merged", ready_line)
        merged_line = next(line for line in saved.splitlines() if "pull/119" in line)
        self.assertIn("observed merged", merged_line)
        self.assertIn("does not prove it is running now", saved)
        self.assertIn("application evidence", saved)
        coverage = blocks[1]
        for token in ("not inspected", "exact pre-compaction recap boundary is unavailable", "omitted rather than treated as settled"):
            self.assertIn(token, coverage)

    def test_current_status_and_clearing_walkthroughs_show_authority_boundaries(self):
        blocks = _fenced_blocks(self.evidence)
        current = blocks[2]
        self.assertIn("Refreshed: exact HC address", current)
        self.assertIn("exact PR https://github.com/example/project/pull/120", current)
        self.assertIn("Not refreshed or unavailable", current)
        self.assertIn("one required check pending", current)
        self.assertIn("not merged", current)
        self.assertIn("outcome of its work remains unverified", current)
        self.assertIn("No worker is dispatched, no board or PR write is made", self.evidence)
        self.assertIn("one consequential decision", self.evidence)
        self.assertIn("leaves application evidence empty", self.evidence)
        self.assertIn("not treated as application evidence", self.evidence)

    def test_acceptance_and_live_evidence_remain_honestly_unrun(self):
        for row in ("Saved catch-up recap", "Current-status refresh", "Optional decision clearing"):
            self.assertIn(row, self.acceptance)
        self.assertIn("Not run in this change", self.evidence)
        self.assertIn("no `HC_TERMINAL_ID`", self.evidence)
        self.assertIn("remain unrun", self.evidence)


if __name__ == "__main__":
    unittest.main()
