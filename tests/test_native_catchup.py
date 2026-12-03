"""Structural checks for the native catch-up/status instructions and fixtures."""
from pathlib import Path
import re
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


def _sectioned_walkthrough(evidence, section_heading):
    section = _markdown_section(evidence, section_heading)
    blocks = [block for block in _fenced_blocks(section) if re.search(r"^### ", block, re.M)]
    if len(blocks) != 1:
        raise AssertionError(f"expected one sectioned walkthrough in {section_heading}, found {len(blocks)}")
    return blocks[0]


def _walkthroughs(evidence):
    saved = _sectioned_walkthrough(evidence, "Saved-recap walkthrough fixture")
    current = _sectioned_walkthrough(evidence, "Current-status walkthrough fixture")
    return saved, current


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

    for token in ("`D1`", "`D4`", "`D5`", "`D7`"):
        require(needs, token)
    if saved:
        require(needs, "`beta.md`")
    for token in ("`D3`", "`D6`"):
        forbid(needs, token)
        forbid(finished, token)
        require(deferred, token)
    forbid(progress, "`D3`")

    open_pr = "https://github.com/example/project/pull/120"
    merged_pr = "https://github.com/example/project/pull/119"
    require(progress, open_pr)
    require(progress, "`t-builder`")
    forbid(finished, open_pr)

    if saved:
        require(finished, merged_pr)
        forbid(progress, merged_pr)
    return errors


def _bullet_item(section_text, marker, *, at_start=False):
    lines = section_text.splitlines()
    for index, line in enumerate(lines):
        if line.startswith("- ") and marker in line and (not at_start or line.startswith(f"- {marker}")):
            end = index + 1
            while end < len(lines) and not lines[end].startswith("- ") and not lines[end].startswith("### "):
                end += 1
            return "\n".join(lines[index:end])
    raise AssertionError(f"missing bullet containing {marker}")


def _feature_map_row(feature_map, scenario):
    rows = [line for line in feature_map.splitlines() if line.startswith(f"| `{scenario}`")]
    if len(rows) != 1:
        raise AssertionError(f"expected one feature-map row for {scenario}, found {len(rows)}")
    cells = [cell.strip() for cell in rows[0].strip().strip("|").split("|")]
    if len(cells) != 4:
        raise AssertionError(f"feature-map row for {scenario} has {len(cells)} cells")
    return cells


def _instruction_errors(resume, factory, operations):
    errors = []
    try:
        catchup = _markdown_section(resume, "Catch-up and status")
    except AssertionError as exc:
        return [str(exc)]

    positions = []
    missing = []
    for heading in SECTION_HEADINGS:
        position = catchup.find(f"`{heading}`")
        if position < 0:
            position = catchup.find(heading)
        positions.append(position)
        if position < 0:
            missing.append(heading)
    if missing:
        errors.append(f"section headings missing: {missing!r}")
    elif positions != sorted(positions):
        errors.append(f"section headings out of order: {positions!r}")

    try:
        _markdown_section(factory, "Operator catch-up and status")
    except AssertionError as exc:
        errors.append(str(exc))
    if "../../sum-resume/SKILL.md#catch-up-and-status" not in operations:
        errors.append("factory operations catch-up link missing")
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

    def test_fixture_separates_note_identities(self):
        fixture = _markdown_section(self.evidence, "Saved-recap walkthrough fixture")
        alpha_schema = _bullet_item(fixture, "`alpha.md`", at_start=True)
        beta_schema = _bullet_item(fixture, "`beta.md`", at_start=True)
        self.assertNotEqual(alpha_schema, beta_schema)
        self.assertNotRegex(beta_schema, r"`D[1-7]`")
        for decision in ("D1", "D3", "D4", "D5", "D6", "D7"):
            item = _bullet_item(fixture, f"`{decision}`")
            self.assertIn("`alpha.md`", item)
            self.assertNotIn("`beta.md`", item)

    def test_saved_walkthrough_section_placement(self):
        self.assertEqual([], _placement_errors(self.saved_sections, saved=True))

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

    def test_feature_map_rows_use_structured_modes_and_references(self):
        contract = _feature_map_row(self.feature_map, "native.catchup-contract")
        live = _feature_map_row(self.feature_map, "native.catchup-live")

        self.assertEqual("`native.catchup-contract`", contract[0])
        self.assertEqual("automated: tests/test_native_catchup.py", contract[2])
        self.assertIn("tests/test_native_catchup.py", contract[3])
        self.assertTrue(
            any(
                path in contract[3]
                for path in ("docs/verification/issue-393.md", "../verification/issue-393.md")
            ),
            contract[3],
        )
        self.assertIn("`native.catchup-live`", contract[3])

        self.assertEqual("`native.catchup-live`", live[0])
        self.assertTrue(live[2].startswith("manual:"), live[2])
        self.assertIn("docs/verification/issue-393.md", live[2])
        self.assertIn("not-run", live[3])


if __name__ == "__main__":
    unittest.main()
