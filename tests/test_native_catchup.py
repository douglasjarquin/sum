"""Structural checks for the native catch-up/status instructions and fixtures."""
from pathlib import Path
import re
import subprocess
import unittest
from urllib.parse import unquote

ROOT = Path(__file__).resolve().parents[1]
SECTION_HEADINGS = ["Needs your decision", "Finished", "In progress", "Next / deferred"]
DISCOVERY_DOCUMENTS = [
    "AGENTS.md",
    "docs/architecture.md",
    "skills/sum-resume/SKILL.md",
    "skills/sum-project-factory/SKILL.md",
    "skills/sum-project-factory/references/operations.md",
    "docs/features/native.md",
    "docs/ACCEPTANCE.md",
    "docs/verification/README.md",
    "docs/verification/issue-393.md",
]
EXPECTED_LINKS = {
    "AGENTS.md": {
        "skills/sum-resume/SKILL.md",
    },
    "docs/architecture.md": {
        "../skills/sum-resume/SKILL.md#catch-up-and-status",
    },
    "skills/sum-resume/SKILL.md": {
        "../../docs/decision-deferrals.md",
    },
    "skills/sum-project-factory/SKILL.md": {
        "../sum-resume/SKILL.md#catch-up-and-status",
    },
    "skills/sum-project-factory/references/operations.md": {
        "../../sum-resume/SKILL.md#catch-up-and-status",
    },
    "docs/features/native.md": {
        "../verification/issue-393.md",
    },
    "docs/ACCEPTANCE.md": {
        "verification/issue-393.md#saved-recap-walkthrough-fixture",
        "verification/issue-393.md#current-status-walkthrough-fixture",
        "verification/issue-393.md#optional-decision-clearing-walkthrough",
    },
    "docs/verification/README.md": {
        "issue-393.md",
    },
    "docs/verification/issue-393.md": {
        "../ACCEPTANCE.md",
        "../features/native.md",
    },
}


def _markdown_section(text, heading):
    match = re.search(rf"^## {re.escape(heading)}\n(.*?)(?=^## |\Z)", text, re.M | re.S)
    if not match:
        raise AssertionError(f"missing section {heading}")
    return match.group(1)


def _fenced_blocks(text, language="markdown"):
    return re.findall(rf"```{language}\n(.*?)\n```", text, re.S)


def _markdown_links(text):
    return re.findall(r"(?<!!)\[[^]\n]+\]\(([^)\s]+)(?:\s+[^)]*)?\)", text)


def _plain_heading(title):
    title = re.sub(r"\[([^]]+)\]\([^)]*\)", r"\1", title)
    return title.replace("`", "").strip()


def _anchors(text):
    anchors = set()
    counts = {}
    for match in re.finditer(r"^#{1,6}\s+(.+?)\s*#*$", text, re.M):
        title = _plain_heading(match.group(1)).lower()
        slug = re.sub(r"[^\w\s-]", "", title, flags=re.UNICODE)
        slug = re.sub(r"\s+", "-", slug.strip())
        index = counts.get(slug, 0)
        counts[slug] = index + 1
        if index:
            slug = f"{slug}-{index}"
        anchors.add(slug)
    return anchors


def _walkthrough_sections(block):
    matches = list(re.finditer(r"^### (.+)$", block, re.M))
    headings = [match.group(1) for match in matches]
    if headings != SECTION_HEADINGS:
        raise AssertionError(f"walkthrough headings are {headings!r}")
    sections = {}
    for index, match in enumerate(matches):
        end = matches[index + 1].start() if index + 1 < len(matches) else len(block)
        sections[match.group(1)] = block[match.end():end]
    return sections


def _walkthroughs(evidence):
    blocks = _fenced_blocks(evidence)
    with_sections = []
    for block in blocks:
        if re.search(r"^### ", block, re.M):
            with_sections.append(block)
    if len(with_sections) != 2:
        raise AssertionError(f"expected two sectioned walkthroughs, found {len(with_sections)}")
    current = [block for block in with_sections if block.lstrip().startswith("Refreshed:")]
    saved = [block for block in with_sections if not block.lstrip().startswith("Refreshed:")]
    if len(current) != 1 or len(saved) != 1:
        raise AssertionError("could not distinguish saved and current walkthroughs")
    return saved[0], current[0]


def _placement_errors(sections, *, saved):
    errors = []

    def require(section, token):
        if token not in sections[section]:
            errors.append(f"{token} missing from {section}")

    def forbid(section, token):
        if token in sections[section]:
            errors.append(f"{token} incorrectly present in {section}")

    needs = "Needs your decision"
    finished = "Finished"
    progress = "In progress"
    deferred = "Next / deferred"

    for token in ("`D1`", "`D4`", "`D5`", "`D7`", "publication decision"):
        require(needs, token)
    for token in ("`D3`", "`D6`"):
        forbid(needs, token)
        forbid(finished, token)
        require(deferred, token)
    forbid(progress, "`D3`")

    require(progress, "pull/120")
    require(progress, "`t-builder`")
    forbid(finished, "pull/120")

    if saved:
        require(finished, "pull/119")
    else:
        require(progress, "check")
        require(progress, "pending")
    return errors


def _bullet_item(section_text, marker):
    lines = section_text.splitlines()
    for index, line in enumerate(lines):
        if line.startswith("- ") and marker in line:
            end = index + 1
            while end < len(lines) and not lines[end].startswith("- ") and not lines[end].startswith("### "):
                end += 1
            return "\n".join(lines[index:end])
    raise AssertionError(f"missing bullet containing {marker}")


def _instruction_errors(resume, factory, operations):
    errors = []
    try:
        catchup = _markdown_section(resume, "Catch-up and status")
    except AssertionError as exc:
        return [str(exc)]

    match = re.search(
        r"four sections with these exact headings:\n\n1\. `([^`]+)`\n2\. `([^`]+)`\n3\. `([^`]+)`\n4\. `([^`]+)`",
        catchup,
    )
    if not match:
        errors.append("four section declaration missing")
    elif list(match.groups()) != SECTION_HEADINGS:
        errors.append(f"four section declaration is {list(match.groups())!r}")

    if "../../docs/decision-deferrals.md" not in catchup:
        errors.append("decision-deferral contract link missing")

    readonly = next(
        (paragraph for paragraph in catchup.split("\n\n")
         if "byte-for-byte" in paragraph and "`Presentation state`" in paragraph),
        "",
    )
    for token in ("`Presentation evidence`", "`pending`", "unchanged", "ordinary Resume", "factory pass"):
        if token not in readonly:
            errors.append(f"read-only boundary lacks {token}")
    for paragraph in catchup.split("\n\n"):
        if "ccurrence-keyed" in paragraph and ("ordinary Resume" not in paragraph or "factory pass" not in paragraph):
            errors.append("occurrence-keyed write is not scoped to ordinary Resume/factory pass")

    bounded_index = resume.find("## Bounded initial read")
    occurrence_mentions = [match.start() for match in re.finditer("occurrence-keyed", resume, re.I)]
    if bounded_index < 0 or not any(index > bounded_index for index in occurrence_mentions):
        errors.append("occurrence-write procedure missing outside the catch-up presentation section")

    try:
        operator = _markdown_section(factory, "Operator catch-up and status")
    except AssertionError as exc:
        errors.append(str(exc))
    else:
        for token in ("`last-pass.md`", "task-note bytes", "`Presentation state`"):
            if token not in operator:
                errors.append(f"factory operator catch-up lacks {token}")
    for token in ("`last-pass.md`", "task-note bytes", "`Presentation state`"):
        if token not in operations:
            errors.append(f"factory operations lack {token}")
    return errors


class NativeCatchupTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.resume = (ROOT / "skills/sum-resume/SKILL.md").read_text()
        cls.factory = (ROOT / "skills/sum-project-factory/SKILL.md").read_text()
        cls.operations = (ROOT / "skills/sum-project-factory/references/operations.md").read_text()
        cls.evidence = (ROOT / "docs/verification/issue-393.md").read_text()
        cls.feature_map = (ROOT / "docs/features/native.md").read_text()
        cls.saved, cls.current = _walkthroughs(cls.evidence)
        cls.saved_sections = _walkthrough_sections(cls.saved)
        cls.current_sections = _walkthrough_sections(cls.current)

    def test_discovery_documents_have_resolving_links_and_anchors(self):
        anchor_cache = {}

        def anchors_for(path):
            if path not in anchor_cache:
                anchor_cache[path] = _anchors(path.read_text()) if path.suffix == ".md" else set()
            return anchor_cache[path]

        for relative in DISCOVERY_DOCUMENTS:
            document = ROOT / relative
            text = document.read_text()
            targets = set(_markdown_links(text))
            for expected in EXPECTED_LINKS[relative]:
                self.assertIn(expected, targets, (relative, expected))
            for target in targets:
                if re.match(r"^[a-z][a-z0-9+.-]*:", target, re.I):
                    continue
                path_part, separator, fragment = target.partition("#")
                resolved = (document.parent / unquote(path_part)).resolve() if path_part else document.resolve()
                self.assertTrue(resolved.is_file(), (relative, target))
                if separator:
                    self.assertIn(unquote(fragment), anchors_for(resolved), (relative, target))

    def test_instruction_structure_without_phrase_locks(self):
        self.assertEqual([], _instruction_errors(self.resume, self.factory, self.operations))

    def test_equivalent_prose_rewording_does_not_affect_instruction_structure(self):
        catchup = _markdown_section(self.resume, "Catch-up and status")
        saved_scope = re.search(r"- A saved or session recap.*?(?=\n- A current-status request)", catchup, re.S)
        self.assertIsNotNone(saved_scope)
        prose_line = re.search(r"(?m)^  [A-Z][^\n]*\.$", saved_scope.group(0))
        self.assertIsNotNone(prose_line)
        reworded_line = "  State the observation time for each material fact."
        mutated = self.resume.replace(prose_line.group(0), reworded_line, 1)
        self.assertNotEqual(mutated, self.resume)
        self.assertEqual([], _instruction_errors(mutated, self.factory, self.operations))

    def test_fixture_separates_legacy_and_current_schema_facts(self):
        fixture = _markdown_section(self.evidence, "Saved-recap walkthrough fixture")
        beta = _bullet_item(fixture, "`beta.md` is a legacy")
        self.assertIn("legacy four-column", beta)
        self.assertIn("no `Decision ID`", beta)
        self.assertIn("deferral columns", beta)
        self.assertNotIn("`D5`", beta)
        self.assertNotIn("`D7`", beta)
        alpha_schema = _bullet_item(fixture, "`alpha.md` is a current")
        alpha_presented = _bullet_item(fixture, "`D4`")
        alpha_uncertain = _bullet_item(fixture, "`D5`")
        alpha_pending = _bullet_item(fixture, "`D7`")
        self.assertIn("twelve-column", alpha_schema)
        for item in (alpha_presented, alpha_uncertain, alpha_pending):
            self.assertIn("`alpha.md`", item)
        self.assertIn("presented", alpha_presented)
        self.assertIn("uncertain", alpha_uncertain)
        self.assertIn("pending", alpha_pending)

    def test_saved_walkthrough_section_placement(self):
        self.assertEqual([], _placement_errors(self.saved_sections, saved=True))
        d7_item = _bullet_item(self.saved_sections["Needs your decision"], "`D7`")
        self.assertIn("pending", d7_item)
        self.assertIn("unchanged", d7_item)

    def test_current_walkthrough_section_placement(self):
        self.assertEqual([], _placement_errors(self.current_sections, saved=False))

    def test_wrong_section_placement_is_rejected(self):
        sections = dict(self.saved_sections)
        next_text = sections["Next / deferred"]
        match = re.search(r"(?m)^- `D3`[^\n]*\n", next_text)
        self.assertIsNotNone(match)
        d3_item = match.group(0)
        sections["Next / deferred"] = next_text.replace(d3_item, "", 1)
        sections["Needs your decision"] = sections["Needs your decision"].rstrip() + "\n" + d3_item
        errors = _placement_errors(sections, saved=True)
        self.assertTrue(any("`D3` incorrectly present in Needs your decision" in error for error in errors), errors)

    def test_current_walkthrough_binds_hc_identity_before_using_busy_state(self):
        current_fixture = _markdown_section(self.evidence, "Current-status walkthrough fixture")
        for token in ("`factory-builder`", "`t-coordinator`", "`beta-pr120-builder`"):
            self.assertIn(token, current_fixture)
            self.assertIn(token, self.current)
        self.assertIn("`t-builder`", self.current_sections["In progress"])

    def test_feature_map_row_matches_automated_scope(self):
        row = next(line for line in self.feature_map.splitlines() if line.startswith("| `native.catchup-contract`"))
        cells = [cell.strip() for cell in row.strip().strip("|").split("|")]
        self.assertEqual(4, len(cells))
        self.assertEqual("automated: tests/test_native_catchup.py", cells[2])
        for token in ("links", "anchors", "sections"):
            self.assertIn(token, cells[1])
        for token in ("section-placement", "manual", "native.catchup-live"):
            self.assertIn(token, cells[3])

    def test_grok_bots_tree_and_worktree_remain_untouched(self):
        tree = subprocess.check_output(["git", "ls-tree", "HEAD", "grok-bots"], cwd=ROOT, text=True).strip()
        self.assertTrue(tree.startswith("040000 tree d4ef5574601c44d88a53ee9251d30f9a63c4887c\t"), tree)
        status = subprocess.check_output(["git", "status", "--porcelain", "--", "grok-bots"], cwd=ROOT, text=True)
        self.assertEqual("", status)


if __name__ == "__main__":
    unittest.main()
