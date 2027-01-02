from pathlib import Path
import re
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[1]
HOUSE_RULES = "compound-packs/house-rules/development.md"
GRANDFATHERED_MJS = frozenset({
    "tools/verify/skills/evidence/scripts/evidence_browser.mjs",
    "web/src/lib/links.mjs",
    "web/src/lib/site-path.mjs",
    "web/test/site-path.test.mjs",
})
MJS_SKIP_DIRS = {".git", "node_modules", ".artifacts"}
MJS_SKIP_ROOT = "projects"
HTML_COMMENT = re.compile(r"<!--.*?-->", re.DOTALL)
MARKDOWN_LINK = re.compile(
    r"(?<!!)(?<!\\)(?:\\\\)*\[(?:\\.|[^\]\n])*?(?<!\\)(?:\\\\)*\]"
    r"\(([^)\s]+)(?:\s+\"[^\"]*\")?\)"
)
NEGATION = re.compile(
    r"\b(?:do not|don't|never|must not|avoid(?:ing)?|prohibit(?:s|ed|ing)?|forbid(?:s|den|ding)?|refrain from)\b"
)
POSITIVE_ACTION = re.compile(
    r"\b(?:use|add|define|standardize|standardise|make|keep|choose|prefer|write|author|create|configure|support|run|place|put|default|require|must)\b"
)
TYPESCRIPT_ACTION = re.compile(
    r"(?:\b(?:use|choose|prefer|author|create|define|standardize|standardise|make|require|support)\s+(?:on\s+|as\s+|to\s+)?typescript\b"
    r"|\buse\s+typescript\b"
    r"|\bdefault(?:s|ed|ing)?\s+to\s+typescript\b"
    r"|\bmake\s+typescript\s+(?:the\s+)?default\b"
    r"|\btypescript\s+(?:is|as|remains|stays)\s+(?:the\s+)?default\b"
    r"|\bwrite\b[^.]*\bin\s+typescript\b)"
)
JAVASCRIPT_ACTION = re.compile(
    r"(?:\b(?:use|choose|prefer|author|create|define|standardize|standardise|make|require|support)\s+(?:on\s+|as\s+|to\s+)?javascript\b"
    r"|\buse\s+javascript\b"
    r"|\bdefault(?:s|ed|ing)?\s+to\s+javascript\b"
    r"|\bjavascript\s+(?:is|as|remains|stays)\s+(?:the\s+)?default\b)"
)
JAVASCRIPT_WRITE_ACTION = re.compile(r"\bwrite\b[^.]*\bin\s+javascript\b")
MJS_PROHIBITION_ACTION = re.compile(
    r"(?:\b(?:do not|don't|never|must not)\s+"
    r"(?:add|write|create|introduce|author)\s+"
    r"(?:(?:any|new|additional|more|other|hand-written)\s+){0,3}`?\.mjs\b`?"
    r"|\b(?:avoid|avoids|avoiding|forbid|forbids|forbidding|prohibit|prohibits|prohibiting)\s+"
    r"(?:adding|writing|creating|introducing|authoring)\s+"
    r"(?:(?:any|new|additional|more|other|hand-written)\s+){0,3}`?\.mjs\b`?"
    r"|\bno\s+(?:(?:new|additional|more|other|hand-written)\s+){1,3}`?\.mjs\b`?)"
)
MJS_DOUBLE_NEGATION = re.compile(
    r"\b(?:do not|don't|never|must not)\s+(?:prohibit|forbid|ban|bar|block|prevent|disallow|stop|avoid)\b"
)
APPROVAL_GATE = re.compile(
    r"(?:\b(?:ask|obtain|get|seek|secure|need|needs|require|requires)\b[^.\n]{0,40}\b(?:approval|authorization|permission)\b"
    r"|\b(?:approval|authorization|permission)\b[^.\n]{0,25}\b(?:before|needed|required|necessary|mandatory)\b"
    r"|\bunless\b[^.\n]{0,40}\b(?:approved|authorized|permitted)\b"
    r"|\bonly\b[^.\n]{0,25}\b(?:with|after|following)\b[^.\n]{0,25}\b(?:approval|authorization|permission)\b"
    r"|\bonly\b[^.\n]{0,25}\b(?:approved|authorized|permitted)\b)"
)
APPROVAL_WAIVER = re.compile(
    r"(?:\b(?:do not|don't|never)\s+(?:need|require|obtain|get|seek|secure)\b[^.\n]{0,50}\b(?:approval|authorization|permission)\b"
    r"|\b(?:do not|don't|never)\s+ask\b[^.\n]{0,50}\b(?:approval|authorization|permission)\b"
    r"|\bno\s+(?:explicit\s+|separate\s+)?(?:approval|authorization|permission)\s+(?:is\s+)?(?:needed|required|necessary)\b"
    r"|\b(?:explicit\s+|separate\s+)?(?:approval|authorization|permission)\s+is\s+(?:not|never)\s+(?:needed|required|necessary)\b"
    r"|\bwithout\s+(?:needing|requiring|obtaining|getting|seeking|securing)\s+(?:explicit\s+|separate\s+)?(?:approval|authorization|permission)\b"
    r"|\bmay\s+(?:be\s+)?(?:edit|edited|change|changed|modify|modified)[^.\n]{0,60}\bwithout\s+(?:explicit\s+|separate\s+)?(?:approval|authorization|permission)\b)"
)
WITHOUT_APPROVAL = re.compile(r"\bwithout\s+(?:approval|authorization|permission)\b")
PROHIBITED_EDIT = re.compile(
    r"\b(?:do not|don't|never|must not)\s+"
    r"(?:edit|edits|editing|change|changes|changing|modify|modifying|touch|touching|migrate|migrating)\b"
)
EDIT_WORD = re.compile(
    r"\b(?:edits?|editing|edited|changes?|changing|changed|modifications?|modify|modifying|modified|touch|touching|touched|migrate|migrating|migration)\b"
)

DEVELOPMENT_POLICY = """Use an existing mise task for repository commands.
If the command needs a new entry point, add a file task under `mise-tasks/`.
Do not create one-off scripts.
Keep reusable implementation code and tests with the code they support.
Use TypeScript for new code you would otherwise write in JavaScript, including scripts, tests, and tooling.
Do not add hand-written `.mjs` files.
Use the repository's supported TypeScript runtime and type-checking workflow.
"""

WEBSITE_POLICY = """Use TypeScript for new JavaScript-family code and do not add hand-written `.mjs` files.
Existing `.mjs` files do not need proactive migration.
"""

MISE_COMMAND_LINE = "Use an existing mise task for repository commands."
MISE_FILE_TASK_LINE = "If the command needs a new entry point, add a file task under `mise-tasks/`."
ONE_OFF_SCRIPT_LINE = "Do not create one-off scripts."
TYPESCRIPT_LINE = "Use TypeScript for new code you would otherwise write in JavaScript, including scripts, tests, and tooling."
TYPESCRIPT_TOOLING_LINE = "Use the repository's supported TypeScript runtime and type-checking workflow."
MIGRATION_LINE = "Existing `.mjs` files do not need proactive migration."


def handwritten_mjs_files(root=ROOT):
    found = set()
    for path in root.rglob("*.mjs"):
        relative = path.relative_to(root)
        if any(part in MJS_SKIP_DIRS for part in relative.parts):
            continue
        # The root projects/ directory holds repositories sum-projects cloned or created, not Sum source.
        if relative.parts[0] == MJS_SKIP_ROOT:
            continue
        if path.is_symlink():
            continue
        if any((root.joinpath(*relative.parts[:index])).is_symlink() for index in range(1, len(relative.parts))):
            continue
        found.add(relative.as_posix())
    return found


def strip_fenced_code_blocks(text):
    output = []
    fence_char = None
    fence_length = 0
    for line in text.splitlines(keepends=True):
        content = line.rstrip("\r\n")
        if fence_char is None:
            opening = re.match(r"^ {0,3}(`{3,}|~{3,})", content)
            if opening:
                fence = opening.group(1)
                fence_char = fence[0]
                fence_length = len(fence)
                continue
            output.append(line)
            continue
        closing = re.match(r"^ {0,3}(`{3,}|~{3,})\s*$", content)
        if closing and closing.group(1)[0] == fence_char and len(closing.group(1)) >= fence_length:
            fence_char = None
            fence_length = 0
    return "".join(output)


def markdown_indent(line):
    column = 0
    for character in line:
        if character == " ":
            column += 1
        elif character == "\t":
            column += 4 - (column % 4)
        else:
            break
    return column


def whitespace_columns(text, column=0):
    for character in text:
        if character == " ":
            column += 1
        elif character == "\t":
            column += 4 - (column % 4)
    return column


def list_marker(line):
    return re.match(r"^([ \t]*)([-+*]|\d{1,9}[.)])([ \t]+)", line)


def strip_indented_code_blocks(text):
    output = []
    in_code = False
    code_threshold = 4
    at_block_start = True
    list_indents = []
    for line in text.splitlines(keepends=True):
        content = line.rstrip("\r\n")
        blank = not content.strip()
        indent = markdown_indent(content)
        if in_code:
            if blank or indent >= code_threshold:
                continue
            in_code = False
        if blank:
            output.append(line)
            at_block_start = True
            continue
        marker = list_marker(content)
        if marker:
            marker_indent = whitespace_columns(marker.group(1))
            while list_indents and marker_indent < list_indents[-1]:
                list_indents.pop()
            container_indent = list_indents[-1] if list_indents else 0
            nested_in_list = bool(list_indents) and container_indent <= marker_indent < container_indent + 4
            if marker_indent < 4 or nested_in_list:
                padding_start = marker_indent + len(marker.group(2))
                content_indent = whitespace_columns(marker.group(3), padding_start)
                if content_indent not in list_indents:
                    list_indents.append(content_indent)
                output.append(line)
                at_block_start = False
                continue
        while list_indents and indent < list_indents[-1]:
            list_indents.pop()
        container_indent = list_indents[-1] if list_indents and indent >= list_indents[-1] else 0
        block_threshold = container_indent + 4
        if indent >= block_threshold and at_block_start:
            in_code = True
            code_threshold = block_threshold
            continue
        output.append(line)
        at_block_start = False
    return "".join(output)


def find_closing_backticks(text, start, ticks):
    position = start
    while True:
        position = text.find("`", position)
        if position == -1:
            return None
        end = position
        while end < len(text) and text[end] == "`":
            end += 1
        if end - position == len(ticks):
            return position
        position = end


def transform_inline_code_spans(text, transform):
    pieces = []
    index = 0
    while index < len(text):
        if text[index] != "`":
            next_tick = text.find("`", index)
            if next_tick == -1:
                pieces.append(text[index:])
                break
            pieces.append(text[index:next_tick])
            index = next_tick
            continue
        end_ticks = index
        while end_ticks < len(text) and text[end_ticks] == "`":
            end_ticks += 1
        ticks = text[index:end_ticks]
        closing = find_closing_backticks(text, end_ticks, ticks)
        if closing is None:
            pieces.append(ticks)
            index = end_ticks
            continue
        pieces.append(transform(text[end_ticks:closing]))
        index = closing + len(ticks)
    return "".join(pieces)


def strip_inline_code_spans(text):
    return transform_inline_code_spans(text, lambda _content: "")


def unwrap_inline_code_spans(text):
    return transform_inline_code_spans(text, lambda content: content)


def visible_markdown(text, *, strip_inline=False):
    active = strip_indented_code_blocks(strip_fenced_code_blocks(HTML_COMMENT.sub("", text)))
    if strip_inline:
        return strip_inline_code_spans(active)
    return unwrap_inline_code_spans(active)


def markdown_link_targets(text):
    return [match.group(1) for match in MARKDOWN_LINK.finditer(visible_markdown(text, strip_inline=True))]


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


def policy_clauses(text):
    clauses = []
    for line in visible_markdown(text).splitlines():
        normalized = " ".join(line.lower().split())
        if not normalized:
            continue
        parts = re.split(r"\s+and\s+(?=(?:do not|never|must not)\b)", normalized)
        clauses.extend(part for part in (part.strip() for part in parts) if part)
    return clauses


def is_negated(clause):
    return bool(NEGATION.search(clause))


def is_positive_requirement(clause):
    return not is_negated(clause) and bool(POSITIVE_ACTION.search(clause))


def contains_all(clause, *patterns):
    return all(re.search(pattern, clause) for pattern in patterns)


def has_mise_repository_command_standard(text):
    return any(
        is_positive_requirement(clause)
        and contains_all(clause, r"\bmise tasks?\b", r"\brepository commands?\b")
        for clause in policy_clauses(text)
    )


def has_mise_file_task_requirement(text):
    return any(
        is_positive_requirement(clause)
        and contains_all(clause, r"\bfile tasks?\b", re.escape("mise-tasks/"))
        for clause in policy_clauses(text)
    )


def has_one_off_script_prohibition(text):
    return any(
        is_negated(clause) and contains_all(clause, r"\bone-off scripts?\b")
        for clause in policy_clauses(text)
    )


def has_reusable_implementation_guidance(text):
    return any(
        is_positive_requirement(clause)
        and contains_all(clause, r"\breusable implementation code\b", r"\btests\b")
        for clause in policy_clauses(text)
    )


def selects_javascript(clause):
    if JAVASCRIPT_ACTION.search(clause):
        return True
    write_match = JAVASCRIPT_WRITE_ACTION.search(clause)
    return bool(write_match and "otherwise" not in clause[: write_match.start()])


def has_typescript_default(text):
    return any(
        is_positive_requirement(clause)
        and TYPESCRIPT_ACTION.search(clause)
        and not selects_javascript(clause)
        and contains_all(clause, r"\btypescript\b", r"\bnew\b", r"\bjavascript(?:-family)?\b", r"\bcode\b")
        for clause in policy_clauses(text)
    )


def has_handwritten_mjs_prohibition(text):
    return any(
        MJS_PROHIBITION_ACTION.search(clause)
        and not MJS_DOUBLE_NEGATION.search(clause)
        and contains_all(clause, re.escape(".mjs"), r"\bhand-written\b")
        for clause in policy_clauses(text)
    )


def has_typescript_tooling_support(text):
    return any(
        is_positive_requirement(clause)
        and contains_all(
            clause,
            r"\btypescript\b",
            r"\bruntime\b",
            r"\btype-checking\b",
            r"\b(?:supported|support|workflow|tooling)\b",
        )
        for clause in policy_clauses(text)
    )


def clause_has_approval_gate(clause):
    if APPROVAL_WAIVER.search(clause):
        return False
    if APPROVAL_GATE.search(clause):
        return True
    return bool(WITHOUT_APPROVAL.search(clause) and PROHIBITED_EDIT.search(clause))


def has_mjs_edit_approval_gate(text):
    return any(
        ".mjs" in clause and clause_has_approval_gate(clause) and EDIT_WORD.search(clause)
        for clause in policy_clauses(text)
    )


def replace_required(text, old, new):
    if old not in text:
        raise ValueError(f"required text missing: {old}")
    return text.replace(old, new)


class HouseRulesTest(unittest.TestCase):
    def test_visible_markdown_link_helper_ignores_html_comments(self):
        text = "<!--\n[hidden](compound-packs/house-rules/development.md)\n-->\n[shown](visible.md)"
        self.assertEqual(markdown_link_targets(text), ["visible.md"])
        hidden_only = "<!-- [hidden](compound-packs/house-rules/development.md) -->"
        self.assertEqual(markdown_link_targets(hidden_only), [])

    def test_visible_markdown_link_helper_ignores_inline_code_and_fences(self):
        hidden_cases = (
            "`[hidden](compound-packs/house-rules/development.md)`",
            "``[hidden](compound-packs/house-rules/development.md)``",
            "```markdown\n[hidden](compound-packs/house-rules/development.md)\n```",
            "~~~markdown\n[hidden](compound-packs/house-rules/development.md)\n~~~",
        )
        for hidden in hidden_cases:
            with self.subTest(hidden=hidden):
                self.assertEqual(markdown_link_targets(hidden), [])
                self.assertEqual(markdown_link_targets(hidden + "\n[shown](visible.md)"), ["visible.md"])

    def test_visible_markdown_link_helper_ignores_indented_code_and_escaped_links(self):
        indented = "Before.\n\n    [hidden](compound-packs/house-rules/development.md)\n\nAfter."
        self.assertEqual(markdown_link_targets(indented), [])
        self.assertEqual(markdown_link_targets(indented + "\n[shown](visible.md)"), ["visible.md"])

        escaped = r"\[hidden](compound-packs/house-rules/development.md)"
        self.assertEqual(markdown_link_targets(escaped), [])
        self.assertEqual(markdown_link_targets(escaped + "\n[shown](visible.md)"), ["visible.md"])

        list_continuation = "- item\n\n    [shown](visible.md)\n"
        self.assertEqual(markdown_link_targets(list_continuation), ["visible.md"])

        list_code = "- Example.\n\n      [hidden](compound-packs/house-rules/development.md)\n"
        self.assertEqual(markdown_link_targets(list_code), [])
        list_paragraph = "- Example.\n\n    [shown](visible.md)\n"
        self.assertEqual(markdown_link_targets(list_paragraph), ["visible.md"])

    def test_mise_file_tasks_are_the_command_standard(self):
        text = (ROOT / HOUSE_RULES).read_text()
        self.assertTrue(has_mise_repository_command_standard(text))
        self.assertTrue(has_mise_file_task_requirement(text))
        self.assertTrue(has_one_off_script_prohibition(text))
        self.assertTrue(has_reusable_implementation_guidance(text))

    def test_repository_commands_live_under_mise_tasks(self):
        scripts = ROOT / "scripts"
        self.assertFalse(
            scripts.exists(),
            "repository command entry points belong in mise-tasks/, not scripts/",
        )
        for name in ("build-sum-verify-release", "fixture-git-env"):
            task = ROOT / "mise-tasks" / name
            self.assertTrue(
                task.is_file(),
                f"missing mise file task {task.relative_to(ROOT)}; do not recreate scripts/",
            )

    def test_typescript_is_the_javascript_family_default(self):
        text = (ROOT / HOUSE_RULES).read_text()
        self.assertTrue(has_typescript_default(text))
        self.assertTrue(has_handwritten_mjs_prohibition(text))
        self.assertTrue(has_typescript_tooling_support(text))

    def test_handwritten_mjs_files_stay_at_the_grandfathered_set(self):
        found = handwritten_mjs_files()
        extra = sorted(found - GRANDFATHERED_MJS)
        missing = sorted(GRANDFATHERED_MJS - found)
        self.assertEqual(
            extra,
            [],
            "new hand-written .mjs files are not allowed; use TypeScript: " + ", ".join(extra),
        )
        self.assertEqual(
            missing,
            [],
            "a grandfathered .mjs path disappeared; update GRANDFATHERED_MJS in the same change after migrating it to TypeScript: " + ", ".join(missing),
        )

    def test_handwritten_mjs_scan_skips_only_the_root_projects_directory(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            for relative in ("projects/billing/example.mjs", "projects/billing/projects/nested.mjs",
                             "docs/projects/example.mjs", "web/projects/billing/example.mjs", "tools/new.mjs", "projects.mjs"):
                (root / relative).parent.mkdir(parents=True, exist_ok=True)
                (root / relative).write_text("export {};\n")
            self.assertEqual(handwritten_mjs_files(root), {
                "docs/projects/example.mjs",
                "web/projects/billing/example.mjs",
                "tools/new.mjs",
                "projects.mjs",
            })

    def test_policy_predicates_reject_reversed_requirements(self):
        reversed_mise = replace_required(
            DEVELOPMENT_POLICY,
            MISE_COMMAND_LINE,
            "Avoid using mise tasks for repository commands.",
        )
        reversed_mise = replace_required(
            reversed_mise,
            MISE_FILE_TASK_LINE,
            "Do not add a file task under `mise-tasks/`.",
        )
        self.assertFalse(has_mise_repository_command_standard(reversed_mise))
        self.assertFalse(has_mise_file_task_requirement(reversed_mise))

        reversed_typescript = replace_required(
            DEVELOPMENT_POLICY,
            TYPESCRIPT_LINE,
            "Never use TypeScript for new code.",
        )
        self.assertFalse(has_typescript_default(reversed_typescript))

    def test_typescript_predicates_bind_actions_to_subjects(self):
        reversed_typescript = replace_required(
            DEVELOPMENT_POLICY,
            TYPESCRIPT_LINE,
            "Use JavaScript for new code you would otherwise write in TypeScript, including scripts, tests, and tooling.",
        )
        self.assertFalse(has_typescript_default(reversed_typescript))

        double_negation = replace_required(
            DEVELOPMENT_POLICY,
            "Do not add hand-written `.mjs` files.",
            "Do not prohibit adding hand-written `.mjs` files.",
        )
        self.assertFalse(has_handwritten_mjs_prohibition(double_negation))

        conditional_permission = replace_required(
            DEVELOPMENT_POLICY,
            "Do not add hand-written `.mjs` files.",
            "If no new tooling is needed, you may add hand-written `.mjs` files.",
        )
        self.assertFalse(has_handwritten_mjs_prohibition(conditional_permission))

        explicit_permission = replace_required(
            DEVELOPMENT_POLICY,
            "Do not add hand-written `.mjs` files.",
            "Contributors are allowed to add hand-written `.mjs` files.",
        )
        self.assertFalse(has_handwritten_mjs_prohibition(explicit_permission))

    def test_policy_predicates_reject_hidden_requirements(self):
        hidden_command = replace_required(
            DEVELOPMENT_POLICY,
            MISE_COMMAND_LINE,
            f"<!-- {MISE_COMMAND_LINE} -->",
        )
        self.assertFalse(has_mise_repository_command_standard(hidden_command))

        hidden_typescript = replace_required(
            DEVELOPMENT_POLICY,
            TYPESCRIPT_LINE,
            f"<!-- {TYPESCRIPT_LINE} -->",
        )
        self.assertFalse(has_typescript_default(hidden_typescript))

        fenced_file_task = replace_required(
            DEVELOPMENT_POLICY,
            MISE_FILE_TASK_LINE,
            f"```markdown\n{MISE_FILE_TASK_LINE}\n```",
        )
        self.assertFalse(has_mise_file_task_requirement(fenced_file_task))

        fenced_typescript = replace_required(
            DEVELOPMENT_POLICY,
            TYPESCRIPT_LINE,
            f"```markdown\n{TYPESCRIPT_LINE}\n```",
        )
        self.assertFalse(has_typescript_default(fenced_typescript))

    def test_policy_predicates_require_typescript_tooling_support(self):
        missing_tooling = replace_required(DEVELOPMENT_POLICY, TYPESCRIPT_TOOLING_LINE + "\n", "")
        self.assertFalse(has_typescript_tooling_support(missing_tooling))

        reversed_tooling = replace_required(
            DEVELOPMENT_POLICY,
            TYPESCRIPT_TOOLING_LINE,
            "Do not use the repository's supported TypeScript runtime and type-checking workflow.",
        )
        self.assertFalse(has_typescript_tooling_support(reversed_tooling))

    def test_one_off_script_prohibition_accepts_harmless_paraphrase(self):
        paraphrase = replace_required(DEVELOPMENT_POLICY, ONE_OFF_SCRIPT_LINE, "Never write one-off scripts.")
        self.assertTrue(has_one_off_script_prohibition(paraphrase))

    def test_website_policy_rejects_mjs_edit_approval_gates(self):
        self.assertFalse(has_mjs_edit_approval_gate(WEBSITE_POLICY))

        explicit_gate = WEBSITE_POLICY + "Obtain explicit approval before editing existing `.mjs` files.\n"
        self.assertTrue(has_mjs_edit_approval_gate(explicit_gate))

        approver_gate = WEBSITE_POLICY + "Ask a maintainer for approval before editing existing `.mjs` files.\n"
        self.assertTrue(has_mjs_edit_approval_gate(approver_gate))

        conditional_gate = replace_required(
            WEBSITE_POLICY,
            MIGRATION_LINE,
            "Existing `.mjs` files may be edited unless separately approved.",
        )
        self.assertTrue(has_mjs_edit_approval_gate(conditional_gate))

        may_only_gate = replace_required(
            WEBSITE_POLICY,
            MIGRATION_LINE,
            "Existing `.mjs` files may only be edited with explicit approval.",
        )
        self.assertTrue(has_mjs_edit_approval_gate(may_only_gate))

        without_approval_gate = replace_required(
            WEBSITE_POLICY,
            MIGRATION_LINE,
            "Do not edit existing `.mjs` files without approval.",
        )
        self.assertTrue(has_mjs_edit_approval_gate(without_approval_gate))

        explicit_waiver = replace_required(
            WEBSITE_POLICY,
            MIGRATION_LINE,
            "You do not need approval before editing existing `.mjs` files.",
        )
        self.assertFalse(has_mjs_edit_approval_gate(explicit_waiver))

    def test_repository_workers_load_house_rules(self):
        expected = (ROOT / HOUSE_RULES).resolve()
        for relative in ("AGENTS.md", "skills/sum-develop/SKILL.md"):
            self.assertIn(expected, resolved_local_markdown_links(relative), relative)

    def test_website_instructions_keep_typescript_default_without_mjs_gate(self):
        text = (ROOT / "web/AGENTS.md").read_text()
        self.assertTrue(has_typescript_default(text))
        self.assertTrue(has_handwritten_mjs_prohibition(text))
        self.assertFalse(has_mjs_edit_approval_gate(text))

    def test_harness_entrypoints_remain_agents_symlinks(self):
        for relative in ("CLAUDE.md", "GEMINI.md"):
            path = ROOT / relative
            self.assertTrue(path.is_symlink(), relative)
            self.assertEqual(path.resolve(), ROOT / "AGENTS.md", relative)


if __name__ == "__main__":
    unittest.main()
