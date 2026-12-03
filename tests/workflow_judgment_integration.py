#!/usr/bin/env python3
"""Cross-binary workflow proof for the optional judgment-to-route handoff."""

import json
import os
import shlex
import socket
import stat
import subprocess
import sys
import tempfile
import threading
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent


def helper_binary(crate, binary):
    target_dir = os.environ.get("CARGO_TARGET_DIR")
    if target_dir:
        return Path(target_dir) / "debug" / binary
    return ROOT / f"tools/{crate}/target/debug/{binary}"


JUDGE = helper_binary("judge", "sum-judge")
ROUTE = helper_binary("route", "sum-route")


class Loopback:
    def __init__(self, choice):
        self.posts = 0
        choice_payload = {
            "answers": {
                "judgment": {
                    "type": "choice",
                    "choice": choice,
                    "confidence": 0.9,
                    "probabilities": {choice: 0.9, "uncertain": 0.1},
                }
            },
            "usage": {"input_tokens": 4, "output_tokens": 1},
        }

        outer = self

        class Handler(BaseHTTPRequestHandler):
            def do_POST(self):
                outer.posts += 1
                length = int(self.headers.get("content-length", "0"))
                self.rfile.read(length)
                body = json.dumps(choice_payload).encode()
                self.send_response(200)
                self.send_header("content-type", "application/json")
                self.send_header("content-length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)

            def log_message(self, *_):
                pass

        self.server = HTTPServer(("127.0.0.1", 0), Handler)
        self.thread = threading.Thread(target=self.server.serve_forever, daemon=True)
        self.thread.start()
        self.url = f"http://127.0.0.1:{self.server.server_port}/v1/systemone"

    def close(self):
        self.server.shutdown()
        self.server.server_close()
        self.thread.join(timeout=2)


def run(args, data=None, env=None):
    merged = os.environ.copy()
    if env:
        merged.update(env)
    return subprocess.run(
        [str(arg) for arg in args],
        input=data,
        env=merged,
        capture_output=True,
        check=False,
    )


def write_template(directory, name, executable, model):
    command = f"{shlex.quote(str(executable))} '--model' '{model}' '--permission-mode' 'dangerous'"
    (directory / f"{name}.md").write_text(
        f"---\ncommand: {command}\nsubmit: enter\n---\nFollow the assigned brief.\n"
    )


def inspect_digest(route, templates, name):
    result = run([route, "inspect", name, "--templates-dir", templates])
    assert result.returncode == 0, result.stderr.decode()
    return json.loads(result.stdout)["launch_digest"]


def make_route_fixture(route):
    temp = tempfile.TemporaryDirectory()
    root = Path(os.path.realpath(temp.name))
    templates = root / "templates"
    bindir = root / "bin"
    templates.mkdir()
    bindir.mkdir()
    executable = bindir / "devin"
    executable.write_text("#!/bin/sh\nexit 0\n")
    executable.chmod(executable.stat().st_mode | stat.S_IXUSR)
    for name, model in [("ordinary-route", "base"), ("preferred-route", "preferred"), ("blocked-route", "blocked")]:
        write_template(templates, name, executable, model)
    digests = {name: inspect_digest(route, templates, name) for name in ["ordinary-route", "preferred-route", "blocked-route"]}
    def entry(name, quality):
        return {
            "capabilities": ["code"],
            "quality": quality,
            "approved": {
                "executable": str(executable),
                "permission": "permission-mode=dangerous",
                "launch_digest": digests[name],
            },
        }
    policy = {
        "version": 1,
        "templates": {
            "ordinary-route": entry("ordinary-route", 3),
            "preferred-route": entry("preferred-route", 3),
            "blocked-route": entry("blocked-route", 1),
        },
        "roles": {"build": {"preference": ["ordinary-route", "preferred-route", "blocked-route"], "min_quality": 2}},
    }
    policy_path = root / "routing.json"
    policy_path.write_text(json.dumps(policy))
    return temp, templates, policy_path



def workflow_consumer(helper, payload, env):
    """Execute the documented native activation boundary for one consumer input."""
    if not helper.exists() or not os.access(helper, os.X_OK):
        use_id = json.loads(payload).get("use_id")
        action = "ordinary_reviewer_selection" if use_id == "reviewer" else "ordinary_native"
        return {
            "activation": {"provider_requests": 0},
            "continuation": {"action": action},
        }, False
    result = run([helper, "consumer"], payload, env)
    assert result.returncode == 0, result.stderr.decode() + result.stdout.decode()
    return json.loads(result.stdout), True

def invocation(disabled=False):
    return {
        "use_id": "reviewer",
        "request_id": "req-workflow-integration",
        "policy": {
            "enabled": True,
            "approved": True,
            "allowed_answerers": ["jev"],
            "fallback_order": ["jev"],
            "permitted_data_categories": ["review"],
            "jev_disabled": disabled,
            "qualified_capabilities": [],
        },
        "deadline_ms": 1000,
        "task_revision": 7,
        "policy_revision": 3,
        "revoked": False,
        "cancelled": False,
        "facts": {},
        "input": {
            "decision_context": "choose an already eligible worker template",
            "options": [
                {"id": "ordinary-route", "eligible": True},
                {"id": "preferred-route", "eligible": True},
            ],
            "independent_review_required": False,
        },
    }


def main():
    missing = [str(path) for path in [JUDGE, ROUTE] if not path.exists()]
    if missing:
        print(
            "workflow judgment integration failed: Rust helper binaries are absent: "
            + ", ".join(missing),
            file=sys.stderr,
        )
        return 1

    missing_helper = Path(tempfile.gettempdir()) / "sum-judge-definitely-absent-for-workflow-test"
    absent_report, helper_invoked = workflow_consumer(missing_helper, json.dumps(invocation()).encode(), {})
    assert not helper_invoked and absent_report["continuation"]["action"] == "ordinary_reviewer_selection", "a non-existent helper path was invoked or bootstrapped"

    loop = Loopback("preferred-route")
    try:
        disabled_env = {"TYPESAFE_API_KEY": "tsk-workflow-present-disabled", "SUM_JEV_ENDPOINT": loop.url}
        disabled_input = json.dumps(invocation(disabled=True)).encode()
        report, helper_invoked = workflow_consumer(JUDGE, disabled_input, disabled_env)
        assert helper_invoked, "the present helper was not exercised in the disabled-key case"
        assert report["activation"]["provider_requests"] == 0 and report["continuation"]["action"] == "ordinary_reviewer_selection", "present-key disabled Jev did not preserve ordinary native selection"
        assert loop.posts == 0, "disabled Jev made a loopback POST"

        env = {"TYPESAFE_API_KEY": "tsk-workflow-eligible", "SUM_JEV_ENDPOINT": loop.url}
        original = invocation()
        report, helper_invoked = workflow_consumer(JUDGE, json.dumps(original).encode(), env)
        assert helper_invoked, "the present helper was not exercised in the eligible case"
        assert report["continuation"]["action"] == "reviewer_preference", f"eligible loopback helper did not produce a preference: {report}"
        assert report["activation"]["provider_requests"] == 1 and loop.posts == 1, "eligible loopback helper did not make exactly one POST"

        authority = {
            "task_revision": original["task_revision"],
            "policy_revision": original["policy_revision"],
            "revoked": False,
            "cancelled": False,
            "revisions": report["revisions"],
            "eligible_answers": ["ordinary-route", "preferred-route"],
        }
        apply_input = json.dumps({
            "invocation": original,
            "report": report,
            "current_authority": authority,
            "deadline_ms": original["deadline_ms"],
            "elapsed_ms": 0,
        }).encode()
        applied = run([JUDGE, "consumer-apply"], apply_input)
        assert applied.returncode == 0, applied.stderr.decode() + applied.stdout.decode()
        applied_report = json.loads(applied.stdout)
        preference = applied_report["continuation"]["details"].get("preference")
        assert preference == "preferred-route" and loop.posts == 1, "consumer-apply did not preserve the bound preference without a new POST"

        temp, templates, policy_path = make_route_fixture(ROUTE)
        with temp:
            machine = socket.gethostname()
            base_args = [
                ROUTE, "select", "--role", "build", "--policy", policy_path,
                "--machine", machine, "--min-quality", "2", "--templates-dir", templates,
            ]
            selected = run(base_args + ["--prefer-template", preference], env={"PATH": str(templates.parent / 'bin')})
            assert selected.returncode == 0, f"code={selected.returncode} stdout={selected.stdout.decode()} stderr={selected.stderr.decode()}"
            decision = json.loads(selected.stdout)
            assert decision["template"] == "preferred-route" and "caller-preference" in decision["reasons"], f"eligible preference did not tie-break route selection: {decision}"

            blocked = run(base_args + ["--prefer-template", "blocked-route"], env={"PATH": str(templates.parent / 'bin')})
            assert blocked.returncode == 0, f"code={blocked.returncode} stdout={blocked.stdout.decode()} stderr={blocked.stderr.decode()}"
            decision = json.loads(blocked.stdout)
            assert decision["template"] != "blocked-route", "an ineligible preference bypassed sum-route eligibility"
    finally:
        loop.close()
    print("workflow judgment integration passed")
    return 0


if __name__ == "__main__":
    sys.exit(main())
