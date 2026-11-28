"""Wake one explicitly enrolled factory coordinator through native HC."""

import argparse
import fcntl
import json
import os
from datetime import datetime, timezone
from pathlib import Path
import re
import subprocess
import sys
from uuid import uuid4

ROOT = Path(__file__).resolve().parents[3]
NAME = "sum-project-factory"
ATTEMPT = "sum-factory-attempt"


class WakeError(Exception):
    pass


class Profile:
    def __init__(self, path):
        path = path.resolve(strict=True)
        self.directory = path.parent
        directory_stat = self.directory.stat()
        if directory_stat.st_uid != os.getuid() or directory_stat.st_mode & 0o077:
            raise WakeError("the factory profile must be in a private, user-owned directory")

        data = json.loads(path.read_text())
        self.session = data["session"]
        self.hc = data["hc"]
        self.app = data["status_app"]
        coordinator = data["coordinator"]
        if not re.fullmatch(r"sum-factory-[a-z0-9-]+", self.session):
            raise WakeError("session must explicitly name a sum-factory-* HC session")
        if not Path(self.hc).is_absolute():
            raise WakeError("hc must be an absolute executable path")
        if (not isinstance(coordinator, list) or not coordinator
                or not all(isinstance(arg, str) and arg for arg in coordinator)
                or not Path(coordinator[0]).is_absolute()):
            raise WakeError("coordinator must be an interactive argv with an absolute executable")
        if Path(coordinator[0]).name == "codex" and "--no-daemon" not in coordinator[1:]:
            raise WakeError("HC requires Codex to run with --no-daemon")
        if not self.app or not isinstance(self.app, str):
            raise WakeError("status_app must name the qualified HC status reporter")

        self.receipt = self.directory / "wake-attempt.json"
        profile = json.dumps(str(path))
        skill = json.dumps(str(ROOT / "skills/sum-project-factory/SKILL.md"))
        self.message = f"Read {skill} and run one factory wake using the enrolled profile {profile}."
        self.argv = [*coordinator, self.message]

    def environment(self, inherited):
        env = dict(inherited)
        for key in ("HC_TERMINAL_ID", "HC_MACHINE", "HC_RETAIN_MS"):
            env.pop(key, None)
        paths = {
            "HC_SOCKET": "hc.sock",
            "XDG_STATE_HOME": "hc-state",
            "XDG_CONFIG_HOME": "hc-config",
            "XDG_RUNTIME_DIR": "hc-runtime",
        }
        for key, name in paths.items():
            path = self.directory / name
            if path.is_symlink():
                raise WakeError(f"factory path must not be a symlink: {path}")
            env[key] = str(path)
        return {**env, "HC_SESSION": self.session}

    def call(self, *args):
        result = subprocess.run(
            [self.hc, "--json", *args],
            cwd=ROOT, env=self.environment(os.environ),
            text=True, capture_output=True, timeout=80,
        )
        if result.returncode:
            raise WakeError(f"hc {args[0]} exited {result.returncode}: {result.stderr.strip()}")
        data = json.loads(result.stdout)
        if not isinstance(data, dict):
            raise WakeError(f"hc {args[0]} did not return a JSON object")
        return data


def read_receipt(profile):
    try:
        record = json.loads(profile.receipt.read_text())
    except FileNotFoundError:
        return None
    if (not isinstance(record, dict) or not isinstance(record.get("attempt"), str)
            or not isinstance(record.get("argv"), list)):
        raise WakeError("factory launch receipt has no usable attempt or enrolled command")
    return record


def write_receipt(profile, data):
    pending = profile.receipt.with_suffix(".tmp")
    with pending.open("w") as output:
        json.dump(data, output)
        output.write("\n")
        output.flush()
        os.fsync(output.fileno())
    pending.replace(profile.receipt)


def launch(profile):
    attempt = uuid4().hex
    receipt = {"attempt": attempt, "argv": profile.argv}
    write_receipt(profile, receipt)
    response = profile.call(
        "run", "--bg", "--no-parent", "--name", NAME,
        "--label", f"{ATTEMPT}={attempt}", "--cwd", str(ROOT), "--", *profile.argv,
    )
    address = response.get("address")
    if not isinstance(address, str) or not re.fullmatch(r"t[a-z0-9]+", address):
        raise WakeError("HC launch returned no exact local address; reconcile the saved attempt")
    write_receipt(profile, {**receipt, "address": address})
    print(f"Started {address}; verify the coordinator's first turn.")


def route(profile):
    receipt = read_receipt(profile)
    snapshot = profile.call("ls", "--all")
    terminals = snapshot.get("terminals")
    if not isinstance(terminals, list):
        raise WakeError("HC did not return the terminal inventory")
    named_slots = [terminal for terminal in terminals if terminal.get("name") == NAME]
    if receipt is None:
        if any(terminal.get("state") != "finished" for terminal in named_slots):
            raise WakeError("the native name is occupied without a matching launch receipt")
        launch(profile)
        return

    attempt = receipt["attempt"]
    if "address" in receipt:
        matches = [terminal for terminal in named_slots if terminal.get("address") == receipt["address"]]
    else:
        filtered = profile.call("ls", "--all", "--label", f"{ATTEMPT}={attempt}")
        rows = filtered.get("terminals")
        if not isinstance(rows, list):
            raise WakeError("HC did not return the attempt inventory")
        matches = [terminal for terminal in rows if terminal.get("name") == NAME]
    if len(matches) != 1:
        print(f"Uncertain launch {attempt}; reconcile the saved receipt before trying again.")
        return
    address = matches[0].get("address")
    if not isinstance(address, str) or not re.fullmatch(r"t[a-z0-9]+", address):
        raise WakeError("HC returned no exact local address for the factory")
    terminal = profile.call("get", address)
    if (
        terminal.get("address") != address or terminal.get("name") != NAME
        or terminal.get("labels", {}).get(ATTEMPT) != attempt
        or terminal.get("argv") != receipt["argv"] or terminal.get("cwd") != str(ROOT)
        or terminal.get("keep") is not False or terminal.get("parent") is not None
    ):
        print(f"Factory recipient {address} does not match the enrolled launch; no input sent.")
        return
    if "address" not in receipt:
        write_receipt(profile, {**receipt, "address": address})
    if terminal.get("state") == "finished":
        other_live = any(row.get("state") != "finished" for row in named_slots if row.get("address") != address)
        conclusively_ended = terminal.get("reason") in {"exited", "killed", "signaled"}
        if conclusively_ended and not other_live:
            launch(profile)
        else:
            print(f"Factory {address} finished without a conclusive exit or the slot is occupied.")
        return
    if receipt["argv"] != profile.argv:
        print(f"Factory {address} is still running the prior enrolled command; no input sent.")
        return
    status = terminal.get("status") or {}
    if (
        terminal.get("state") == "live" and terminal.get("pid")
        and status.get("app") == profile.app and status.get("state") == "idle"
    ):
        response = profile.call("send", "--if", "idle", address, profile.message)
        print(f"Wake sent to {address}; HC turn {response.get('turn', 'unreported')}.")
    else:
        last_pass = profile.directory / "last-pass.md"
        try:
            completed = datetime.fromtimestamp(last_pass.stat().st_mtime, tz=timezone.utc).isoformat()
        except FileNotFoundError:
            completed = "unrecorded"
        print(f"Factory {address} has status {status.get('state', 'unknown')}; "
              f"last completed pass: {completed}; no input sent.")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("profile", type=Path)
    args = parser.parse_args()
    try:
        profile = Profile(args.profile)
        with (profile.directory / "wake.lock").open("a") as lock:
            try:
                fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
            except BlockingIOError:
                print("A factory wake already holds the local lock.")
                return 0
            route(profile)
    except (OSError, WakeError, ValueError, KeyError, TypeError, subprocess.TimeoutExpired) as error:
        print(f"Factory wake blocked: {error}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
