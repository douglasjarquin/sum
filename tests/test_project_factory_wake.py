import importlib.util
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[1]
SPEC = importlib.util.spec_from_file_location(
    "factory_wake", ROOT / "skills/sum-project-factory/scripts/wake.py"
)
wake = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(wake)


class FactoryWakeTest(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.directory = Path(self.temp.name).resolve()
        path = self.directory / "factory.json"
        path.write_text(json.dumps({
            "hc": "/usr/local/bin/hc",
            "session": "sum-factory-test",
            "coordinator": ["/usr/local/bin/codex", "--no-daemon"],
            "status_app": "codex",
        }))
        self.profile = wake.Profile(path)

    def terminal(self, attempt, **changes):
        return {
            "address": "t1", "name": wake.NAME, "state": "live", "keep": False,
            "parent": None, "pid": 123, "labels": {wake.ATTEMPT: attempt},
            "argv": self.profile.argv, "cwd": str(wake.ROOT),
            "status": {"state": "idle", "app": "codex"},
        } | changes

    def save_attempt(self, **details):
        wake.write_receipt(self.profile, {
            "attempt": "one", "argv": self.profile.argv, **details,
        })

    def slot(self, terminal):
        return {key: terminal[key] for key in ("address", "name", "state")}

    def wake(self, *responses):
        with patch.object(self.profile, "call", side_effect=responses) as call:
            with patch("builtins.print"):
                wake.route(self.profile)
        return [invocation.args for invocation in call.call_args_list]

    def test_launches_absent_slot(self):
        calls = self.wake({"terminals": []}, {"address": "t1"})
        self.assertEqual(calls[0], ("ls", "--all"))
        self.assertIn("--no-parent", calls[1])
        self.assertEqual(calls[1][-len(self.profile.argv):], tuple(self.profile.argv))
        self.assertEqual(wake.read_receipt(self.profile)["address"], "t1")

    def test_launch_records_intent_before_an_ambiguous_native_result(self):
        def call(*args):
            if args[0] == "ls":
                return {"terminals": []}
            receipt = wake.read_receipt(self.profile)
            self.assertEqual(receipt["argv"], self.profile.argv)
            self.assertIn(f"{wake.ATTEMPT}={receipt['attempt']}", args)
            self.assertNotIn("address", receipt)
            raise wake.WakeError("launch result unavailable")

        with patch.object(self.profile, "call", side_effect=call):
            with self.assertRaisesRegex(wake.WakeError, "result unavailable"):
                wake.route(self.profile)
        self.assertNotIn("address", wake.read_receipt(self.profile))

    def test_sends_only_to_verified_idle_address(self):
        self.save_attempt(address="t1")
        terminal = self.terminal("one")
        calls = self.wake({"terminals": [self.slot(terminal)]}, terminal, {"turn": 2})
        self.assertEqual(calls[1], ("get", "t1"))
        self.assertEqual(calls[2][:4], ("send", "--if", "idle", "t1"))

    def test_foreign_or_busy_terminal_is_not_sent_input(self):
        self.save_attempt(address="t1")
        for terminal in (
            self.terminal("one", argv=["/bin/zsh"]),
            self.terminal("one", cwd="/another/checkout"),
            self.terminal("one", parent="t9"),
            self.terminal("one", keep=True),
            self.terminal("one", pid=None),
            self.terminal("one", status={"state": "idle", "app": "foreign"}),
            self.terminal("one", status={"state": "done", "app": "codex"}),
            self.terminal("one", status={"state": "blocked", "app": "codex"}),
            self.terminal("different"),
        ):
            with self.subTest(terminal=terminal):
                calls = self.wake({"terminals": [self.slot(terminal)]}, terminal)
                self.assertFalse(any(call[0] in {"send", "run"} for call in calls))

    def test_pending_launch_is_reconciled_and_not_replayed(self):
        self.save_attempt()
        self.assertEqual(self.wake({"terminals": []}, {"terminals": []}),
                         [("ls", "--all"), ("ls", "--all", "--label", f"{wake.ATTEMPT}=one")])
        terminal = self.terminal("one", status={"state": "working", "app": "codex"})
        self.assertEqual(self.wake({"terminals": [self.slot(terminal)]},
                                  {"terminals": [self.slot(terminal)]}, terminal),
                         [("ls", "--all"), ("ls", "--all", "--label", f"{wake.ATTEMPT}=one"), ("get", "t1")])
        self.assertEqual(wake.read_receipt(self.profile)["address"], "t1")

    def test_replaces_only_a_conclusively_finished_owned_attempt(self):
        self.save_attempt(address="t1")
        stale = self.terminal("one", state="finished", reason="spawn_pending")
        self.assertEqual(self.wake({"terminals": [self.slot(stale)]}, stale), [("ls", "--all"), ("get", "t1")])
        finished = self.terminal("one", state="finished", reason="exited", exit_code=0)
        calls = self.wake({"terminals": [self.slot(finished)]}, finished, {"address": "t2"})
        self.assertEqual(calls[2][0], "run")
        self.assertEqual(wake.read_receipt(self.profile)["address"], "t2")

    def test_finished_attempt_does_not_replace_an_occupied_slot(self):
        self.save_attempt(address="t1")
        finished = self.terminal("one", state="finished", reason="exited")
        foreign = self.terminal("different", address="t2")
        calls = self.wake({"terminals": [self.slot(finished), self.slot(foreign)]}, finished)
        self.assertEqual(calls, [("ls", "--all"), ("get", "t1")])

    def test_replacement_can_use_a_new_profile_after_old_program_exits(self):
        self.save_attempt(address="t1")
        old = self.terminal("one")
        self.profile.argv = ["/usr/local/bin/claude", self.profile.message]
        live_calls = self.wake({"terminals": [self.slot(old)]}, old)
        self.assertEqual(live_calls, [("ls", "--all"), ("get", "t1")])
        ended = old | {"state": "finished", "reason": "exited", "exit_code": 0}
        calls = self.wake({"terminals": [self.slot(ended)]}, ended, {"address": "t2"})
        self.assertEqual(calls[-1][-len(self.profile.argv):], tuple(self.profile.argv))
        self.assertEqual(wake.read_receipt(self.profile)["argv"], self.profile.argv)

    def test_child_process_uses_explicit_isolated_environment(self):
        env = self.profile.environment({"HC_TERMINAL_ID": "t9", "HC_SOCKET": "/shared.sock"})
        self.assertNotIn("HC_TERMINAL_ID", env)
        self.assertEqual(env["HC_SESSION"], "sum-factory-test")
        self.assertEqual(env["HC_SOCKET"], str(self.directory / "hc.sock"))
        self.assertEqual(env["XDG_STATE_HOME"], str(self.directory / "hc-state"))
