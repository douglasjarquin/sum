import os
import re
import tempfile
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
EVIDENCE_ENTRY = re.compile(r"(?:^|;\s*)O([1-9]\d*)\s+(pending|presented|uncertain):\s*([^;]+)")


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


@dataclass(frozen=True)
class LegacyDecision:
    question: str
    answer: str
    disposition: str
    application: str


@dataclass(frozen=True)
class DecisionTableScan:
    lines: tuple
    header: tuple
    header_index: int
    row_start: int
    row_end: int
    rows: tuple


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
    return str(value).replace("\\", "\\\\").replace("|", "\\|")


def unescape_cell(value):
    recovered = []
    index = 0
    while index < len(value):
        if value[index] == "\\" and index + 1 < len(value) and value[index + 1] in {"\\", "|"}:
            recovered.append(value[index + 1])
            index += 2
        else:
            recovered.append(value[index])
            index += 1
    return "".join(recovered)


def split_table_line(line):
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
    return [unescape_cell(part.strip()) for part in parts[1:-1]]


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
              decision.timezone_name, decision.reason, str(decision.occurrence),
              decision.presentation, decision.evidence]
    return render_table_row(values)


def parse_occurrence(value):
    try:
        return int(value or "0")
    except ValueError as error:
        raise ValueError("decision row is corrupt or unreadable") from error


def parse_row(line):
    cells = split_table_line(line)
    if len(cells) != 12:
        raise ValueError("decision row is corrupt or unreadable")
    return Decision(decision_id=cells[0], question=cells[1], answer=cells[2], disposition=cells[3],
                    application=cells[4], instruction=cells[5], revisit=cells[6],
                    timezone_name=cells[7], reason=cells[8], occurrence=parse_occurrence(cells[9]),
                    presentation=cells[10] or "none", evidence=cells[11])


def parse_legacy_row(line):
    cells = split_table_line(line)
    if len(cells) != 4:
        raise ValueError("legacy decision row is corrupt or unreadable")
    return LegacyDecision(question=cells[0], answer=cells[1], disposition=cells[2], application=cells[3])


def scan_decisions_table(markdown):
    lines = markdown.splitlines()
    for heading_index, line in enumerate(lines):
        if line.strip() != "## Decisions":
            continue
        for header_index in range(heading_index + 1, len(lines)):
            stripped = lines[header_index].strip()
            if stripped.startswith("## "):
                break
            if not stripped.startswith("|"):
                continue
            header = tuple(split_table_line(lines[header_index]))
            if header_index + 1 >= len(lines):
                raise ValueError("decision table is corrupt or unreadable")
            delimiter = split_table_line(lines[header_index + 1])
            if len(delimiter) != len(header) or any(not re.fullmatch(r":?-{3,}:?", cell) for cell in delimiter):
                raise ValueError("decision table is corrupt or unreadable")
            row_start = header_index + 2
            row_end = row_start
            rows = []
            while row_end < len(lines) and lines[row_end].strip().startswith("|"):
                rows.append(lines[row_end])
                row_end += 1
            return DecisionTableScan(lines=tuple(lines), header=header, header_index=header_index,
                                     row_start=row_start, row_end=row_end, rows=tuple(rows))
    raise ValueError("decision table is corrupt or unreadable")


def migrate_decisions_table(markdown):
    scan = scan_decisions_table(markdown)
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
    lines = list(scan.lines)
    lines[scan.header_index:scan.row_end] = replacement
    ending = "\n" if markdown.endswith("\n") else ""
    return "\n".join(lines) + ending


def replace_text_atomically(path, content):
    target = Path(path)
    temporary = target.with_name(target.name + ".replacement")
    temporary.write_text(content)
    os.replace(temporary, target)


def migrate_note_file(path):
    original = Path(path).read_text()
    migrated = migrate_decisions_table(original)
    replace_text_atomically(path, migrated)
    return migrated


def parse_decisions(markdown):
    scan = scan_decisions_table(markdown)
    if scan.header != CURRENT_HEADER:
        raise ValueError("decision table has not been migrated")
    return [parse_row(row) for row in scan.rows]


def evidence_entries(decision):
    return [
        (int(match.group(1)), match.group(2), match.group(3).strip())
        for match in EVIDENCE_ENTRY.finditer(decision.evidence)
    ]


def occurrence_evidence(decision, state):
    return [
        locator for occurrence, entry_state, locator in evidence_entries(decision)
        if occurrence == decision.occurrence and entry_state == state and locator
    ]


def append_evidence(existing, entry):
    return existing + "; " + entry if existing else entry


def occurrence_entry(decision, state, locator):
    return f"O{decision.occurrence} {state}: {locator}"


def begin_presentation(decision, locator):
    if decision.presentation != "pending" or decision.occurrence < 1:
        raise ValueError("only an active pending occurrence can begin presentation")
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
        return replace(decision, presentation="pending")
    return decision


def defects(decision):
    if not re.fullmatch(r"D[1-9]\d*", decision.decision_id):
        return ["corrupt-decision-id"]
    if decision.disposition not in DISPOSITIONS:
        return ["corrupt-disposition"]
    if decision.presentation not in PRESENTATIONS:
        return ["corrupt-presentation-state"]
    dated = any((decision.revisit, decision.timezone_name,
                 decision.occurrence, decision.presentation not in {"", "none"}))
    if not dated:
        return []
    found = []
    if decision.occurrence < 1:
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
    if decision.presentation == "uncertain" and not occurrence_evidence(decision, "uncertain"):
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
        elif decision.presentation == "pending":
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
                   occurrence=decision.occurrence + 1, presentation="pending")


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
        header = next(line for line in template.splitlines() if line.startswith("| Decision ID |"))
        self.assertEqual([cell.strip() for cell in header.split("|")[1:-1]], list(CURRENT_HEADER))
        self.assertIn("presentation metadata only; they never replace", template)
        self.assertIn("atomically upgrade the whole table", template)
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
            self.assertEqual(repeated["pending_inventory"], [reloaded])
            self.assertEqual(repeated["deferred"], [])

    def test_interrupted_presentation_reconciles_without_duplicate_after_persisted_reload(self):
        decision = self.decision()
        locator = "pass-2026-03-09T050000Z"
        events = []
        prepared = begin_presentation(decision, locator)
        persisted = render_decisions_note([prepared])
        events.append("persisted-uncertain-before-output")
        events.append("visible-output")
        events.append("crash-before-presented-write")
        self.assertEqual(events, [
            "persisted-uncertain-before-output", "visible-output", "crash-before-presented-write",
        ])

        with tempfile.TemporaryDirectory() as directory:
            note_path = Path(directory) / "task.md"
            note_path.write_text(persisted)
            reloaded = parse_decisions(note_path.read_text())[0]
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
        retry = evaluate(parse_decisions(render_decisions_note([not_shown])), at(2026, 3, 10, 4))
        self.assertEqual(retry["reminders"], [not_shown])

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
            path.write_text(original)
            migrated = migrate_note_file(path)
            self.assertNotEqual(migrated, original)
            self.assertEqual(path.read_text(), migrated)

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

    def test_failed_legacy_migration_leaves_the_original_note_unchanged(self):
        original = self.legacy_note(["| broken row |"])
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "task.md"
            path.write_text(original)
            with self.assertRaisesRegex(ValueError, "corrupt or unreadable"):
                migrate_note_file(path)
            self.assertEqual(path.read_text(), original)

        mixed = self.legacy_note([render_row(self.decision())])
        self.assertIn("| Question | Actual answer and source | Open / answered / applied |", mixed)
        with self.assertRaisesRegex(ValueError, "corrupt or unreadable"):
            migrate_decisions_table(mixed)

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
        self.assertIn("reconcile that locator before retrying", resume)
        factory = self.read("skills/sum-project-factory/SKILL.md")
        self.assertIn("ordinary pass", factory)
        self.assertIn("suppress only confirmed duplicate presentation of the same occurrence", factory)
        self.assertIn("record an occurrence-keyed `uncertain` attempt and evidence locator before surfacing", factory)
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
