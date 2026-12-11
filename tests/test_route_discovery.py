import importlib.util
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

ROOT = Path(__file__).resolve().parent.parent
DISCOVER = ROOT / "tools" / "route" / "discover.py"


class RouteDiscoveryTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.root = Path(self.temp.name).resolve()
        self.target = self.root / "target"
        self.target.mkdir()
        subprocess.run(
            ["git", "init", "-q", str(self.target)],
            check=True,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
        )
        self.checkout = self.root / "sum"
        route = self.checkout / "tools" / "route"
        (route / "src").mkdir(parents=True)
        (self.checkout / "docs").mkdir(parents=True)
        (self.checkout / "skills" / "sum-work").mkdir(parents=True)
        (route / "Cargo.toml").write_text('[package]\nname = "sum-route"\nversion = "0.1.0"\n')
        (route / "Cargo.lock").write_text("")
        (route / "build.rs").write_text("fn main() {}\n")
        (route / "src" / "main.rs").write_text("fn main() {}\n")
        (self.checkout / "docs" / "routing.md").write_text("# routing\n")
        (self.checkout / "skills" / "sum-work" / "SKILL.md").write_text("# work\n")
        (self.checkout / "AGENTS.md").write_text("# sum\n")
        self.policy = self.root / "routing.json"
        self.policy.write_text("{}\n")


    def load_discover_module(self):
        spec = importlib.util.spec_from_file_location("sum_route_discover", DISCOVER)
        module = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(module)
        return module

    def tearDown(self):
        self.temp.cleanup()

    def discover(self, *args):
        result = subprocess.run(
            [
                sys.executable,
                str(DISCOVER),
                "--target",
                str(self.target),
                "--sum-skill",
                str(self.checkout / "skills" / "sum-work" / "SKILL.md"),
                *args,
            ],
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            check=False,
        )
        self.assertEqual(result.returncode, 0, result.stderr.decode())
        return json.loads(result.stdout)

    def test_absent_artifact_is_structured_fallback_without_cargo(self):
        result = self.discover("--routing-policy", str(self.policy))
        self.assertEqual(result["state"], "absent")
        self.assertFalse(result["available"])
        self.assertEqual(result["diagnostics"], ["canonical-artifact-absent"])

    def test_policy_omission_is_explicit_disablement_without_cargo(self):
        result = self.discover()
        self.assertEqual(result["state"], "explicitly-disabled")
        self.assertFalse(result["available"])
        self.assertIsNone(result["contract"])

    def test_structured_pre_mutation_refusal_is_strictly_recognized(self):
        module = self.load_discover_module()
        payload = b'{"schema":"sum-route-refusal-v1","phase":"pre-mutation","command":"reserve","diagnostic":"checkout-writer-active"}'
        parsed = module.structured_pre_mutation_refusal(payload, "reserve", 2, False)
        self.assertIsNotNone(parsed)
        self.assertEqual(parsed["diagnostic"], "checkout-writer-active")
        self.assertIsNone(module.structured_pre_mutation_refusal(payload, "commit", 2, False))
        self.assertIsNone(module.structured_pre_mutation_refusal(payload, "reserve", 1, False))
        self.assertIsNone(module.structured_pre_mutation_refusal(b'{"schema":"sum-route-refusal-v1"}', "reserve", 2, False))

    def test_admission_option_scanner_recognizes_contract_v2_flags(self):
        module = self.load_discover_module()
        options, positional = module.scan_helper_argv([
            "sum-route",
            "commit",
            "--expect-dispatch-id",
            "17",
            "--template-limit",
            "2",
            "--allowance-preference",
            "use-before-reset",
            "--fixed-command",
        ])
        self.assertEqual(positional, ["commit"])
        self.assertEqual(options["--expect-dispatch-id"], "17")
        self.assertEqual(options["--template-limit"], "2")
        self.assertEqual(options["--allowance-preference"], "use-before-reset")
        self.assertIs(options["--fixed-command"], True)

    def test_private_command_argv_elements_must_be_nonempty(self):
        module = self.load_discover_module()
        digest = "sha256:" + "0" * 64
        output = {
            "template": "pin",
            "template_revision": digest,
            "launch_digest": digest,
            "executable": "/bin/worker",
            "executable_source": "absolute",
            "executable_spec": "worker",
            "env_wrapper": None,
            "launch_executable": "/bin/worker",
            "harness": "grok",
            "env_keys": [],
            "permission": "inherited",
            "effective_permission": None,
            "permission_posture": None,
            "permission_config_digest": None,
            "exec_rules_present": None,
            "no_daemon": False,
            "submit": None,
            "command_argv": ["/bin/worker", "serve"],
        }
        argv = ["sum-route", "inspect", "pin", "--private-command"]
        self.assertTrue(module.valid_inspect_output(argv, output))
        output["command_argv"] = ["/bin/worker", ""]
        self.assertFalse(module.valid_inspect_output(argv, output))

    def test_missing_explicit_checkout_is_usage_error_not_helper_state(self):
        result = subprocess.run(
            [
                sys.executable,
                str(DISCOVER),
                "--target",
                str(self.target),
                "--sum-checkout",
                str(self.root / "missing"),
                "--routing-policy",
                str(self.policy),
            ],
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            check=False,
        )
        self.assertEqual(result.returncode, 2)
        self.assertEqual(result.stdout, b"")
        self.assertIn(b"explicit Sum checkout cannot be resolved", result.stderr)


if __name__ == "__main__":
    unittest.main()
