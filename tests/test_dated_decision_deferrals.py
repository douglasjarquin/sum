import os
import re
import tempfile
import unicodedata
import unittest
from dataclasses import dataclass, replace
from datetime import date, datetime, timezone
from pathlib import Path
from zoneinfo import ZoneInfo, ZoneInfoNotFoundError

ROOT = Path(__file__).resolve().parents[1]
UTC = timezone.utc
DISPOSITIONS = {"open", "answered", "applied", "withdrawn", "resolved"}
PRESENTATIONS = {"none", "pending", "presented", "uncertain"}
CURRENT_HEADER = (
    "Decision ID", "Question", "Actual answer and source", "Disposition",
    "Application evidence", "Deferral instruction and source", "Revisit date",
    "Timezone", "Deferral reason", "Deferral occurrence", "Presentation state",
    "Presentation evidence",
)
LEGACY_HEADER = (
    "Question", "Actual answer and source", "Open / answered / applied",
    "Application evidence",
)
EVIDENCE_ENTRY = re.compile(r"O([1-9]\d*)[ \t]+(pending|presented|uncertain|absent):[ \t]*(.+)")


@dataclass(frozen=True)
class Decision:
    decision_id: str
    question: str
    answer: str = ""
    disposition: str = "open"
    application: str = ""
    instruction: str = ""
    revisit: str = ""
    timezone_name: str = ""
    reason: str = ""
    occurrence: int = 0
    presentation: str = "none"
    evidence: str = ""
    occurrence_raw: str = ""


@dataclass(frozen=True)
class LegacyDecision:
    question: str
    answer: str
    disposition: str
    application: str


@dataclass(frozen=True)
class EvidenceEntry:
    occurrence: int
    state: str
    locator: str


@dataclass(frozen=True)
class MarkdownLine:
    text: str
    start: int
    end: int
    ending: str


@dataclass(frozen=True)
class DecisionTableScan:
    lines: tuple
    header: tuple
    heading_index: int
    header_index: int
    row_start: int
    row_end: int
    rows: tuple
    section_end: int
    line_spans: tuple
    table_start: int
    table_end: int


def valid_calendar_date(value):
    if not re.fullmatch(r"\d{4}-\d{2}-\d{2}", value):
        return None
    try:
        return date.fromisoformat(value)
    except ValueError:
        return None


def valid_timezone(value):
    try:
        return ZoneInfo(value)
    except (ZoneInfoNotFoundError, ValueError):
        return None


def escape_cell(value):
    return (str(value).replace("\\", "\\\\").replace("\n", "\\n")
            .replace("\r", "\\r").replace("\t", "\\t").replace("|", "\\|"))


def unescape_cell(value):
    escapes = {"\\": "\\", "|": "|", "n": "\n", "r": "\r", "t": "\t"}
    recovered = []
    index = 0
    while index < len(value):
        if value[index] == "\\" and index + 1 < len(value) and value[index + 1] in escapes:
            recovered.append(escapes[value[index + 1]])
            index += 2
        else:
            recovered.append(value[index])
            index += 1
    return "".join(recovered)


def unescape_legacy_cell(value):
    return value.replace("\\|", "|")


def strip_legacy_table_padding(value):
    return value.strip(" \t")


def strip_table_padding(value):
    if value.startswith(" "):
        value = value[1:]
    if value.endswith(" "):
        value = value[:-1]
    return value


def split_table_cells(line):
    parts = []
    cell = []
    escaped = False
    for char in line.strip():
        if escaped:
            cell.append("\\")
            cell.append(char)
            escaped = False
        elif char == "\\":
            escaped = True
        elif char == "|":
            parts.append("".join(cell))
            cell = []
        else:
            cell.append(char)
    if escaped:
        cell.append("\\")
    parts.append("".join(cell))
    if len(parts) < 3 or parts[0].strip() or parts[-1].strip():
        raise ValueError("decision row is corrupt or unreadable")
    return [strip_table_padding(part) for part in parts[1:-1]]


def split_table_line(line):
    return [unescape_cell(part) for part in split_table_cells(line)]


def split_legacy_table_cells(line):
    parts = []
    cell = []
    index = 0
    text = line.strip()
    while index < len(text):
        if text[index] == "\\" and index + 1 < len(text) and text[index + 1] == "|":
            cell.append("\\|")
            index += 2
        elif text[index] == "|":
            parts.append("".join(cell))
            cell = []
            index += 1
        else:
            cell.append(text[index])
            index += 1
    parts.append("".join(cell))
    if len(parts) < 3 or parts[0].strip() or parts[-1].strip():
        raise ValueError("decision row is corrupt or unreadable")
    return [strip_legacy_table_padding(part) for part in parts[1:-1]]


def split_legacy_table_line(line):
    return [unescape_legacy_cell(part) for part in split_legacy_table_cells(line)]


def render_table_row(values):
    return "| " + " | ".join(escape_cell(value) for value in values) + " |"


def render_decisions_note(decisions):
    lines = ["# Task", "", "## Decisions", "", render_table_row(CURRENT_HEADER),
             render_table_row(["---"] * len(CURRENT_HEADER))]
    lines.extend(render_row(decision) for decision in decisions)
    return "\n".join(lines) + "\n"


def render_row(decision):
    values = [decision.decision_id, decision.question, decision.answer, decision.disposition,
              decision.application, decision.instruction, decision.revisit,
              decision.timezone_name, decision.reason,
              decision.occurrence_raw or str(decision.occurrence),
              decision.presentation, decision.evidence]
    return render_table_row(values)


def parse_occurrence(value):
    if re.fullmatch(r"\d+", value or "0"):
        return int(value or "0"), ""
    return 0, value


def parse_row(line):
    cells = split_table_line(line)
    if len(cells) != 12:
        raise ValueError("decision row is corrupt or unreadable")
    occurrence, occurrence_raw = parse_occurrence(cells[9])
    return Decision(decision_id=cells[0], question=cells[1], answer=cells[2], disposition=cells[3],
                    application=cells[4], instruction=cells[5], revisit=cells[6],
                    timezone_name=cells[7], reason=cells[8], occurrence=occurrence,
                    presentation=cells[10] or "none", evidence=cells[11], occurrence_raw=occurrence_raw)


def parse_legacy_row(line):
    cells = split_legacy_table_line(line)
    if len(cells) != 4:
        raise ValueError("legacy decision row is corrupt or unreadable")
    return LegacyDecision(question=cells[0], answer=cells[1], disposition=cells[2], application=cells[3])


def split_markdown_lines(text):
    spans = []
    start = 0
    index = 0
    while index < len(text):
        if text[index] not in "\r\n":
            index += 1
            continue
        content_end = index
        if text[index] == "\r" and index + 1 < len(text) and text[index + 1] == "\n":
            end = index + 2
        else:
            end = index + 1
        spans.append(MarkdownLine(text=text[start:content_end], start=start, end=end,
                                  ending=text[content_end:end]))
        start = end
        index = end
    if start < len(text):
        spans.append(MarkdownLine(text=text[start:], start=start, end=len(text), ending=""))
    return tuple(spans)


def scan_decisions_table(markdown):
    line_spans = split_markdown_lines(markdown)
    lines = [span.text for span in line_spans]
    for heading_index, line in enumerate(lines):
        if line.strip() != "## Decisions":
            continue
        section_end = len(lines)
        for index in range(heading_index + 1, len(lines)):
            if lines[index].strip().startswith("## "):
                section_end = index
                break
        for header_index in range(heading_index + 1, section_end):
            stripped = lines[header_index].strip()
            if not stripped.startswith("|"):
                continue
            current_header = tuple(split_table_line(lines[header_index]))
            legacy_header = tuple(split_legacy_table_line(lines[header_index]))
            if header_index + 1 >= section_end:
                raise ValueError("decision table is corrupt or unreadable")
            if current_header == CURRENT_HEADER:
                header = current_header
                delimiter = split_table_line(lines[header_index + 1])
            elif legacy_header == LEGACY_HEADER:
                header = legacy_header
                delimiter = split_legacy_table_line(lines[header_index + 1])
            else:
                header = current_header
                delimiter = split_table_line(lines[header_index + 1])
            if len(delimiter) != len(header) or any(not re.fullmatch(r":?-{3,}:?", cell) for cell in delimiter):
                raise ValueError("decision table is corrupt or unreadable")
            row_start = header_index + 2
            row_end = row_start
            rows = []
            while row_end < section_end and lines[row_end].strip().startswith("|"):
                rows.append(lines[row_end])
                row_end += 1
            table_start = line_spans[header_index].start
            table_end = line_spans[row_end - 1].end
            return DecisionTableScan(lines=tuple(lines), header=header, heading_index=heading_index,
                                     header_index=header_index, row_start=row_start, row_end=row_end,
                                     rows=tuple(rows), section_end=section_end,
                                     line_spans=line_spans, table_start=table_start, table_end=table_end)
    raise ValueError("decision table is corrupt or unreadable")


def validate_complete_decisions_section(scan):
    for line in scan.lines[scan.heading_index + 1:scan.header_index]:
        if line.strip():
            raise ValueError("decision table is corrupt or unreadable")
    for line in scan.lines[scan.row_end:scan.section_end]:
        if line.strip():
            raise ValueError("decision table is corrupt or unreadable")


def migrate_decisions_table(markdown):
    scan = scan_decisions_table(markdown)
    validate_complete_decisions_section(scan)
    if scan.header == CURRENT_HEADER:
        for row in scan.rows:
            parse_row(row)
        return markdown
    if scan.header != LEGACY_HEADER:
        raise ValueError("decision table has an unsupported schema")
    legacy_rows = [parse_legacy_row(row) for row in scan.rows]
    migrated = [
        Decision(decision_id=f"D{index}", question=row.question, answer=row.answer,
                 disposition=row.disposition, application=row.application)
        for index, row in enumerate(legacy_rows, start=1)
    ]
    replacement = [render_table_row(CURRENT_HEADER), render_table_row(["---"] * len(CURRENT_HEADER))]
    replacement.extend(render_row(decision) for decision in migrated)
    table_line_ending = scan.line_spans[scan.header_index].ending or "\n"
    terminal_ending = scan.line_spans[scan.row_end - 1].ending
    replacement_text = table_line_ending.join(replacement) + terminal_ending
    return markdown[:scan.table_start] + replacement_text + markdown[scan.table_end:]


def read_note_file(path):
    return Path(path).read_bytes().decode("utf-8")


def write_note_file(path, content):
    Path(path).write_bytes(content.encode("utf-8"))


def replace_text_atomically(path, content):
    target = Path(path)
    temporary = target.with_name(target.name + ".replacement")
    write_note_file(temporary, content)
    os.replace(temporary, target)


def migrate_note_file(path):
    original = read_note_file(path)
    migrated = migrate_decisions_table(original)
    replace_text_atomically(path, migrated)
    return migrated


def parse_decisions(markdown):
    scan = scan_decisions_table(markdown)
    validate_complete_decisions_section(scan)
    if scan.header != CURRENT_HEADER:
        raise ValueError("decision table has not been migrated")
    return [parse_row(row) for row in scan.rows]


def escape_evidence_locator(locator):
    text = str(locator)
    leading_spaces = len(text) - len(text.lstrip(" "))
    trailing_spaces = len(text) - len(text.rstrip(" "))
    trailing_start = len(text) - trailing_spaces
    escaped = []
    for index, char in enumerate(text):
        if char == "\\":
            escaped.append("\\\\")
        elif char == ";":
            escaped.append("\\;")
        elif char == "\n":
            escaped.append("\\n")
        elif char == "\r":
            escaped.append("\\r")
        elif char == "\t":
            escaped.append("\\t")
        elif char == " ":
            if index < leading_spaces or index >= trailing_start:
                escaped.append("\\s")
            else:
                escaped.append(char)
        elif char.isspace() or unicodedata.category(char).startswith("C"):
            codepoint = ord(char)
            if codepoint <= 0xFFFF:
                escaped.append(f"\\u{codepoint:04X}")
            else:
                escaped.append(f"\\U{codepoint:08X}")
        else:
            escaped.append(char)
    return "".join(escaped)


def unescape_evidence_locator(value):
    escapes = {"\\": "\\", ";": ";", "s": " ", "t": "\t", "n": "\n", "r": "\r"}
    recovered = []
    index = 0
    while index < len(value):
        if value[index] != "\\" or index + 1 >= len(value):
            recovered.append(value[index])
            index += 1
            continue
        marker = value[index + 1]
        if marker in escapes:
            recovered.append(escapes[marker])
            index += 2
        elif (marker in {"u", "U"}
              and re.fullmatch(r"[0-9A-Fa-f]{%d}" % (4 if marker == "u" else 8),
                               value[index + 2:index + (6 if marker == "u" else 10)])):
            width = 4 if marker == "u" else 8
            digits = value[index + 2:index + 2 + width]
            codepoint = int(digits, 16)
            if codepoint <= 0x10FFFF:
                recovered.append(chr(codepoint))
                index += 2 + width
            else:
                recovered.append(value[index])
                index += 1
        else:
            recovered.append(value[index])
            index += 1
    return "".join(recovered)


def split_evidence_text(evidence):
    parts = []
    current = []
    index = 0
    while index < len(evidence):
        if evidence[index] == "\\" and index + 1 < len(evidence) and evidence[index + 1] in {"\\", ";"}:
            current.append(evidence[index:index + 2])
            index += 2
        elif evidence[index] == ";":
            parts.append("".join(current))
            current = []
            index += 1
        else:
            current.append(evidence[index])
            index += 1
    parts.append("".join(current))
    return parts


def parse_evidence_record(evidence):
    items = []
    for raw in split_evidence_text(evidence):
        text = raw.strip(" \t")
        if not text:
            continue
        match = EVIDENCE_ENTRY.fullmatch(text)
        if match:
            items.append(EvidenceEntry(
                occurrence=int(match.group(1)), state=match.group(2),
                locator=unescape_evidence_locator(match.group(3).strip(" \t"))))
        else:
            items.append(text)
    return items


def evidence_entry_text(entry):
    return f"O{entry.occurrence} {entry.state}: {escape_evidence_locator(entry.locator)}"


def serialize_evidence_record(items):
    return "; ".join(
        evidence_entry_text(item) if isinstance(item, EvidenceEntry) else item
        for item in items
    )


def evidence_entries(decision):
    return [
        (item.occurrence, item.state, item.locator)
        for item in parse_evidence_record(decision.evidence)
        if isinstance(item, EvidenceEntry)
    ]


def occurrence_evidence(decision, state):
    return [
        locator for occurrence, entry_state, locator in evidence_entries(decision)
        if occurrence == decision.occurrence and entry_state == state and locator
    ]


def unresolved_uncertain_evidence(decision):
    settled = set(occurrence_evidence(decision, "presented")) | set(occurrence_evidence(decision, "absent"))
    return [
        locator for locator in occurrence_evidence(decision, "uncertain")
        if locator not in settled
    ]


def has_conflicting_presentation_evidence(decision):
    presented = set(occurrence_evidence(decision, "presented"))
    absent = set(occurrence_evidence(decision, "absent"))
    return bool(presented & absent)


def append_evidence(existing, entry):
    return existing + "; " + entry if existing else entry


def occurrence_entry(decision, state, locator):
    return f"O{decision.occurrence} {state}: {escape_evidence_locator(locator)}"


def validate_evidence_locator_round_trip(decision, locator):
    rendered = occurrence_entry(decision, "uncertain", locator)
    expected = EvidenceEntry(decision.occurrence, "uncertain", str(locator))
    if parse_evidence_record(rendered) != [expected]:
        raise ValueError("presentation evidence locator does not round-trip losslessly")


def validate_new_attempt_locator(decision, locator):
    normalized = str(locator)
    recorded = [
        entry_locator for occurrence, _, entry_locator in evidence_entries(decision)
        if occurrence == decision.occurrence
    ]
    if normalized in recorded:
        raise ValueError("presentation attempt locator is already recorded for this occurrence")
    validate_evidence_locator_round_trip(decision, normalized)
    return normalized


def begin_presentation(decision, locator):
    if decision.presentation != "pending" or decision.occurrence < 1:
        raise ValueError("only an active pending occurrence can begin presentation")
    if occurrence_evidence(decision, "presented"):
        raise ValueError("current occurrence already has confirmed presentation evidence")
    if unresolved_uncertain_evidence(decision):
        raise ValueError("current occurrence has unresolved presentation evidence")
    locator = validate_new_attempt_locator(decision, locator)
    entry = occurrence_entry(decision, "uncertain", locator)
    return replace(decision, presentation="uncertain", evidence=append_evidence(decision.evidence, entry))


def confirm_presentation(decision, locator):
    if decision.presentation != "uncertain":
        raise ValueError("only an uncertain occurrence can be confirmed through the presentation lifecycle")
    if locator not in occurrence_evidence(decision, "uncertain"):
        raise ValueError("confirmed presentation must use the recorded occurrence evidence locator")
    entry = occurrence_entry(decision, "presented", locator)
    return replace(decision, presentation="presented", evidence=append_evidence(decision.evidence, entry))


def confirmed(decision, evidence):
    return confirm_presentation(begin_presentation(decision, evidence), evidence)


def reconcile_uncertain(decision, evidence_outcomes):
    if decision.presentation != "uncertain":
        return decision
    attempts = occurrence_evidence(decision, "uncertain")
    if not attempts:
        return decision
    for locator in attempts:
        if evidence_outcomes.get(locator) == "visible":
            return confirm_presentation(decision, locator)
    if all(evidence_outcomes.get(locator) == "absent" for locator in attempts):
        items = []
        for item in parse_evidence_record(decision.evidence):
            if (isinstance(item, EvidenceEntry) and item.occurrence == decision.occurrence
                    and item.state == "uncertain" and item.locator in attempts):
                items.append(replace(item, state="absent"))
            else:
                items.append(item)
        return replace(decision, presentation="pending", evidence=serialize_evidence_record(items))
    return decision


def defects(decision):
    if not re.fullmatch(r"D[1-9]\d*", decision.decision_id):
        return ["corrupt-decision-id"]
    if decision.disposition not in DISPOSITIONS:
        return ["corrupt-disposition"]
    if decision.presentation not in PRESENTATIONS:
        return ["corrupt-presentation-state"]
    dated = any((decision.revisit, decision.timezone_name, decision.occurrence,
                 decision.occurrence_raw, decision.presentation not in {"", "none"}))
    if not dated:
        return []
    found = []
    if decision.occurrence_raw:
        found.append("malformed-occurrence")
    elif decision.occurrence < 1:
        found.append("corrupt-occurrence")
    if decision.presentation == "none":
        found.append("corrupt-occurrence-presentation")
    if not decision.revisit:
        found.append("missing-date")
    revisit = valid_calendar_date(decision.revisit)
    if decision.revisit and revisit is None:
        found.append("invalid-date")
    if revisit is not None and not decision.timezone_name:
        found.append("missing-timezone")
    elif decision.timezone_name and valid_timezone(decision.timezone_name) is None:
        found.append("invalid-timezone")
    if (decision.presentation == "uncertain" and not occurrence_evidence(decision, "uncertain")
            and not has_conflicting_presentation_evidence(decision)):
        found.append("missing-uncertain-evidence")
    return found


def evaluate(decisions, instant):
    result = {
        "reminders": [], "deferred": [], "pending_inventory": [],
        "application_work": [], "attention": [], "uncertain": [],
        "authority_effects": [],
    }
    counts = {}
    for decision in decisions:
        counts[decision.decision_id] = counts.get(decision.decision_id, 0) + 1
    for decision in decisions:
        duplicate = counts[decision.decision_id] > 1
        problems = defects(decision)
        if duplicate:
            problems = ["duplicate-decision-id"] + problems
        if decision.disposition == "open":
            result["pending_inventory"].append(decision)
        if decision.disposition == "answered":
            result["application_work"].append(decision)
        if problems:
            result["attention"].append((decision, problems))
            continue
        active = bool(decision.occurrence)
        if not active or decision.disposition != "open" or not decision.revisit:
            continue
        zone = valid_timezone(decision.timezone_name)
        revisit = valid_calendar_date(decision.revisit)
        if zone is None or revisit is None:
            result["attention"].append((decision, ["invalid-deferral"]))
            continue
        local_today = instant.astimezone(zone).date()
        if local_today < revisit:
            result["deferred"].append(decision)
        elif has_conflicting_presentation_evidence(decision):
            result["attention"].append((decision, ["conflicting-evidence"]))
        elif decision.presentation == "pending":
            if occurrence_evidence(decision, "presented"):
                result["attention"].append((decision, ["stale-pending-presented"]))
            elif unresolved_uncertain_evidence(decision):
                result["attention"].append((decision, ["stale-pending-unresolved-uncertain"]))
            else:
                result["reminders"].append(decision)
        elif decision.presentation == "presented":
            if not occurrence_evidence(decision, "presented"):
                result["attention"].append((decision, ["unconfirmed-current-presentation"]))
        elif decision.presentation == "uncertain":
            result["uncertain"].append(decision)
    return result


def redate(decision, instruction, revisit, timezone_name, reason):
    return replace(decision, instruction=instruction, revisit=revisit,
                   timezone_name=timezone_name, reason=reason,
                   occurrence=decision.occurrence + 1, presentation="pending", occurrence_raw="")


def at(year, month, day, hour=0, minute=0):
    return datetime(year, month, day, hour, minute, tzinfo=UTC)


class DatedDecisionDeferralTest(unittest.TestCase):
    def read(self, path):
        return (ROOT / path).read_text()

    def decision(self, **changes):
        values = {
            "decision_id": "D1", "question": "Ship the migration?",
            "instruction": "user: \"revisit Monday\"",
            "revisit": "2026-03-09", "timezone_name": "America/New_York",
            "reason": "waiting for operations input", "occurrence": 1,
            "presentation": "pending",
        }
        return Decision(**(values | changes))

    def test_template_extends_existing_decision_record_without_replacing_answer_facts(self):
        template = self.read("templates/task.md")
        self.assertIn("details in Decisions", template)
        header = next(line.text for line in split_markdown_lines(template) if line.text.startswith("| Decision ID |"))
        self.assertEqual([cell.strip() for cell in header.split("|")[1:-1]], list(CURRENT_HEADER))
        self.assertIn("presentation metadata only; they never replace", template)
        self.assertIn("atomically upgrade the whole table", template)
        self.assertEqual(parse_decisions(template), [])
        contract = self.read("docs/decision-deferrals.md")
        self.assertIn("formed as `D` followed by a positive decimal integer", contract)
        checkpoint = template.split("## Goal and authority", 1)[0]
        for token in ("Revisit date", "Presentation state", "Deferral occurrence"):
            self.assertNotIn(token, checkpoint)

    def test_future_deferral_round_trips_through_task_note_row_across_restart(self):
        decision = self.decision(instruction='user: "revisit Monday"', reason="operations input due Monday")
        reloaded = parse_row(render_row(decision))
        self.assertEqual(reloaded, decision)
        self.assertEqual(evaluate([reloaded], at(2026, 3, 8, 23, 59))["reminders"], [])
        self.assertEqual(evaluate([reloaded], at(2026, 3, 8, 23, 59))["deferred"], [decision])
        self.assertEqual(reloaded.question, "Ship the migration?")

    def test_future_decision_is_deferred_and_due_decision_surfaces_its_question(self):
        decision = self.decision()
        before = evaluate([decision], at(2026, 3, 8, 23, 59))
        self.assertEqual(before["reminders"], [])
        self.assertEqual(before["deferred"], [decision])
        self.assertEqual(before["pending_inventory"], [decision])

        due = evaluate([decision], at(2026, 3, 9, 4, 0))
        self.assertEqual(due["reminders"], [decision])
        self.assertEqual(due["reminders"][0].question, "Ship the migration?")
        self.assertEqual(due["deferred"], [])

    def test_recorded_timezone_not_utc_controls_calendar_eligibility(self):
        decision = self.decision()
        self.assertEqual(evaluate([decision], at(2026, 3, 9, 1, 0))["reminders"], [])
        self.assertEqual(evaluate([decision], at(2026, 3, 9, 4, 0))["reminders"], [decision])
        utc_decision = self.decision(timezone_name="UTC")
        self.assertEqual(evaluate([utc_decision], at(2026, 3, 9, 1, 0))["reminders"], [utc_decision])

    def test_date_only_eligibility_survives_spring_forward_and_both_fall_back_folds(self):
        spring = self.decision(revisit="2026-03-08")
        fall = self.decision(revisit="2026-11-01")
        self.assertEqual(evaluate([spring], at(2026, 3, 8, 7, 30))["reminders"], [spring])
        self.assertEqual(evaluate([fall], at(2026, 11, 1, 5, 30))["reminders"], [fall])
        new_york = ZoneInfo("America/New_York")
        for fold in (0, 1):
            repeated_0130 = datetime(2026, 11, 1, 1, 30, tzinfo=new_york, fold=fold)
            self.assertEqual(evaluate([fall], repeated_0130)["reminders"], [fall])

    def test_confirmed_presentation_suppresses_duplicate_across_restarts_but_inventory_remains(self):
        decision = self.decision()
        first = evaluate([decision], at(2026, 3, 9, 5))
        self.assertEqual(first["reminders"], [decision])
        shown = confirmed(decision, "pass-2026-03-09 transcript")
        persisted = render_decisions_note([shown])
        reloaded = parse_decisions(persisted)[0]
        self.assertEqual(reloaded, shown)
        for instant in (at(2026, 3, 9, 6), at(2026, 3, 10, 4), at(2026, 3, 11, 4)):
            repeated = evaluate([reloaded], instant)
            self.assertEqual(repeated["reminders"], [])
            self.assertEqual(repeated["attention"], [])
            self.assertEqual(repeated["pending_inventory"], [reloaded])
            self.assertEqual(repeated["deferred"], [])

    def test_conflicting_evidence_surfaces_reconciliation_without_duplicate_or_loss(self):
        conflicted = replace(
            self.decision(),
            presentation="presented",
            evidence="O1 presented: same-pass; O1 absent: same-pass",
        )
        reloaded = parse_decisions(render_decisions_note([conflicted]))[0]
        result = evaluate([reloaded], at(2026, 3, 9, 5))
        self.assertEqual(result["reminders"], [])
        self.assertEqual(result["attention"], [(reloaded, ["conflicting-evidence"])])
        self.assertEqual(reloaded.evidence, "O1 presented: same-pass; O1 absent: same-pass")

    def test_conflicting_evidence_fails_closed_in_every_due_presentation_state(self):
        cases = (
            ("pending", "O1 presented: shared-pass; O1 absent: shared-pass"),
            ("uncertain", "O1 uncertain: retry-pass; O1 presented: shared-pass; O1 absent: shared-pass"),
            ("presented", "O1 presented: shared-pass; O1 absent: shared-pass"),
        )
        for state, evidence in cases:
            with self.subTest(state=state):
                conflicted = replace(self.decision(), presentation=state, evidence=evidence)
                with tempfile.TemporaryDirectory() as directory:
                    note_path = Path(directory) / "task.md"
                    write_note_file(note_path, render_decisions_note([conflicted]))
                    reloaded = parse_decisions(read_note_file(note_path))[0]
                result = evaluate([reloaded], at(2026, 3, 9, 5))
                self.assertEqual(result["reminders"], [])
                self.assertEqual(result["uncertain"], [])
                self.assertEqual(result["attention"], [(reloaded, ["conflicting-evidence"])])
                self.assertEqual(reloaded.evidence, evidence)

    def test_uncertain_conflicting_evidence_emits_conflict_before_missing_uncertain_validation(self):
        evidence = "O1 presented: shared-pass; O1 absent: shared-pass"
        conflicted = replace(self.decision(), presentation="uncertain", evidence=evidence)
        with tempfile.TemporaryDirectory() as directory:
            note_path = Path(directory) / "task.md"
            write_note_file(note_path, render_decisions_note([conflicted]))
            reloaded = parse_decisions(read_note_file(note_path))[0]
        result = evaluate([reloaded], at(2026, 3, 9, 5))
        self.assertEqual(result["reminders"], [])
        self.assertEqual(result["uncertain"], [])
        self.assertEqual(result["attention"], [(reloaded, ["conflicting-evidence"])])
        self.assertEqual(result["pending_inventory"], [reloaded])
        self.assertEqual(reloaded.evidence, evidence)

    def test_stale_pending_presented_evidence_requires_reconciliation_and_blocks_duplicate_attempt(self):
        stale = replace(self.decision(), presentation="pending", evidence="O1 presented: original-output")
        with tempfile.TemporaryDirectory() as directory:
            note_path = Path(directory) / "task.md"
            write_note_file(note_path, render_decisions_note([stale]))
            reloaded = parse_decisions(read_note_file(note_path))[0]
            before_writer = read_note_file(note_path)
            result = evaluate([reloaded], at(2026, 3, 9, 5))
            self.assertEqual(result["reminders"], [])
            self.assertEqual(result["attention"], [(reloaded, ["stale-pending-presented"])])
            self.assertEqual(result["pending_inventory"], [reloaded])
            with self.assertRaisesRegex(ValueError, "confirmed presentation"):
                begin_presentation(reloaded, "duplicate-output")
            self.assertEqual(read_note_file(note_path), before_writer)

    def test_stale_pending_unresolved_uncertain_evidence_requires_reconciliation(self):
        stale = replace(self.decision(), presentation="pending", evidence="O1 uncertain: interrupted-output")
        with tempfile.TemporaryDirectory() as directory:
            note_path = Path(directory) / "task.md"
            write_note_file(note_path, render_decisions_note([stale]))
            reloaded = parse_decisions(read_note_file(note_path))[0]
            before_writer = read_note_file(note_path)
            result = evaluate([reloaded], at(2026, 3, 9, 5))
            self.assertEqual(result["reminders"], [])
            self.assertEqual(result["uncertain"], [])
            self.assertEqual(result["attention"], [(reloaded, ["stale-pending-unresolved-uncertain"])])
            self.assertEqual(result["pending_inventory"], [reloaded])
            with self.assertRaisesRegex(ValueError, "unresolved presentation"):
                begin_presentation(reloaded, "fresh-output")
            self.assertEqual(read_note_file(note_path), before_writer)

    def test_pending_with_only_absent_evidence_allows_fresh_retry_with_distinct_locator(self):
        settled = replace(self.decision(), presentation="pending", evidence="O1 absent: pass-1")
        with tempfile.TemporaryDirectory() as directory:
            note_path = Path(directory) / "task.md"
            write_note_file(note_path, render_decisions_note([settled]))
            reloaded = parse_decisions(read_note_file(note_path))[0]
            result = evaluate([reloaded], at(2026, 3, 9, 5))
            self.assertEqual(result["reminders"], [reloaded])
            self.assertEqual(result["attention"], [])
            retry = begin_presentation(reloaded, "pass-2")
        self.assertEqual(retry.presentation, "uncertain")
        self.assertEqual(occurrence_evidence(retry, "uncertain"), ["pass-2"])
        self.assertEqual(occurrence_evidence(retry, "absent"), ["pass-1"])

    def test_distinct_presentation_attempts_do_not_conflict_and_still_suppress_duplicate(self):
        distinct = replace(
            self.decision(),
            presentation="presented",
            evidence="O1 absent: pass-1; O1 presented: pass-2",
        )
        result = evaluate([distinct], at(2026, 3, 9, 5))
        self.assertEqual(result["reminders"], [])
        self.assertEqual(result["attention"], [])

    def test_interrupted_presentation_reconciles_without_duplicate_after_persisted_reload(self):
        decision = self.decision()
        locator = "pass-2026-03-09T050000Z"
        events = []
        prepared = begin_presentation(decision, locator)
        persisted = render_decisions_note([prepared])

        with tempfile.TemporaryDirectory() as directory:
            note_path = Path(directory) / "task.md"
            write_note_file(note_path, persisted)

            def emit_visible_output():
                on_disk = parse_decisions(read_note_file(note_path))[0]
                self.assertEqual(on_disk.presentation, "uncertain")
                self.assertIn(f"O1 uncertain: {locator}", on_disk.evidence)
                events.append("verified-persisted-uncertain-before-output")
                events.append("visible-output")

            emit_visible_output()
            events.append("crash-before-presented-write")
            self.assertEqual(events, [
                "verified-persisted-uncertain-before-output", "visible-output", "crash-before-presented-write",
            ])
            reloaded = parse_decisions(read_note_file(note_path))[0]
        self.assertEqual(reloaded.presentation, "uncertain")
        self.assertIn(f"O1 uncertain: {locator}", reloaded.evidence)
        after_crash = evaluate([reloaded], at(2026, 3, 9, 6))
        self.assertEqual(after_crash["reminders"], [])
        self.assertEqual(after_crash["uncertain"], [reloaded])
        self.assertEqual(after_crash["pending_inventory"], [reloaded])

        inconclusive = reconcile_uncertain(reloaded, {locator: "inconclusive"})
        self.assertEqual(inconclusive.presentation, "uncertain")
        unresolved = evaluate(parse_decisions(render_decisions_note([inconclusive])), at(2026, 3, 9, 7))
        self.assertEqual(unresolved["reminders"], [])
        self.assertEqual(unresolved["uncertain"], [inconclusive])
        self.assertEqual(unresolved["pending_inventory"], [inconclusive])

        recovered = reconcile_uncertain(reloaded, {locator: "visible"})
        self.assertEqual(recovered.presentation, "presented")
        self.assertIn(f"O1 presented: {locator}", recovered.evidence)
        confirmed_reload = parse_decisions(render_decisions_note([recovered]))[0]
        repeated = evaluate([confirmed_reload], at(2026, 3, 10, 4))
        self.assertEqual(repeated["reminders"], [])
        self.assertEqual(repeated["pending_inventory"], [confirmed_reload])

        not_shown = reconcile_uncertain(reloaded, {locator: "absent"})
        self.assertEqual(not_shown.presentation, "pending")
        self.assertIn(f"O1 absent: {locator}", not_shown.evidence)
        self.assertNotIn(f"O1 uncertain: {locator}", not_shown.evidence)
        retry = evaluate(parse_decisions(render_decisions_note([not_shown])), at(2026, 3, 10, 4))
        self.assertEqual(retry["reminders"], [not_shown])

    def test_absent_reconciled_attempt_is_settled_before_later_interrupted_retry(self):
        first_locator = "pass-first-interrupted"
        second_locator = "pass-second-interrupted"
        first = begin_presentation(self.decision(), first_locator)
        with tempfile.TemporaryDirectory() as directory:
            note_path = Path(directory) / "task.md"
            write_note_file(note_path, render_decisions_note([first]))
            interrupted_first = parse_decisions(read_note_file(note_path))[0]
            settled = reconcile_uncertain(interrupted_first, {first_locator: "absent"})
            self.assertEqual(settled.presentation, "pending")
            self.assertIn(f"O1 absent: {first_locator}", settled.evidence)
            self.assertNotIn(f"O1 uncertain: {first_locator}", settled.evidence)

            write_note_file(note_path, render_decisions_note([settled]))
            settled_reload = parse_decisions(read_note_file(note_path))[0]
            retry = begin_presentation(settled_reload, second_locator)
            write_note_file(note_path, render_decisions_note([retry]))
            interrupted_second = parse_decisions(read_note_file(note_path))[0]
            self.assertEqual(interrupted_second.presentation, "uncertain")

            recovered = reconcile_uncertain(interrupted_second, {second_locator: "absent"})
            self.assertEqual(recovered.presentation, "pending")
            self.assertIn(f"O1 absent: {second_locator}", recovered.evidence)
            self.assertEqual(occurrence_evidence(recovered, "uncertain"), [])
            unresolved = evaluate([recovered], at(2026, 3, 10, 4))
            self.assertEqual(unresolved["reminders"], [recovered])

    def test_shared_transcript_retry_requires_and_uses_attempt_specific_locators(self):
        first_locator = "transcript.txt#attempt-1"
        second_locator = "transcript.txt#attempt-2"
        with tempfile.TemporaryDirectory() as directory:
            note_path = Path(directory) / "task.md"
            transcript_path = Path(directory) / "transcript.txt"
            first = begin_presentation(self.decision(), first_locator)
            write_note_file(note_path, render_decisions_note([first]))
            interrupted_first = parse_decisions(read_note_file(note_path))[0]
            settled = reconcile_uncertain(interrupted_first, {first_locator: "absent"})
            write_note_file(note_path, render_decisions_note([settled]))
            settled_reload = parse_decisions(read_note_file(note_path))[0]
            before_rejected_retry = read_note_file(note_path)

            with self.assertRaisesRegex(ValueError, "already recorded"):
                begin_presentation(settled_reload, first_locator)
            self.assertEqual(read_note_file(note_path), before_rejected_retry)
            self.assertFalse(transcript_path.exists())
            self.assertEqual(settled_reload.presentation, "pending")
            self.assertEqual(occurrence_evidence(settled_reload, "absent"), [first_locator])

            retry = begin_presentation(settled_reload, second_locator)
            write_note_file(note_path, render_decisions_note([retry]))
            interrupted_retry = parse_decisions(read_note_file(note_path))[0]
            with transcript_path.open("a") as transcript:
                transcript.write("Ship the migration?\n")
            recovered = reconcile_uncertain(interrupted_retry, {second_locator: "visible"})
            write_note_file(note_path, render_decisions_note([recovered]))
            confirmed_reload = parse_decisions(read_note_file(note_path))[0]
            transcript_text = transcript_path.read_text()

        self.assertEqual(transcript_text, "Ship the migration?\n")
        self.assertEqual(confirmed_reload.presentation, "presented")
        self.assertEqual(occurrence_evidence(confirmed_reload, "presented"), [second_locator])
        self.assertFalse(has_conflicting_presentation_evidence(confirmed_reload))
        repeated = evaluate([confirmed_reload], at(2026, 3, 10, 4))
        self.assertEqual(repeated["reminders"], [])
        self.assertEqual(repeated["attention"], [])
        self.assertEqual(repeated["pending_inventory"], [confirmed_reload])

    def test_uncertain_evidence_with_extra_whitespace_settles_structurally_before_retry(self):
        first_locator = "pass-first-interrupted"
        second_locator = "pass-second-interrupted"
        first = begin_presentation(self.decision(), first_locator)
        first = replace(
            first,
            evidence=first.evidence.replace(
                f"O1 uncertain: {first_locator}", f"O1 uncertain:  {first_locator}", 1,
            ),
        )
        with tempfile.TemporaryDirectory() as directory:
            note_path = Path(directory) / "task.md"
            write_note_file(note_path, render_decisions_note([first]))
            interrupted_first = parse_decisions(read_note_file(note_path))[0]
            self.assertIn(f"O1 uncertain:  {first_locator}", interrupted_first.evidence)
            settled = reconcile_uncertain(interrupted_first, {first_locator: "absent"})
            self.assertEqual(settled.presentation, "pending")
            self.assertEqual(occurrence_evidence(settled, "absent"), [first_locator])
            self.assertEqual(occurrence_evidence(settled, "uncertain"), [])

            write_note_file(note_path, render_decisions_note([settled]))
            settled_reload = parse_decisions(read_note_file(note_path))[0]
            retry = begin_presentation(settled_reload, second_locator)
            write_note_file(note_path, render_decisions_note([retry]))
            interrupted_second = parse_decisions(read_note_file(note_path))[0]
            recovered = reconcile_uncertain(interrupted_second, {second_locator: "absent"})
            self.assertEqual(recovered.presentation, "pending")
            self.assertEqual(occurrence_evidence(recovered, "absent"), [first_locator, second_locator])
            self.assertEqual(occurrence_evidence(recovered, "uncertain"), [])

    def test_semicolon_locator_round_trips_and_reconciles_losslessly(self):
        locator = ".artifacts/evidence/pass;final.txt"
        prepared = begin_presentation(self.decision(), locator)
        persisted = render_decisions_note([prepared])
        with tempfile.TemporaryDirectory() as directory:
            note_path = Path(directory) / "task.md"
            write_note_file(note_path, persisted)
            reloaded = parse_decisions(read_note_file(note_path))[0]
        self.assertEqual(reloaded, prepared)
        self.assertEqual(occurrence_evidence(reloaded, "uncertain"), [locator])

        visible = reconcile_uncertain(reloaded, {locator: "visible"})
        self.assertEqual(visible.presentation, "presented")
        self.assertEqual(occurrence_evidence(visible, "presented"), [locator])
        self.assertEqual(parse_decisions(render_decisions_note([visible]))[0], visible)

        absent = reconcile_uncertain(reloaded, {locator: "absent"})
        self.assertEqual(absent.presentation, "pending")
        self.assertEqual(occurrence_evidence(absent, "absent"), [locator])
        self.assertEqual(occurrence_evidence(absent, "uncertain"), [])
        self.assertEqual(parse_decisions(render_decisions_note([absent]))[0], absent)

    def test_boundary_whitespace_locator_round_trips_and_reconciles_losslessly(self):
        for locator in ("pass transcript.txt ", " pass transcript.txt", "\tpass transcript.txt\t"):
            with self.subTest(locator=locator):
                prepared = begin_presentation(self.decision(), locator)
                persisted = render_decisions_note([prepared])
                with tempfile.TemporaryDirectory() as directory:
                    note_path = Path(directory) / "task.md"
                    write_note_file(note_path, persisted)
                    reloaded = parse_decisions(read_note_file(note_path))[0]
                self.assertEqual(occurrence_evidence(reloaded, "uncertain"), [locator])

                direct = confirm_presentation(reloaded, locator)
                self.assertEqual(direct.presentation, "presented")
                self.assertEqual(occurrence_evidence(direct, "presented"), [locator])

                recovered = reconcile_uncertain(reloaded, {locator: "visible"})
                self.assertEqual(recovered.presentation, "presented")
                self.assertEqual(occurrence_evidence(recovered, "presented"), [locator])
                self.assertEqual(parse_decisions(render_decisions_note([recovered]))[0], recovered)

    def test_unicode_and_control_locators_round_trip_confirm_and_reconcile_losslessly(self):
        for locator in ("pass\u00a0", "pass\nfinal.txt", "pass\rfinal.txt"):
            with self.subTest(locator=locator):
                self.assertEqual(unescape_evidence_locator(escape_evidence_locator(locator)), locator)
                prepared = begin_presentation(self.decision(), locator)
                with tempfile.TemporaryDirectory() as directory:
                    note_path = Path(directory) / "task.md"
                    write_note_file(note_path, render_decisions_note([prepared]))
                    reloaded = parse_decisions(read_note_file(note_path))[0]
                    self.assertEqual(reloaded, prepared)
                    self.assertEqual(occurrence_evidence(reloaded, "uncertain"), [locator])

                    direct = confirm_presentation(reloaded, locator)
                    visible = reconcile_uncertain(reloaded, {locator: "visible"})
                    absent = reconcile_uncertain(reloaded, {locator: "absent"})
                    for candidate, state in ((direct, "presented"), (visible, "presented"), (absent, "absent")):
                        write_note_file(note_path, render_decisions_note([candidate]))
                        persisted_reload = parse_decisions(read_note_file(note_path))[0]
                        self.assertEqual(persisted_reload, candidate)
                        self.assertEqual(occurrence_evidence(persisted_reload, state), [locator])
                self.assertEqual(direct.presentation, "presented")
                self.assertEqual(visible.presentation, "presented")
                self.assertEqual(absent.presentation, "pending")
                self.assertEqual(occurrence_evidence(absent, "uncertain"), [])

    def test_literal_escape_like_locator_sequences_do_not_double_unescape(self):
        for locator in (r"pass\nfinal.txt", r"pass\rfinal.txt", r"pass\u00a0", r"pass\s", r"pass\t"):
            with self.subTest(locator=locator):
                self.assertEqual(unescape_evidence_locator(escape_evidence_locator(locator)), locator)
                prepared = begin_presentation(self.decision(), locator)
                with tempfile.TemporaryDirectory() as directory:
                    note_path = Path(directory) / "task.md"
                    write_note_file(note_path, render_decisions_note([prepared]))
                    reloaded = parse_decisions(read_note_file(note_path))[0]
                self.assertEqual(reloaded, prepared)
                self.assertEqual(occurrence_evidence(reloaded, "uncertain"), [locator])
                confirmed_reload = parse_decisions(render_decisions_note([confirm_presentation(reloaded, locator)]))[0]
                self.assertEqual(occurrence_evidence(confirmed_reload, "presented"), [locator])

    def test_redating_creates_new_occurrence_and_renewed_eligibility(self):
        old = confirmed(self.decision(), "first pass")
        changed = redate(old, "user: \"make it Thursday\"", "2026-03-12", "America/New_York", "schedule moved")
        self.assertEqual(changed.occurrence, 2)
        self.assertEqual(changed.presentation, "pending")
        self.assertEqual(changed.question, old.question)
        self.assertEqual(changed.evidence, "O1 uncertain: first pass; O1 presented: first pass")
        self.assertEqual(evaluate([changed], at(2026, 3, 10, 4))["reminders"], [])
        self.assertEqual(evaluate([changed], at(2026, 3, 12, 4))["reminders"], [changed])

    def test_uncertain_presentation_is_preserved_for_reconciliation_without_exact_once_claim(self):
        decision = begin_presentation(self.decision(), "pass interrupted after visible output")
        result = evaluate([decision], at(2026, 3, 9, 5))
        self.assertEqual(result["uncertain"], [decision])
        self.assertEqual(result["reminders"], [])
        self.assertEqual(result["pending_inventory"], [decision])
        self.assertEqual(decision.presentation, "uncertain")
        contract = self.read("docs/decision-deferrals.md")
        self.assertIn("not proof of exactly-once delivery", contract)
        self.assertIn("reconcile the named output or artifact before retrying", contract)

    def test_duplicate_decision_identity_fails_closed(self):
        first = self.decision(decision_id="D1", question="One?")
        second = self.decision(decision_id="D1", question="Two?")
        result = evaluate([first, second], at(2026, 3, 9, 5))
        self.assertEqual(result["reminders"], [])
        self.assertEqual(result["attention"], [(first, ["duplicate-decision-id"]), (second, ["duplicate-decision-id"])])

    def test_multiple_decisions_have_independent_dates_and_presentation_histories(self):
        shown = confirmed(self.decision(decision_id="D1", question="Use SQLite?"), "pass one")
        future = self.decision(decision_id="D2", question="Expose an API?", revisit="2026-03-20")
        due = self.decision(decision_id="D3", question="Ask operations?", revisit="2026-03-09")
        result = evaluate([shown, future, due], at(2026, 3, 10, 4))
        self.assertEqual(result["reminders"], [due])
        self.assertEqual(result["deferred"], [future])
        self.assertEqual(result["pending_inventory"], [shown, future, due])

    def test_answered_and_terminal_decisions_do_not_resurface_from_old_dates(self):
        answered = self.decision(decision_id="D1", answer="user: yes, ship it", disposition="answered")
        applied = self.decision(decision_id="D2", disposition="applied", application="applied in commit abc")
        withdrawn = self.decision(decision_id="D3", disposition="withdrawn")
        resolved = self.decision(decision_id="D4", disposition="resolved")
        result = evaluate([answered, applied, withdrawn, resolved], at(2026, 3, 20, 4))
        self.assertEqual(result["reminders"], [])
        self.assertEqual(result["application_work"], [answered])
        self.assertEqual(parse_row(render_row(answered)).answer, "user: yes, ship it")
        self.assertEqual(result["pending_inventory"], [])

    def test_answered_unapplied_work_remains_visible_with_malformed_deferral(self):
        answered = self.decision(answer="user: yes, ship it", disposition="answered", timezone_name="")
        result = evaluate([answered], at(2026, 3, 20, 4))
        self.assertEqual(result["application_work"], [answered])
        self.assertEqual(result["attention"], [(answered, ["missing-timezone"])])
        self.assertEqual(result["reminders"], [])

    def test_unicode_line_separators_in_verbatim_cells_round_trip_without_splitting_rows(self):
        for separator in ("\u2028", "\u2029"):
            with self.subTest(separator=repr(separator)):
                question = f"Which gate applies?{separator}Choose deliberately."
                decision = self.decision(question=question)
                with tempfile.TemporaryDirectory() as directory:
                    note_path = Path(directory) / "task.md"
                    write_note_file(note_path, render_decisions_note([decision]))
                    reloaded = parse_decisions(read_note_file(note_path))[0]
                    self.assertEqual(reloaded.question, question)
                    result = evaluate([reloaded], at(2026, 3, 9, 5))
                    self.assertEqual(result["reminders"], [reloaded])
                    self.assertEqual(result["attention"], [])

    def test_malformed_occurrence_preserves_application_work_and_sibling_rows_after_reload(self):
        malformed = replace(
            self.decision(answer="user: yes, ship it", disposition="answered"),
            occurrence=0,
            occurrence_raw="one",
        )
        valid = self.decision(decision_id="D2", question="Expose an API?")
        persisted = render_decisions_note([malformed, valid])
        with tempfile.TemporaryDirectory() as directory:
            note_path = Path(directory) / "task.md"
            write_note_file(note_path, persisted)
            reloaded = parse_decisions(read_note_file(note_path))
        self.assertEqual(len(reloaded), 2)
        malformed_reload, valid_reload = reloaded
        self.assertEqual(malformed_reload.occurrence_raw, "one")
        self.assertEqual(malformed_reload.question, "Ship the migration?")
        self.assertEqual(malformed_reload.answer, "user: yes, ship it")
        self.assertEqual(malformed_reload.disposition, "answered")
        self.assertEqual(malformed_reload.application, "")
        self.assertEqual(valid_reload, valid)

        result = evaluate(reloaded, at(2026, 3, 20, 4))
        self.assertEqual(result["application_work"], [malformed_reload])
        self.assertEqual(result["attention"], [(malformed_reload, ["malformed-occurrence"])])
        self.assertEqual(result["pending_inventory"], [valid_reload])
        self.assertEqual(result["reminders"], [valid_reload])

    def test_noncanonical_occurrence_text_is_preserved_as_malformed(self):
        for raw_occurrence in ("1_0", "+1", "-1"):
            row = render_row(self.decision()).replace(
                "| 1 | pending |", f"| {raw_occurrence} | pending |", 1,
            )
            parsed = parse_row(row)
            self.assertEqual(parsed.occurrence, 0)
            self.assertEqual(parsed.occurrence_raw, raw_occurrence)
            result = evaluate([parsed], at(2026, 3, 20, 4))
            self.assertEqual(result["attention"], [(parsed, ["malformed-occurrence"])])
            self.assertEqual(result["reminders"], [])

    def test_deferral_instruction_is_not_answer_or_application(self):
        decision = self.decision()
        self.assertEqual(decision.disposition, "open")
        self.assertEqual(decision.application, "")
        result = evaluate([decision], at(2026, 3, 9, 5))
        self.assertNotIn(decision, result["application_work"])
        contract = self.read("docs/decision-deferrals.md")
        self.assertIn("never overwritten by deferral presentation metadata", contract)
        self.assertIn("do not paraphrase it away or treat it as an answer", contract)
        self.assertIn("recovered text preserves the wording exactly", contract)

    def test_empty_deferral_cells_mean_no_active_occurrence(self):
        row = "| D1 | Ship? |  | open |  |  |  |  |  |  |  |  |"
        decision = parse_row(row)
        self.assertEqual(decision.presentation, "none")
        self.assertEqual(defects(decision), [])
        self.assertEqual(evaluate([decision], at(2026, 3, 9, 5))["attention"], [])

    def test_undated_deferral_preserves_instruction_without_hiding_the_open_decision(self):
        decision = self.decision(revisit="", timezone_name="", occurrence=0, presentation="none")
        result = evaluate([decision], at(2026, 3, 9, 5))
        self.assertEqual(result["attention"], [])
        self.assertEqual(result["reminders"], [])
        self.assertEqual(result["deferred"], [])
        self.assertEqual(result["pending_inventory"], [decision])
        self.assertEqual(decision.instruction, 'user: "revisit Monday"')

    def test_invalid_missing_and_corrupt_deferral_data_fails_closed_without_erasure(self):
        invalid_date = self.decision(decision_id="D1", revisit="2026-02-30")
        missing_zone = self.decision(decision_id="D2", timezone_name="")
        invalid_zone = self.decision(decision_id="D3", timezone_name="Moon/NotAZone")
        corrupt = self.decision(decision_id="D4", presentation="delivered")
        missing_date = self.decision(decision_id="D5", revisit="", timezone_name="")
        result = evaluate([invalid_date, missing_zone, invalid_zone, corrupt, missing_date], at(2026, 3, 20, 4))
        self.assertEqual(result["reminders"], [])
        self.assertEqual(result["pending_inventory"], [invalid_date, missing_zone, invalid_zone, corrupt, missing_date])
        self.assertEqual(len(result["attention"]), 5)
        self.assertEqual(invalid_date.revisit, "2026-02-30")
        self.assertEqual(missing_zone.timezone_name, "")
        self.assertEqual(corrupt.presentation, "delivered")
        raw = "| D9 | broken row |"
        with self.assertRaisesRegex(ValueError, "corrupt or unreadable"):
            parse_row(raw)
        self.assertEqual(raw, "| D9 | broken row |")
        contract = self.read("docs/decision-deferrals.md")
        self.assertIn("never receives an inferred date, a substituted timezone, or automatic eligibility", contract)
        self.assertIn("If a whole note cannot be read, preserve it", contract)

    def test_presented_state_requires_current_occurrence_evidence_before_suppression(self):
        blank = replace(self.decision(decision_id="D1"), presentation="presented", evidence="")
        stale = replace(self.decision(decision_id="D2", occurrence=2), presentation="presented",
                        evidence="O1 presented: pass-2026-03-08")
        current = confirmed(self.decision(decision_id="D3"), "pass-2026-03-09")
        result = evaluate([blank, stale, current], at(2026, 3, 9, 5))
        self.assertEqual(result["reminders"], [])
        self.assertEqual(result["attention"], [
            (blank, ["unconfirmed-current-presentation"]),
            (stale, ["unconfirmed-current-presentation"]),
        ])
        self.assertNotIn((current, ["unconfirmed-current-presentation"]), result["attention"])
        self.assertEqual(result["pending_inventory"], [blank, stale, current])

    def test_escaped_pipes_round_trip_verbatim_wording(self):
        wording = 'user: "choose alpha | beta, then retry"'
        tricky = "literal \\| sequence"
        decision = self.decision(instruction=wording, question="Choose alpha | beta?", reason=tricky)
        row = render_row(decision)
        self.assertIn("alpha \\| beta", row)
        self.assertIn("literal \\\\\\| sequence", row)
        reloaded = parse_row(row)
        self.assertEqual(reloaded.instruction, wording)
        self.assertEqual(reloaded.question, "Choose alpha | beta?")
        self.assertEqual(reloaded.reason, tricky)
        self.assertEqual(reloaded, decision)

    def test_multiline_and_control_character_wording_survives_persisted_round_trip(self):
        wording = 'user: "revisit Monday.\nUse alpha | beta with a \\ literal.\rFinish together."'
        decision = self.decision(instruction=wording)
        persisted = render_decisions_note([decision])
        self.assertEqual(sum(1 for line in split_markdown_lines(persisted) if line.text.startswith("| D1 |")), 1)
        with tempfile.TemporaryDirectory() as directory:
            note_path = Path(directory) / "task.md"
            write_note_file(note_path, persisted)
            reloaded = parse_decisions(read_note_file(note_path))[0]
        self.assertEqual(reloaded.instruction, wording)
        self.assertEqual(reloaded, decision)

    def test_boundary_whitespace_in_verbatim_cells_round_trips(self):
        instruction = "  revisit\t"
        decision = self.decision(instruction=instruction)
        persisted = render_decisions_note([decision])
        with tempfile.TemporaryDirectory() as directory:
            note_path = Path(directory) / "task.md"
            write_note_file(note_path, persisted)
            reloaded = parse_decisions(read_note_file(note_path))[0]
        self.assertEqual(reloaded.instruction, instruction)
        self.assertEqual(reloaded, decision)

    def legacy_note(self, rows):
        return "\n".join([
            "# Task", "", "## Decisions", "",
            "| Question | Actual answer and source | Open / answered / applied | Application evidence |",
            "| --- | --- | --- | --- |",
            *rows,
            "", "## Remaining work", "", "Continue.", "",
        ])

    def test_legacy_four_column_table_migrates_atomically_and_preserves_all_rows(self):
        legacy_rows = [
            "| Ship migration? | user: yes, ship it | answered |  |",
            "| Ask operations? |  | open |  |",
        ]
        original = self.legacy_note(legacy_rows)
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "task.md"
            write_note_file(path, original)
            migrated = migrate_note_file(path)
            self.assertNotEqual(migrated, original)
            self.assertEqual(read_note_file(path), migrated)

        self.assertIn("| Decision ID | Question | Actual answer and source | Disposition | Application evidence |", migrated)
        self.assertIn("## Remaining work", migrated)
        decisions = parse_decisions(migrated)
        self.assertEqual([row.decision_id for row in decisions], ["D1", "D2"])
        self.assertEqual(decisions[0].question, "Ship migration?")
        self.assertEqual(decisions[0].answer, "user: yes, ship it")
        self.assertEqual(decisions[0].disposition, "answered")
        self.assertEqual(decisions[0].application, "")
        self.assertEqual(decisions[1].question, "Ask operations?")
        self.assertEqual(decisions[1].answer, "")
        self.assertEqual(decisions[1].disposition, "open")
        self.assertEqual(decisions[1].application, "")
        self.assertTrue(all(row.occurrence == 0 and row.presentation == "none" for row in decisions))

        reopened = parse_decisions(migrated)
        result = evaluate(reopened, at(2026, 3, 20, 4))
        self.assertEqual(result["application_work"], [reopened[0]])
        self.assertEqual(result["pending_inventory"], [reopened[1]])
        self.assertEqual(result["attention"], [])

    def test_legacy_markdown_padding_is_removed_from_headers_separators_and_rows(self):
        original = "\n".join([
            "# Task", "", "## Decisions", "",
            "|  Question\t |\t Actual answer and source  |  Open / answered / applied\t | \tApplication evidence  |",
            "|   ---   | \t---\t |   ---   |     ---     |",
            "|   Ship migration?   |   user: yes, ship it   |   answered    |      |",
            "", "## Remaining work", "", "Continue.", "",
        ])
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "task.md"
            write_note_file(path, original)
            migrated = migrate_note_file(path)
            self.assertEqual(read_note_file(path), migrated)

        decisions = parse_decisions(migrated)
        self.assertEqual(len(decisions), 1)
        self.assertEqual(decisions[0].question, "Ship migration?")
        self.assertEqual(decisions[0].answer, "user: yes, ship it")
        self.assertEqual(decisions[0].disposition, "answered")
        self.assertEqual(decisions[0].application, "")
        self.assertEqual(defects(decisions[0]), [])
        self.assertEqual(evaluate(decisions, at(2026, 3, 20, 4))["application_work"], decisions)

    def test_legacy_migration_splices_table_and_preserves_outside_bytes_and_line_endings(self):
        original = (
            "# Task\u2028before\r\n"
            "\r\n"
            "## Decisions\r"
            "\r"
            "| Question | Actual answer and source | Open / answered / applied | Application evidence |\n"
            "| --- | --- | --- | --- |\n"
            "| Ship migration? | user: yes, ship it | answered |  |\n"
            "\r\n"
            "## Remaining work\r\n"
            "\r\n"
            "keep\u2028this\nafter\u2029that\r"
        )
        scan = scan_decisions_table(original)
        prefix = original[:scan.table_start]
        suffix = original[scan.table_end:]
        migrated_in_memory = migrate_decisions_table(original)
        self.assertEqual(migrated_in_memory[:len(prefix)], prefix)
        self.assertTrue(migrated_in_memory.endswith(suffix))

        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "task.md"
            path.write_bytes(original.encode("utf-8"))
            migrated = migrate_note_file(path)
            after = path.read_bytes()

        self.assertTrue(after.startswith(prefix.encode("utf-8")))
        self.assertTrue(after.endswith(suffix.encode("utf-8")))
        self.assertEqual(after.count("\u2028".encode("utf-8")), 2)
        self.assertEqual(migrated.encode("utf-8"), after)
        self.assertEqual(migrated[:len(prefix)], prefix)
        self.assertTrue(migrated.endswith(suffix))
        decisions = parse_decisions(migrated)
        self.assertEqual(len(decisions), 1)
        self.assertEqual(decisions[0].question, "Ship migration?")
        self.assertEqual(decisions[0].answer, "user: yes, ship it")

    def test_legacy_double_backslash_before_escaped_pipe_preserves_one_literal_backslash(self):
        row = "| Preserve \\\\| literally? | user: yes | answered |  |"
        original = self.legacy_note([row])
        migrated = migrate_decisions_table(original)
        decisions = parse_decisions(migrated)
        self.assertEqual(len(decisions), 1)
        self.assertEqual(decisions[0].question, "Preserve \\| literally?")
        self.assertEqual(parse_decisions(render_decisions_note(decisions)), decisions)

    def test_failed_legacy_migration_leaves_the_original_note_unchanged(self):
        original = self.legacy_note(["| broken row |"])
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "task.md"
            write_note_file(path, original)
            with self.assertRaisesRegex(ValueError, "corrupt or unreadable"):
                migrate_note_file(path)
            self.assertEqual(read_note_file(path), original)

        mixed = self.legacy_note([render_row(self.decision())])
        self.assertIn("| Question | Actual answer and source | Open / answered / applied |", mixed)
        with self.assertRaisesRegex(ValueError, "corrupt or unreadable"):
            migrate_decisions_table(mixed)

    def test_legacy_migration_preserves_literal_backslash_text_verbatim(self):
        row = r"| Preserve cache\new? | user: use cache\release | answered | artifact\proof\done |"
        original = self.legacy_note([row])
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "task.md"
            write_note_file(path, original)
            migrated = migrate_note_file(path)
            self.assertEqual(read_note_file(path), migrated)
            reloaded = parse_decisions(read_note_file(path))
        self.assertEqual(len(reloaded), 1)
        self.assertEqual(reloaded[0].question, r"Preserve cache\new?")
        self.assertEqual(reloaded[0].answer, r"user: use cache\release")
        self.assertEqual(reloaded[0].application, r"artifact\proof\done")
        self.assertEqual(parse_decisions(render_decisions_note(reloaded)), reloaded)

    def test_current_schema_row_after_blank_line_fails_closed_instead_of_disappearing(self):
        first = self.decision(decision_id="D1", answer="user: yes, ship it", disposition="answered")
        late = self.decision(decision_id="D2", question="Ask later?", answer="user: yes", disposition="answered")
        persisted = render_decisions_note([first]) + "\n" + render_row(late) + "\n"
        with self.assertRaisesRegex(ValueError, "corrupt or unreadable"):
            parse_decisions(persisted)

    def test_pipe_free_text_before_table_header_is_rejected_on_read_and_migration(self):
        current = "\n".join([
            "# Task", "", "## Decisions", "", "malformed note text", "",
            render_table_row(CURRENT_HEADER), "| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |",
            render_row(self.decision()), "", "## Remaining work", "", "Continue.", "",
        ])
        with self.assertRaisesRegex(ValueError, "corrupt or unreadable"):
            parse_decisions(current)

        legacy = self.legacy_note(["| Ship migration? | user: yes, ship it | answered |  |"]).replace(
            "## Decisions\n\n| Question |", "## Decisions\n\nmalformed note text\n\n| Question |", 1,
        )
        with tempfile.TemporaryDirectory() as directory:
            for index, original in enumerate((current, legacy)):
                path = Path(directory) / f"task-{index}.md"
                write_note_file(path, original)
                with self.assertRaisesRegex(ValueError, "corrupt or unreadable"):
                    migrate_note_file(path)
                self.assertEqual(read_note_file(path), original)

    def test_legacy_migration_refuses_blank_line_separated_row_without_changing_bytes(self):
        original = self.legacy_note([
            "| Ship migration? | user: yes, ship it | answered |  |",
            "",
            "| Ask operations? |  | open |  |",
        ])
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "task.md"
            write_note_file(path, original)
            with self.assertRaisesRegex(ValueError, "corrupt or unreadable"):
                migrate_note_file(path)
            self.assertEqual(read_note_file(path), original)

    def test_legacy_migration_refuses_unbordered_row_without_changing_bytes(self):
        original = self.legacy_note([
            "| Ship migration? | user: yes, ship it | answered |  |",
            "Ask operations? |  | open |  |",
        ])
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "task.md"
            write_note_file(path, original)
            with self.assertRaisesRegex(ValueError, "corrupt or unreadable"):
                migrate_note_file(path)
            self.assertEqual(read_note_file(path), original)

    def test_arriving_date_has_no_authority_or_completion_effect(self):
        decision = self.decision()
        result = evaluate([decision], at(2026, 3, 9, 5))
        self.assertEqual(result["authority_effects"], [])
        self.assertEqual(decision.disposition, "open")
        contract = self.read("docs/decision-deferrals.md")
        for phrase in ("clear a hold", "authorize dispatch", "promote a PR", "change board status",
                       "change permissions", "imply merge permission", "close an issue", "complete work"):
            self.assertIn(phrase, contract)
        operations = self.read("skills/sum-project-factory/references/operations.md")
        self.assertIn("a due deferral creates no dispatch authority", operations)
        self.assertIn("already authorized independent work continues", operations)

    def test_resume_and_factory_instructions_apply_the_contract_in_ordinary_passes(self):
        resume = self.read("skills/sum-resume/SKILL.md")
        self.assertIn("Evaluate dated decision deferrals", resume)
        self.assertIn("suppress only confirmed duplicate presentation of the same occurrence", resume)
        self.assertIn("pending-decision inventory", resume)
        self.assertIn("Before surfacing an eligible open decision", resume)
        self.assertIn("record an occurrence-keyed `uncertain` attempt and evidence locator", resume)
        self.assertIn("locator unique to that attempt within the occurrence", resume)
        self.assertIn("reconcile that locator before retrying", resume)
        self.assertIn("due `pending` row with current-occurrence `presented` or unresolved `uncertain` evidence", resume)
        factory = self.read("skills/sum-project-factory/SKILL.md")
        self.assertIn("ordinary pass", factory)
        self.assertIn("suppress only confirmed duplicate presentation of the same occurrence", factory)
        self.assertIn("due `pending` row with current-occurrence `presented` or unresolved `uncertain` evidence", factory)
        self.assertIn("record an occurrence-keyed `uncertain` attempt and evidence locator before surfacing", factory)
        self.assertIn("locator unique to that attempt within the occurrence", factory)
        work = self.read("skills/sum-work/SKILL.md")
        self.assertIn("A deferral instruction is never the substantive answer", work)
        self.assertIn("record withdrawal or evidence-based resolution explicitly", work)
        self.assertIn("atomically upgrade the header, separator, and every existing row", work)

    def test_documentation_scopes_delivery_and_catchup_without_new_infrastructure(self):
        contract = self.read("docs/decision-deferrals.md")
        self.assertIn("never autonomous reminders", contract)
        self.assertIn("A future catch-up view may consume these fields as data", contract)
        self.assertIn("Before emitting that visible reminder", contract)
        self.assertIn("records `uncertain` with an occurrence-keyed attempt and evidence locator", contract)
        self.assertIn("reconcile the named output or artifact before retrying", contract)
        self.assertIn("ordinary Markdown horizontal padding", contract)
        self.assertIn("leading or trailing space as `\\s`", contract)
        self.assertIn("attempt-specific fragment or offset", contract)
        self.assertIn("only ASCII spaces and tabs", contract)
        self.assertIn("rather than being unescaped a second time", contract)
        self.assertIn("`conflicting-evidence` reconciliation item", contract)
        self.assertIn("Markdown rows are separated only by CRLF, LF, or CR", contract)
        self.assertIn("preserves every character and line ending outside that span byte-for-byte", contract)
        self.assertIn("Before scheduling a reminder or starting a fresh attempt", contract)
        for forbidden in ("reminder service", "acknowledgement protocol", "notification queue", "database", "watcher", "cron entry", "timer"):
            self.assertIn(forbidden, contract)
        acceptance = self.read("docs/ACCEPTANCE.md")
        self.assertIn("Dated decision deferrals", acceptance)
        native = self.read("docs/features/native.md")
        self.assertIn("tests/test_dated_decision_deferrals.py", native)
        self.assertIn("native.dated-deferrals-live", native)

    def test_legacy_boundary_is_not_used_for_deferral_implementation(self):
        for path in ("docs/decision-deferrals.md", "templates/task.md", "skills/sum-resume/SKILL.md",
                     "skills/sum-project-factory/SKILL.md", "skills/sum-project-factory/references/operations.md"):
            self.assertNotIn("grok-bots/", self.read(path), path)


if __name__ == "__main__":
    unittest.main()
