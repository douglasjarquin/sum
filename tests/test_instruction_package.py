from pathlib import Path
import re
import subprocess
import unittest

ROOT = Path(__file__).resolve().parents[1]
SKILLS = ("sum-work", "sum-review", "sum-finish", "sum-resume", "sum-develop", "sum-project-factory", "sum-update")


class InstructionPackageTest(unittest.TestCase):
    def test_discoverable_operator_and_maintainer_procedures(self):
        for name in SKILLS:
            expected = ROOT / "skills" / name / "SKILL.md"
            self.assertTrue(expected.is_file(), expected)
            for harness in (".agents", ".claude"):
                discovered = ROOT / harness / "skills" / name / "SKILL.md"
                self.assertEqual(discovered.resolve(), expected.resolve())
        core = {p.name for p in (ROOT / ".agents/skills").glob("sum-*")}
        self.assertEqual(core, set(SKILLS))

    def test_ordinary_entry_has_no_runtime_installation(self):
        self.assertFalse((ROOT / "bin/sumctl").exists())
        self.assertFalse((ROOT / "go/cmd").exists())
        entry = (ROOT / "AGENTS.md").read_text()
        self.assertNotIn("sumctl", entry)
        for name in SKILLS:
            self.assertIn("skills/" + name + "/SKILL.md", entry)
        for pointer in ("CLAUDE.md", "GEMINI.md", "GROK.md"):
            self.assertEqual((ROOT / pointer).resolve(), ROOT / "AGENTS.md")

    def test_active_documentation_links_resolve(self):
        documents = [ROOT / name for name in ("AGENTS.md", "README.md", "CONTRIBUTING.md", "VERIFY.md")]
        documents += list((ROOT / "docs").glob("*.md"))
        documents.append(ROOT / "skills/README.md")
        documents += list((ROOT / "skills").glob("*/SKILL.md"))
        documents += list((ROOT / "templates").glob("*.md"))
        documents += [
            ROOT / "docs/verification/issue-348.md",
            ROOT / "docs/verification/issue-378.md",
            ROOT / "docs/verification/issue-393.md",
            ROOT / "docs/verification/issue-400.md",
            ROOT / "docs/verification/issue-432.md",
            ROOT / "skills/sum-project-factory/references/operations.md",
        ]
        for document in documents:
            for target in re.findall(r"\]\(([^)]+)\)", document.read_text()):
                if re.match(r"^[a-z]+:", target) or target.startswith("#"):
                    continue
                path = target.split("#", 1)[0]
                self.assertTrue((document.parent / path).exists(), (document, target))

    def test_sum_update_is_optional_between_sessions_maintenance(self):
        readme = (ROOT / "skills/README.md").read_text()
        maintenance = readme.split("## Maintenance and shared procedures", 1)[1].split("## Portable verification", 1)[0]
        self.assertIn("[sum-update](sum-update/SKILL.md)", maintenance)
        skill = (ROOT / "skills/sum-update/SKILL.md").read_text()
        for phrase in (
            "hc ls --json",
            "git pull --ff-only",
            "mise run judge:install",
            "mise run route:install",
            "SUM_BIN_DIR",
            "force-reset",
            "no Cargo or Rust work",
        ):
            self.assertIn(phrase, skill, phrase)
        agents = (ROOT / "AGENTS.md").read_text()
        self.assertIn("There is no Sum build, setup, initialization, or service.", agents)
        for name in ("sum-work", "sum-review", "sum-finish", "sum-resume"):
            text = (ROOT / "skills" / name / "SKILL.md").read_text()
            for phrase in ("mise run judge:install", "mise run route:install", "skills/sum-update/SKILL.md"):
                self.assertNotIn(phrase, text, (name, phrase))
        for script in ("verify", "test"):
            body = (ROOT / "mise-tasks" / script).read_text()
            for phrase in ("judge:install", "route:install"):
                self.assertNotIn(phrase, body, (script, phrase))
            conditional = 'if cargo --version >/dev/null 2>&1; then\n  cargo_available=1\n  env -u CARGO_TARGET_DIR mise run route:build >/dev/null\n  env -u CARGO_TARGET_DIR mise run judge:build >/dev/null'
            self.assertIn(conditional, body, script)
            self.assertIn('route_artifact="tools/route/target/release/sum-route"', body, script)
            self.assertIn('judge_artifact="tools/judge/target/release/sum-judge"', body, script)
            self.assertIn('if [ ! -x "$route_artifact" ] || [ ! -x "$judge_artifact" ]; then', body, script)
            self.assertLess(body.index("env -u CARGO_TARGET_DIR mise run route:build"), body.index("mise run app:check"), script)
            self.assertLess(body.index("env -u CARGO_TARGET_DIR mise run judge:build"), body.index("mise run app:check"), script)
            self.assertIn("record_lane hc executed", body, script)
            self.assertIn("record_lane hc skipped", body, script)
            self.assertIn("record_lane cargo+hc executed", body, script)
            self.assertIn("record_lane cargo+hc skipped", body, script)
        app_check = (ROOT / "mise-tasks/app/check").read_text()
        self.assertIn("go test -count=1 ./...", app_check)
        self.assertNotIn("go test ./...", app_check)
        feature_rows = (ROOT / "docs/features/optional-app.md").read_text().splitlines()
        rows = {line.split("`", 2)[1]: line for line in feature_rows if line.startswith("| `app.")}
        self.assertIn("automated when hc is available:", rows["app.hc-production-smoke"])
        self.assertNotIn("hc_socket_integration_test.go", rows["app.hc-verified-fixtures"])
        self.assertNotIn("hc_real_smoke_test.go", rows["app.hc-verified-fixtures"])
        self.assertIn("automated when Cargo is available:", rows["app.selection-admission-real-resolver"])
        self.assertIn("hc_socket_integration_test.go", rows["app.selection-admission-real-resolver"])
        self.assertIn("automated when cargo+hc is available:", rows["app.selection-exact-settlement"])
        self.assertIn("hc_governed_real_test.go", rows["app.selection-exact-settlement"])
        self.assertNotIn("hc_governed_real_test.go", rows["app.hc-production-smoke"])
        for row in (
            "app.selection-quota-mismatch",
            "app.selection-native-contention",
            "app.selection-shared-cap",
            "app.selection-advice-outcome",
        ):
            self.assertIn("automated when Cargo is available:", rows[row], row)
        for row in ("app.selection-isolated-fallback", "app.selection-authority", "app.selection-launch-authority"):
            self.assertIn("automated:", rows[row], row)
            self.assertNotIn("automated when", rows[row], row)

    def test_native_procedures_keep_bounded_judgment_helper_optional(self):
        self.assertTrue((ROOT / "tools/judge/Cargo.toml").is_file())
        self.assertTrue((ROOT / "docs/judgments.md").is_file())
        for name in ("sum-review", "sum-resume"):
            text = (ROOT / "skills" / name / "SKILL.md").read_text()
            for token in ("tools/judge", "sum-judge", "TYPESAFE_API_KEY"):
                self.assertNotIn(token, text, (name, token))
        work = (ROOT / "skills/sum-work/SKILL.md").read_text()
        finish = (ROOT / "skills/sum-finish/SKILL.md").read_text()
        factory = (ROOT / "skills/sum-project-factory/SKILL.md").read_text()
        template = (ROOT / "templates/task.md").read_text()
        for text in (work, finish, factory):
            self.assertIn("TYPESAFE_API_KEY", text)
            self.assertIn("not explicitly disabled", text)
            self.assertNotIn("task policy explicitly enables", text)
        self.assertIn("sum-judge consumer-apply", work)
        self.assertIn("sum-judge consumer-apply", finish)
        self.assertIn("--prefer-template", work)
        self.assertIn("--prefer-machine", work)
        self.assertIn("complete invocation digest", work)
        self.assertIn("user-facing digest boundary", factory)
        self.assertIn("keep full current instructions and existing repair lessons local", finish)
        self.assertIn("saved_reset` and `inside_approved_job` remain unavailable", work)
        self.assertIn("never suppressed or hidden", factory)
        self.assertIn("Optional bounded work-kind outcome", template)
        self.assertIn("Optional approved project tag outcome", template)

    def test_helper_briefs_carry_project_instruction_rule_and_private_include(self):
        work = (ROOT / "skills/sum-work/SKILL.md").read_text()
        # The brief list and the include paragraph that directly follows it; nothing later.
        brief_list, include = work.split("A helper brief contains:\n", 1)[1].strip().split("\n\n", 2)[:2]
        self.assertTrue(include.startswith("The include is "), include)
        items = [line for line in brief_list.splitlines() if line.startswith("- ")]
        rule = next(line for line in items if line.startswith("- The project-instruction rule:"))
        self.assertIn("`AGENTS.md` and `CLAUDE.md` only to correct factually wrong text, never to add knowledge", rule)
        self.assertIn("within its assigned edit scope", rule)
        self.assertIn("a read-only reviewer reports wrong text instead of editing it", rule)
        self.assertIn("Additions need the user's explicit direction, which a task whose purpose is maintaining those files already carries.", brief_list)
        self.assertIn("Never write private instructions, the brief include, or standing operator defaults into them.", brief_list)
        self.assertTrue(items[-1].startswith("- Last, when the optional private include `~/.config/sum/brief-include.md` exists:"), items[-1])
        self.assertIn("its text, verbatim, as the final section of every interactive helper brief", items[-1])
        sentences = include.splitlines()
        for sentence in (
            "The include is the operator's standing private text for every interactive helper, not per project, and is never committed.",
            "It defers to every other section of the brief and grants no delivery, merge, account, model, or permission authority.",
            "Read it as text; never run it.",
            "If it exists but cannot be read, hold the brief and report the exact error privately, to the user or from a helper to its immediate parent and nowhere else; never skip it silently.",
            "If that file cannot be written or delivered whole, hold the brief and report it the same private way instead of truncating it.",
        ):
            self.assertIn(sentence, sentences)
        delivery = next(line for line in sentences if line.startswith("Deliver a brief that carries the include "))
        for phrase in (
            "as a private file holding the complete brief, outside the target checkout,",
            "with a short pointer to that file in the launch or `hc send`",
            "the include stays verbatim as the file's final section.",
        ):
            self.assertIn(phrase, delivery)

    def test_finish_makes_draft_review_ready_the_default_delivery(self):
        finish = (ROOT / "skills/sum-finish/SKILL.md").read_text()
        lines = finish.splitlines()
        flow = finish.split("\n### Default delivery flow\n", 1)[1].split("\n### ", 1)[0]
        flow_lines = [line.strip() for line in flow.splitlines()]
        for sentence in (
            "Sum's default delivery for approved change work is a draft PR, then independent review, then ready; these steps need no per-task ask.",
            "Read-only investigation, review, catch-up, and status requests deliver nothing.",
            "Builders and reviewers never mark a PR ready.",
            "Never mark a draft ready merely to start a check; a required check that cannot run on a draft stays a recorded blocker, and the PR stays a draft.",
            "With no remote, or when the account cannot push or open the PR, stop at a clean local branch ready to push and report that; never create a remote or a fork to satisfy the default.",
            "An uncertain push or PR creation may have succeeded: look up the exact branch and PR under [Resume](../sum-resume/SKILL.md) before repeating it.",
            "For an enrolled factory, the draft PR review gate named above adds its registration, linkage, and promotion checks to these steps.",
        ):
            self.assertIn(sentence, flow_lines)
        override = next(line for line in flow_lines if line.startswith("A current user instruction"))
        for phrase in ('"don\'t push", "keep it local", or "no PR", overrides the default',
                       "a stricter delivery rule in the target repository's own instructions",
                       "follow the narrowest."):
            self.assertIn(phrase, override)
        steps = [line for line in flow_lines if re.match(r"\d\. ", line)]
        self.assertEqual(len(steps), 3, steps)
        push, review, ready = steps
        self.assertIn("The builder, or a maintainer working directly, commits the owned paths, pushes the task branch, and opens a draft PR", push)
        self.assertIn("it never pushes to the target's default branch.", push)
        confirm = flow_lines[flow_lines.index(push) + 1]
        for phrase in ("Opening a PR is visible to others, so before pushing it confirms",
                       "the remote is the target repository and the branch is the task branch",
                       "hold no secrets or private operator text",
                       "[PR body rules](#pull-request-bodies)"):
            self.assertIn(phrase, confirm)
        self.assertIn("The lead, or the maintainer, has a separate reviewer inspect the frozen candidate", review)
        self.assertIn("A blocking finding keeps the PR a draft and makes the candidate `superseded`.",
                      flow_lines[flow_lines.index(review) + 1])
        for phrase in ("When the candidate is `complete`, the lead, or the maintainer, re-reads the live PR",
                       "confirms that its head equals the reviewed and checked identity",
                       "marks it ready, and reads back the non-draft state."):
            self.assertIn(phrase, ready)

        self.assertIn("Deliver approved change work through [the default delivery flow](#default-delivery-flow) below.", lines)
        authorized = next(line for line in lines if line.startswith("Beyond that flow, perform only delivery the user authorized: "))
        self.assertEqual(authorized.split(": ", 1)[1],
                         "merge, deployment, publication beyond the PR, production changes, and force-pushing a shared branch are separate actions.")
        self.assertIn("Only the user merges unless they explicitly granted merge authority for this task.", lines)
        self.assertIn("Only the user merges or authorizes production changes unless they explicitly delegated that action.",
                      (ROOT / "AGENTS.md").read_text().splitlines())
        self.assertTrue(any(line.startswith("For every PR, use the [PR template]") for line in lines))
        self.assertIn("A draft PR may hold `published` before the other marks; it stays a draft and claims no completion until it is marked ready.", lines)
        complete = next(line for line in lines if line.startswith("| `complete` |"))
        self.assertIn("When a draft PR carries this identity, mark it ready under [the default delivery flow](#default-delivery-flow) and read back the non-draft state; report completion; the user decides merge", complete)
        for retired in ("For a requested PR", "An authorized draft PR", "commit, push, PR creation, publication, merge, and deployment are separate actions"):
            self.assertNotIn(retired, finish)

        work = (ROOT / "skills/sum-work/SKILL.md").read_text()
        brief_list = work.split("A helper brief contains:\n", 1)[1].strip().split("\n\n", 1)[0]
        items = [line for line in brief_list.splitlines() if line.startswith("- ")]
        delivery = next(line for line in items if line.startswith("- For a builder of approved change work, its delivery:"))
        for phrase in ("by default, push the task branch and open a draft PR under [Finish's default delivery flow](../sum-finish/SKILL.md#default-delivery-flow)",
                       "with its pre-push confirmations",
                       "never mark the PR ready",
                       "or the narrower delivery that a current user instruction or the target repository's own rules require."):
            self.assertIn(phrase, delivery)
        self.assertTrue(any(line.startswith("- For a builder that opens a PR, or any helper that creates or rewrites a PR body, include the absolute path to [Finish](../sum-finish/SKILL.md#pull-request-bodies)")
                            for line in items))
        self.assertNotIn("For a helper authorized to create or rewrite a PR body", work)

    def test_factory_recovery_uses_shared_work_procedures(self):
        factory = ROOT / "skills/sum-project-factory/references/operations.md"
        finish = ROOT / "skills/sum-finish/SKILL.md"
        self.assertIn("../../sum-work/SKILL.md#assignment-lifecycle", factory.read_text())
        self.assertIn("../sum-work/SKILL.md#receive-reports-and-steer", finish.read_text())

    def test_delivery_template_discoverable_from_harness_procedures(self):
        expected = ROOT / "templates/pull-request.md"
        for harness in (".agents", ".claude"):
            for name in ("sum-work", "sum-finish", "sum-develop"):
                procedure = (ROOT / harness / "skills" / name / "SKILL.md").resolve()
                targets = re.findall(r"\]\(([^)]+)\)", procedure.read_text())
                templates = [(procedure.parent / target).resolve() for target in targets
                             if target.endswith("/pull-request.md")]
                self.assertEqual(templates, [expected], (harness, name))
                self.assertTrue(templates[0].is_file())

    def test_delivery_template_has_review_and_check_accounting(self):
        template = (ROOT / "templates/pull-request.md").read_text()
        headings = re.findall(r"^## (.+)$", template, re.M)
        self.assertEqual(headings, ["Behavior", "Independent review", "Pipeline",
                                    "Before and after", "Remaining limitations"])
        header = next(line for line in template.splitlines() if line.startswith("| Stage"))
        self.assertEqual([cell.strip() for cell in header.split("|")[1:-1]],
                         ["Stage", "Status", "Result"])
        for status in ("✅ Passed", "❌ Failed", "⛔ Blocked", "⬜ Not run", "➖ Not applicable"):
            self.assertIn(status, template)

    def test_excluded_contracts_match_immutable_baseline(self):
        baseline = "9456017f2e4fde8f16bc4f2d1bdd7ba978765eb3"
        paths = ["GROK_SUM.md", "GROK_SQUARE.md", "skills/sum-factory/factories/copy.md", "skills/sum-factory/factories/software.md"]
        baseline_bots = subprocess.check_output(["git", "ls-tree", "-r", "--name-only", baseline, "--", "grok-bots"], cwd=ROOT, text=True).splitlines()
        candidate_bots = subprocess.check_output(["git", "ls-files", "grok-bots"], cwd=ROOT, text=True).splitlines()
        self.assertEqual(set(candidate_bots), set(baseline_bots) | {"grok-bots/sum/skills/getting-started/SKILL.md"})
        authorized_grok_text = {
            "GROK_SUM.md", "GROK_SQUARE.md", "grok-bots/README.md",
            "grok-bots/sum/README.md", "grok-bots/sum/instructions.md",
            "grok-bots/sum/memories.md", "grok-bots/sum/worker-procedure.md",
            "grok-bots/sum/permissions.md", "grok-bots/sum/action-log.md",
            "grok-bots/sum/routines.md",
            "grok-bots/square/README.md", "grok-bots/square/instructions.md",
            "grok-bots/square/memories.md", "grok-bots/square/worker-procedure.md",
            "grok-bots/square/routines.md",
            *("grok-bots/sum/skills/" + name + "/SKILL.md" for name in
              ("dispatch", "persist", "verify", "status", "recap", "deliver", "sweep", "factory")),
        }
        paths += baseline_bots
        replaced_sum_avatar = {"grok-bots/sum/avatar.jpg"}
        paths = [
            path for path in paths
            if path not in authorized_grok_text and path not in replaced_sum_avatar
        ]
        for path in paths:
            original = subprocess.check_output(["git", "show", baseline + ":" + path], cwd=ROOT)
            self.assertEqual((ROOT / path).read_bytes(), original, path)


if __name__ == "__main__":
    unittest.main()
