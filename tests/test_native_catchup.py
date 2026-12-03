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


def _fence_open(line):
    match = re.match(r"^ {0,3}(`{3,}|~{3,})(.*)$", line)
    if not match:
        return None
    marker = match.group(1)
    return marker[0], len(marker), match.group(2).strip()


def _fence_close(line, fence):
    match = re.match(r"^ {0,3}(`{3,}|~{3,})\s*$", line)
    return bool(match and match.group(1)[0] == fence[0] and len(match.group(1)) >= fence[1])


def _indented_code_line(line):
    return line.startswith("    ") or line.startswith("\t")


def _html_block_start(line):
    match = re.match(r"^ {0,3}(<.*)$", line)
    if not match:
        return None
    text = match.group(1)
    lower = text.lower()
    embedded = re.match(r"^<(script|pre|textarea|style)(?=[\s>])", lower)
    if embedded:
        return re.compile(rf"</{embedded.group(1)}\s*>", re.I), False
    if lower.startswith("<!--"):
        return re.compile(r"-->"), False
    if lower.startswith("<?"):
        return re.compile(r"\?>"), False
    if lower.startswith("<![cdata["):
        return re.compile(r"\]\]>"), False
    if re.match(r"^<![A-Z]", text):
        return re.compile(r">"), False
    block_tags = (
        "address|article|aside|base|basefont|blockquote|body|caption|center|col|colgroup|dd|"
        "details|dialog|dir|div|dl|dt|fieldset|figcaption|figure|footer|form|frame|frameset|"
        "h[1-6]|head|header|hr|html|iframe|legend|li|link|main|menu|menuitem|nav|noframes|"
        "ol|optgroup|option|p|param|search|section|summary|table|tbody|td|tfoot|th|thead|"
        "title|tr|track|ul"
    )
    if re.match(rf"^</?(?:{block_tags})(?=[\s/>]|$)", lower):
        return None, True
    if re.match(r"^</?[A-Za-z][A-Za-z0-9-]*(?:\s+[^<>]*)?/?>\s*$", text):
        return None, True
    return None


def _markdown_views(text):
    visible_lines = []
    fence = None
    commented = False
    for line in text.splitlines(keepends=True):
        newline = "\n" if line.endswith("\n") else ""
        body = line[:-1] if newline else line
        if fence:
            visible_lines.append(line)
            if _fence_close(body, fence):
                fence = None
            continue
        visible = []
        index = 0
        while index < len(body):
            if commented:
                end = body.find("-->", index)
                if end < 0:
                    visible.append(" " * (len(body) - index))
                    index = len(body)
                else:
                    visible.append(" " * (end + 3 - index))
                    index = end + 3
                    commented = False
            else:
                start = body.find("<!--", index)
                if start < 0:
                    visible.append(body[index:])
                    break
                visible.append(body[index:start])
                end = body.find("-->", start + 4)
                if end < 0:
                    visible.append(" " * (len(body) - start))
                    commented = True
                    break
                visible.append(" " * (end + 3 - start))
                index = end + 3
        visible_body = "".join(visible)
        visible_lines.append(visible_body + newline)
        opened = _fence_open(visible_body)
        if opened:
            fence = opened[:2]
    visible_text = "".join(visible_lines)

    structure_lines = []
    fence = None
    html = None
    in_indented_code = False
    previous_blank = True
    for line in visible_text.splitlines(keepends=True):
        newline = "\n" if line.endswith("\n") else ""
        body = line[:-1] if newline else line
        blanked = " " * len(body) + newline
        if fence:
            structure_lines.append(blanked)
            if _fence_close(body, fence):
                fence = None
            previous_blank = not body.strip()
            continue
        if html:
            structure_lines.append(blanked)
            end_pattern, end_at_blank = html
            if end_pattern:
                if end_pattern.search(body):
                    html = None
            elif end_at_blank and not body.strip():
                html = None
            previous_blank = not body.strip()
            continue
        if re.match(r"^ {0,3}>", body):
            structure_lines.append(blanked)
            previous_blank = not body.strip()
            continue
        if in_indented_code:
            if not body.strip() or _indented_code_line(body):
                structure_lines.append(blanked)
                previous_blank = not body.strip()
                continue
            in_indented_code = False
        if previous_blank and body.strip() and _indented_code_line(body):
            in_indented_code = True
            structure_lines.append(blanked)
            previous_blank = False
            continue
        opened_html = _html_block_start(body)
        if opened_html:
            structure_lines.append(blanked)
            end_pattern, _ = opened_html
            html = None if end_pattern and end_pattern.search(body) else opened_html
            previous_blank = not body.strip()
            continue
        opened = _fence_open(body)
        if opened:
            fence = opened[:2]
        structure_lines.append(line)
        previous_blank = not body.strip()
    return visible_text, "".join(structure_lines)


def _markdown_section(text, heading):
    visible, structure = _markdown_views(text)
    match = re.search(rf"^## {re.escape(heading)}\n(.*?)(?=^## |\Z)", structure, re.M | re.S)
    if not match:
        raise AssertionError(f"missing section {heading}")
    return visible[match.start(1):match.end(1)]


def _fenced_blocks(text, language="markdown"):
    visible, _ = _markdown_views(text)
    blocks = []
    fence = None
    current = []
    for line in visible.splitlines():
        if fence:
            if _fence_close(line, fence):
                blocks.append("\n".join(current))
                fence = None
                current = []
            else:
                current.append(line)
        else:
            opened = _fence_open(line)
            if opened and opened[2] == language:
                fence = opened[:2]
                current = []
    return blocks


def _markdown_links(text):
    _, structure = _markdown_views(text)
    return re.findall(r"(?<!!)\[[^]\n]+\]\(([^)\s]+)(?:\s+[^)]*)?\)", structure)


def _plain_heading(title):
    title = re.sub(r"\[([^]]+)\]\([^)]*\)", r"\1", title)
    return title.replace("`", "").strip()


def _anchors(text):
    _, structure = _markdown_views(text)
    anchors = set()
    counts = {}
    for match in re.finditer(r"^#{1,6}\s+(.+?)\s*#*$", structure, re.M):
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


def _top_level_bullets(text):
    bullets = []
    current = None

    def finish():
        nonlocal current
        if current is not None:
            bullets.append("\n".join(current).rstrip())
            current = None

    for line in text.splitlines():
        if line.startswith("- "):
            finish()
            current = [line]
        elif current is not None:
            if line.startswith((" ", "\t")) or not line.strip():
                current.append(line)
            else:
                finish()
    finish()
    return bullets


def _fixture_bullets(section_text):
    _, structure = _markdown_views(section_text)
    return _top_level_bullets(structure)


def _bullet_item(section_text, marker):
    for bullet in _top_level_bullets(section_text):
        if marker in bullet:
            return bullet
    raise AssertionError(f"missing bullet containing {marker}")


def _feature_map_row(feature_map, scenario):
    _, structure = _markdown_views(feature_map)
    rows = [line for line in structure.splitlines() if line.startswith(f"| `{scenario}`")]
    if len(rows) != 1:
        raise AssertionError(f"expected one feature-map row for {scenario}, found {len(rows)}")
    cells = [cell.strip() for cell in rows[0].strip().strip("|").split("|")]
    if len(cells) != 4:
        raise AssertionError(f"feature-map row for {scenario} has {len(cells)} cells")
    return cells


def _list_item_label(item):
    label = item.strip()
    match = re.match(r"^(?:`([^`]+)`|\*\*([^*]+)\*\*)(?:\s*:\s*.*|\s+—\s+.*)?$", label)
    if match:
        return (match.group(1) or match.group(2)).strip()
    label = re.sub(r"\s+—\s+.*$", "", label)
    return re.sub(r":\s*.*$", "", label).strip()


def _raw_markdown_section(text, heading):
    _, structure = _markdown_views(text)
    match = re.search(rf"^## {re.escape(heading)}\n(.*?)(?=^## |\Z)", structure, re.M | re.S)
    if not match:
        raise AssertionError(f"missing section {heading}")
    return text[match.start(1):match.end(1)]


def _excluded_markdown_lines(text):
    excluded = []
    fence = None
    html = None
    in_indented_code = False
    previous_blank = True
    for body in text.splitlines():
        is_excluded = False
        if fence:
            is_excluded = True
            if _fence_close(body, fence):
                fence = None
        elif html:
            is_excluded = True
            end_pattern, end_at_blank = html
            if end_pattern:
                if end_pattern.search(body):
                    html = None
            elif end_at_blank and not body.strip():
                html = None
        elif re.match(r"^ {0,3}>", body):
            is_excluded = True
        elif in_indented_code and (not body.strip() or _indented_code_line(body)):
            is_excluded = True
        else:
            in_indented_code = False
            if previous_blank and body.strip() and _indented_code_line(body):
                in_indented_code = True
                is_excluded = True
            else:
                opened_html = _html_block_start(body)
                if opened_html:
                    is_excluded = True
                    end_pattern, _ = opened_html
                    html = None if end_pattern and end_pattern.search(body) else opened_html
                else:
                    opened = _fence_open(body)
                    if opened:
                        fence = opened[:2]
                        is_excluded = True
        excluded.append(is_excluded)
        previous_blank = not body.strip()
    return excluded


def _column_after(text, column):
    for character in text:
        if character == "\t":
            column += 4 - column % 4
        else:
            column += 1
    return column


def _list_item_match(line):
    match = re.match(r"^( {0,3})(?:(\d{1,9})([.)])|([-+*]))([ \t]+)(.+?)\s*$", line)
    if not match:
        return None
    indent = len(match.group(1))
    if match.group(2):
        marker_end = indent + len(match.group(2)) + 1
        marker = ("ordered", match.group(3))
    else:
        marker_end = indent + 1
        marker = ("bullet", match.group(4))
    padding_end = _column_after(match.group(5), marker_end)
    content_col = marker_end + 1 if padding_end - marker_end >= 5 else padding_end
    return indent, marker, content_col, match.group(6)


def _list_blocks(text):
    visible, _ = _markdown_views(text)
    lines = visible.splitlines()
    excluded = _excluded_markdown_lines(text)
    blocks = []
    current = []
    delimiter = None
    active_content_col = None

    def finish():
        nonlocal current, delimiter, active_content_col
        if current:
            blocks.append(current)
            current = []
        delimiter = None
        active_content_col = None

    for line, is_excluded in zip(lines, excluded):
        if is_excluded:
            finish()
            continue
        if not line.strip():
            continue
        item = _list_item_match(line)
        if item and active_content_col is not None and item[0] >= active_content_col:
            continue
        if item:
            _, marker, content_col, label = item
            if delimiter != marker:
                finish()
                delimiter = marker
            current.append(_list_item_label(label))
            active_content_col = content_col
            continue
        indent = _column_after(line[: len(line) - len(line.lstrip(" \t"))], 0)
        if active_content_col is not None and indent >= active_content_col:
            continue
        finish()
    finish()
    return blocks


def _instruction_errors(resume, factory, operations):
    errors = []
    try:
        catchup = _raw_markdown_section(resume, "Catch-up and status")
    except AssertionError as exc:
        return [str(exc)]

    blocks = _list_blocks(catchup)
    if SECTION_HEADINGS not in blocks:
        errors.append(f"section headings are not an exact ordered list block: {blocks!r}")
    if "../sum-resume/SKILL.md#catch-up-and-status" not in factory:
        errors.append("factory catch-up link missing")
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

    def test_hidden_old_heading_lists_are_rejected(self):
        old_list = "\n".join(
            [
                "1. `Needs your decision`",
                "2. `Finished`",
                "3. `In progress`",
                "4. `Next / deferred`",
            ]
        )
        wrong_list = old_list.replace("`Next / deferred`", "`Upcoming work`")

        def fixture(content):
            return "## Catch-up and status\n\n" + content + "\n"

        hidden_cases = {
            "HTML comment": f"<!--\n{old_list}\n-->",
            "backtick fence": f"```markdown\n{old_list}\n```",
            "tilde fence": f"~~~markdown\n{old_list}\n~~~",
            "indented backtick fence": f"   ```markdown\n{old_list}\n   ```",
            "indented tilde fence": f"   ~~~markdown\n{old_list}\n   ~~~",
            "space-indented code": "    " + old_list.replace("\n", "\n    "),
            "tab-indented code": "\t" + old_list.replace("\n", "\n\t"),
            "blockquote": "> " + old_list.replace("\n", "\n> "),
            "preformatted HTML": f"<pre>\n{old_list}\n</pre>",
        }
        for name, hidden in hidden_cases.items():
            with self.subTest(name):
                mutated = fixture(wrong_list + "\n\n" + hidden)
                errors = _instruction_errors(mutated, self.factory, self.operations)
                self.assertTrue(any("section headings" in error for error in errors), errors)

        split_list = old_list.replace("3. `In progress`", "> split\n\n3. `In progress`")
        with self.subTest("split list"):
            errors = _instruction_errors(fixture(split_list), self.factory, self.operations)
            self.assertTrue(any("section headings" in error for error in errors), errors)

        nested_list = "- reference\n  " + old_list.replace("\n", "\n  ") + "\n\n" + wrong_list
        for name, nested in {
            "nested list": nested_list,
            "nested list after blank": nested_list.replace("- reference\n", "- reference\n\n", 1),
        }.items():
            with self.subTest(name):
                errors = _instruction_errors(fixture(nested), self.factory, self.operations)
                self.assertTrue(any("section headings" in error for error in errors), errors)

    def test_equivalent_top_level_heading_lists_are_accepted(self):
        headings = [
            "`Needs your decision`",
            "`Finished`",
            "`In progress`",
            "`Next / deferred`",
        ]

        def fixture(items):
            return "## Catch-up and status\n\n" + "\n".join(items) + "\n"

        cases = {}
        for indent in (0, 2, 3):
            prefix = " " * indent
            cases[f"ordered dot indent {indent}"] = [
                f"{prefix}{number}. {label}" for number, label in enumerate(headings, 1)
            ]
        cases["ordered parenthesis"] = [f"{number}) {label}" for number, label in enumerate(headings, 1)]
        for marker in ("-", "+", "*"):
            cases[f"unordered {marker}"] = [f"{marker} {label}" for label in headings]

        for name, items in cases.items():
            with self.subTest(name):
                self.assertEqual([], _instruction_errors(fixture(items), self.factory, self.operations))

    def test_fixture_separates_note_identities(self):
        fixture = _markdown_section(self.evidence, "Saved-recap walkthrough fixture")
        bullets = _fixture_bullets(fixture)
        alpha_bullets = [bullet for bullet in bullets if "`alpha.md`" in bullet]
        beta_bullets = [bullet for bullet in bullets if "`beta.md`" in bullet]
        decision_id = re.compile(r"`D[1-7]`")

        self.assertTrue(alpha_bullets, "missing fixture bullet containing `alpha.md`")
        self.assertTrue(beta_bullets, "missing fixture bullet containing `beta.md`")
        for bullet in beta_bullets:
            self.assertIsNone(decision_id.search(bullet), bullet)
        for bullet in bullets:
            if decision_id.search(bullet):
                self.assertFalse("`alpha.md`" in bullet and "`beta.md`" in bullet, bullet)
        for decision in ("D1", "D3", "D4", "D5", "D6", "D7"):
            marker = f"`{decision}`"
            matches = [bullet for bullet in bullets if marker in bullet]
            self.assertTrue(matches, f"missing fixture bullet containing {marker}")
            for bullet in matches:
                self.assertIn("`alpha.md`", bullet)
                self.assertNotIn("`beta.md`", bullet)

    def test_saved_walkthrough_section_placement(self):
        self.assertEqual([], _placement_errors(self.saved_sections, saved=True))

    def test_current_walkthrough_section_placement(self):
        self.assertEqual([], _placement_errors(self.current_sections, saved=False))

    def test_wrong_section_placement_is_rejected(self):
        sections = dict(self.saved_sections)
        next_text = sections["Next / deferred"]
        d3_item = _bullet_item(next_text, "`D3`")
        sections["Next / deferred"] = next_text.replace(d3_item, "", 1)
        sections["Needs your decision"] = sections["Needs your decision"].rstrip() + "\n" + d3_item + "\n"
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
        self.assertRegex(contract[3], r"\[[^]]+\]\(\.\./verification/issue-393\.md(?:#[^)]+)?\)")

        self.assertEqual("`native.catchup-live`", live[0])
        self.assertTrue(live[2].startswith("manual:"), live[2])
        self.assertIn("docs/verification/issue-393.md", live[2])


if __name__ == "__main__":
    unittest.main()
