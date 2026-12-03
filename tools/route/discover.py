#!/usr/bin/env python3
"""Resolve and validate the optional sum-route binary for one target worktree.

This is a read-only compatibility probe. It never searches PATH, builds the
helper, installs anything, or creates reservation state.
"""

import argparse
import errno
import hashlib
import json
import math
import os
from pathlib import Path
import selectors
import signal
import subprocess
import sys
import time
import tomllib
import unicodedata

try:
    import fcntl
except ImportError:  # pragma: no cover - the supported native targets are POSIX
    fcntl = None

RESULT_SCHEMA = "sum-route-discovery-v1"
CONTRACT_SCHEMA = "sum-route-contract-v1"
CLI_CONTRACT_VERSION = 1
OUTPUT_SCHEMA_VERSION = 1
DECISION_SCHEMA = "sum-route-decision-v1"
RESERVATION_SCHEMA = "sum-route-reservation-v1"
SOURCE_DIGEST_ALGORITHM = "sha256-length-prefixed-source-v1"
MAX_CONTRACT_BYTES = 65536

def length_prefixed(out, data):
    out += len(data).to_bytes(8, "big") + data
    return out


def source_digest(checkout):
    files = [Path("Cargo.toml"), Path("Cargo.lock"), Path("build.rs")]
    src = checkout / "src"
    for root, dirs, names in os.walk(src, followlinks=False):
        dirs.sort()
        for name in sorted(names):
            path = Path(root) / name
            if path.is_file() and not path.is_symlink():
                files.append(path.relative_to(checkout))
    files = sorted(files, key=lambda path: path.as_posix())
    canonical = length_prefixed(b"", b"sum-route-source-v1")
    for relative in files:
        canonical = length_prefixed(canonical, relative.as_posix().encode())
        canonical = length_prefixed(canonical, (checkout / relative).read_bytes())
    return "sha256:" + hashlib.sha256(canonical).hexdigest()


def unique_object(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise ValueError("duplicate key")
        result[key] = value
    return result


def reject_json_constant(value):
    raise ValueError(f"non-strict JSON constant {value}")


def parse_json(data):
    return json.loads(
        data,
        object_pairs_hook=unique_object,
        parse_constant=reject_json_constant,
    )


def run_bounded(command, timeout_seconds):
    """Run one short-lived probe while capping captured output and lifetime."""
    process = subprocess.Popen(
        command,
        stdin=subprocess.DEVNULL,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        start_new_session=True,
    )
    deadline = time.monotonic() + timeout_seconds
    selector = selectors.DefaultSelector()
    captured = {}
    for name, pipe in (("stdout", process.stdout), ("stderr", process.stderr)):
        os.set_blocking(pipe.fileno(), False)
        selector.register(pipe, selectors.EVENT_READ, name)
        captured[name] = bytearray()

    timed_out = False
    oversized = False
    while selector.get_map():
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            timed_out = True
            break
        events = selector.select(min(remaining, 0.05))
        for key, _ in events:
            try:
                chunk = os.read(key.fileobj.fileno(), 65536)
            except BlockingIOError:
                continue
            if not chunk:
                selector.unregister(key.fileobj)
                continue
            data = captured[key.data]
            room = MAX_CONTRACT_BYTES + 1 - len(data)
            if room > 0:
                data.extend(chunk[:room])
            if len(data) > MAX_CONTRACT_BYTES:
                oversized = True
                break
        if oversized:
            break

    while not timed_out and not oversized and process.poll() is None:
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            timed_out = True
            break
        time.sleep(min(remaining, 0.01))

    if timed_out or oversized:
        try:
            os.killpg(process.pid, signal.SIGKILL)
        except (ProcessLookupError, PermissionError):
            process.kill()
    returncode = process.wait()
    selector.close()
    for pipe in (process.stdout, process.stderr):
        pipe.close()
    return {
        "returncode": returncode,
        "stdout": bytes(captured["stdout"]),
        "timed_out": timed_out,
        "oversized": oversized,
    }


def run_git_target_check(target):
    result = subprocess.run(
        ["git", "-C", str(target), "rev-parse", "--is-inside-work-tree"],
        stdin=subprocess.DEVNULL,
        stdout=subprocess.PIPE,
        stderr=subprocess.DEVNULL,
        check=False,
        timeout=5,
    )
    return result.returncode == 0 and result.stdout.strip() == b"true"


def checkout_package(checkout):
    try:
        document = tomllib.loads((checkout / "Cargo.toml").read_text())
    except (OSError, tomllib.TOMLDecodeError, UnicodeDecodeError):
        return None
    package = document.get("package")
    if not isinstance(package, dict):
        return None
    if package.get("name") != "sum-route" or not isinstance(package.get("version"), str):
        return None
    return package["version"]


def valid_checkout(checkout):
    markers = [
        checkout / "Cargo.toml",
        checkout / "Cargo.lock",
        checkout / "build.rs",
        checkout / "src" / "main.rs",
        checkout.parent.parent / "docs" / "routing.md",
        checkout.parent.parent / "skills" / "sum-work" / "SKILL.md",
        checkout.parent.parent / "AGENTS.md",
    ]
    return all(path.is_file() for path in markers) and checkout_package(checkout) is not None


def validate_contract(value, package_version, expected_digest):
    if not isinstance(value, dict):
        return False, ["contract-not-object"], None
    diagnostics = []
    string_fields = {
        "schema": CONTRACT_SCHEMA,
        "package": "sum-route",
        "package_version": package_version,
        "decision_schema": DECISION_SCHEMA,
        "reservation_schema": RESERVATION_SCHEMA,
        "source_digest_algorithm": SOURCE_DIGEST_ALGORITHM,
        "source_digest": expected_digest,
    }
    for field, expected in string_fields.items():
        if not isinstance(value.get(field), str):
            diagnostics.append(f"contract-{field.replace('_', '-')}-malformed")
        elif value[field] != expected:
            diagnostics.append(f"contract-{field.replace('_', '-')}-mismatch")
    integer_fields = {
        "cli_contract_version": CLI_CONTRACT_VERSION,
        "output_schema_version": OUTPUT_SCHEMA_VERSION,
    }
    for field, expected in integer_fields.items():
        if type(value.get(field)) is not int:
            diagnostics.append(f"contract-{field.replace('_', '-')}-malformed")
        elif value[field] != expected:
            diagnostics.append(f"contract-{field.replace('_', '-')}-mismatch")
    return not diagnostics, sorted(set(diagnostics)), value


RESERVATION_FIELDS = {
    "schema",
    "reservation_id",
    "task_id",
    "assignment_id",
    "role",
    "template",
    "pool_key",
    "pool_keys",
    "policy_revision",
    "template_revision",
    "state",
    "estimate",
    "repository",
    "checkout",
    "limits",
    "created_at",
    "updated_at",
}
REQUIRED_RESERVATION_STRINGS = {
    "schema",
    "reservation_id",
    "task_id",
    "assignment_id",
    "role",
    "template",
    "pool_key",
    "policy_revision",
    "template_revision",
    "state",
    "created_at",
    "updated_at",
}
RESERVATION_STATES = {"reserved", "active", "uncertain", "released"}
LIMIT_FIELDS = {"total", "per_repository", "per_pool", "per_checkout"}


def valid_reservation(value):
    if not isinstance(value, dict) or not set(value).issubset(RESERVATION_FIELDS):
        return False
    if any(not isinstance(value.get(field), str) for field in REQUIRED_RESERVATION_STRINGS):
        return False
    if value["state"] not in RESERVATION_STATES:
        return False
    if "pool_keys" in value and (
        not isinstance(value["pool_keys"], list)
        or any(not isinstance(item, str) for item in value["pool_keys"])
    ):
        return False
    for field in ("repository", "checkout"):
        if field in value and value[field] is not None and not isinstance(value[field], str):
            return False
    if "limits" in value:
        limits = value["limits"]
        if not isinstance(limits, dict) or not set(limits).issubset(LIMIT_FIELDS):
            return False
        for limit in limits.values():
            if limit is not None and (type(limit) is not int or not 0 <= limit <= 4294967295):
                return False
    if "estimate" in value and value["estimate"] is not None:
        estimate = value["estimate"]
        if not isinstance(estimate, dict) or set(estimate) != {"amount", "unit"}:
            return False
        amount = estimate["amount"]
        if type(amount) not in (int, float) or not math.isfinite(amount) or amount < 0:
            return False
        if (
            not isinstance(estimate["unit"], str)
            or not 1 <= len(estimate["unit"].encode("utf-8")) <= 64
            or any(unicodedata.category(char) == "Cc" for char in estimate["unit"])
        ):
            return False
    return True


def private_directory_problem(path):
    try:
        stat = path.lstat()
    except OSError:
        return "inaccessible"
    if not path.is_dir() or path.is_symlink():
        return "inaccessible"
    if hasattr(os, "geteuid") and stat.st_uid != os.geteuid():
        return "inaccessible"
    if stat.st_mode & 0o777 != 0o700:
        return "inaccessible"
    return None


def reservation_probe(root):
    try:
        root.lstat()
    except FileNotFoundError:
        parent = root.parent
        while not parent.exists() and parent != parent.parent:
            parent = parent.parent
        if parent.is_dir() and os.access(parent, os.W_OK | os.X_OK):
            return "compatible", []
        return "inaccessible", ["reservation-coordination-inaccessible"]
    except OSError:
        return "inaccessible", ["reservation-coordination-inaccessible"]
    if private_directory_problem(root):
        return "inaccessible", ["reservation-coordination-inaccessible"]
    reservations = root / "reservations"
    if not os.path.lexists(reservations):
        return "compatible", []
    if private_directory_problem(reservations):
        return "inaccessible", ["reservation-store-inaccessible"]

    diagnostics = []
    lock = root / "lock"
    if os.path.lexists(lock) and fcntl is not None:
        flags = os.O_RDWR | getattr(os, "O_NOFOLLOW", 0)
        try:
            lock_stat = lock.lstat()
            if not lock.is_file() or lock.is_symlink() or lock_stat.st_mode & 0o777 != 0o600:
                raise OSError(errno.EACCES, "unsafe reservation lock")
            if hasattr(os, "geteuid") and lock_stat.st_uid != os.geteuid():
                raise OSError(errno.EACCES, "wrong reservation lock owner")
            descriptor = os.open(lock, flags)
        except OSError:
            diagnostics.append("reservation-lock-inaccessible")
        else:
            try:
                try:
                    fcntl.flock(descriptor, fcntl.LOCK_EX | fcntl.LOCK_NB)
                except OSError as error:
                    if error.errno in (errno.EACCES, errno.EAGAIN):
                        diagnostics.append("reservation-locked")
                    else:
                        diagnostics.append("reservation-lock-inaccessible")
                else:
                    fcntl.flock(descriptor, fcntl.LOCK_UN)
            finally:
                os.close(descriptor)

    try:
        entries = sorted(reservations.iterdir())
    except OSError:
        return "inaccessible", sorted(set(diagnostics + ["reservation-store-inaccessible"]))
    for path in entries:
        if path.suffix != ".json":
            continue
        try:
            stat = path.lstat()
            if not path.is_file() or path.is_symlink() or stat.st_mode & 0o777 != 0o600:
                raise ValueError("unsafe reservation file")
            value = parse_json(path.read_bytes())
            if not isinstance(value, dict) or value.get("schema") != RESERVATION_SCHEMA:
                raise ValueError("wrong reservation schema")
            if value.get("reservation_id") != path.stem or not valid_reservation(value):
                raise ValueError("invalid reservation")
        except (OSError, ValueError, UnicodeDecodeError):
            diagnostics.append("reservation-corrupt")
    if diagnostics:
        return "inaccessible", sorted(set(diagnostics))
    return "compatible", []


def parse_args(argv):
    parser = argparse.ArgumentParser(
        description="resolve and validate the canonical sum-route artifact"
    )
    parser.add_argument("--target", required=True, type=Path)
    source = parser.add_mutually_exclusive_group(required=True)
    source.add_argument("--sum-checkout", type=Path)
    source.add_argument("--sum-skill", type=Path)
    parser.add_argument("--routing-policy", type=Path)
    parser.add_argument("--coordination-dir", type=Path)
    parser.add_argument("--timeout-ms", type=int, default=2000)
    args = parser.parse_args(argv)
    if not 1 <= args.timeout_ms <= 10000:
        parser.error("--timeout-ms must be between 1 and 10000")
    return args


def main(argv=None):
    args = parse_args(argv)
    target = args.target.expanduser()
    if not target.is_dir() or not run_git_target_check(target):
        print("sum-route-discover: --target must be inside a Git worktree", file=sys.stderr)
        return 2
    target = target.resolve()

    if args.sum_skill is not None:
        skill = args.sum_skill.expanduser()
        try:
            skill = skill.resolve(strict=True)
        except OSError:
            print("sum-route-discover: --sum-skill does not exist", file=sys.stderr)
            return 2
        if skill.name != "SKILL.md" or skill.parent.parent.name != "skills":
            print("sum-route-discover: --sum-skill must be a skills/*/SKILL.md path", file=sys.stderr)
            return 2
        checkout = skill.parent.parent.parent
    else:
        checkout = args.sum_checkout.expanduser()
    try:
        checkout = checkout.resolve(strict=True)
    except OSError:
        print("sum-route-discover: --sum-checkout does not exist", file=sys.stderr)
        return 2

    route_root = checkout / "tools" / "route"
    artifact = route_root / "target" / "release" / "sum-route"
    policy = args.routing_policy.expanduser() if args.routing_policy else None
    result = {
        "schema": RESULT_SCHEMA,
        "target": str(target),
        "sum_checkout": str(checkout),
        "artifact": str(artifact),
        "routing_policy": str(policy.resolve()) if policy and policy.exists() else None,
        "state": "explicitly-disabled",
        "available": False,
        "contract": None,
        "reservation": "not-requested",
        "diagnostics": [],
    }

    if policy is None:
        print(json.dumps(result, indent=2, sort_keys=True))
        return 0
    if not policy.is_file() or not os.access(policy, os.R_OK):
        print("sum-route-discover: --routing-policy must be a readable file", file=sys.stderr)
        return 2

    package_version = checkout_package(route_root)
    checkout_valid = valid_checkout(route_root)
    if not checkout_valid:
        result["state"] = "incompatible"
        result["diagnostics"] = ["sum-checkout-invalid"]
        print(json.dumps(result, indent=2, sort_keys=True))
        return 0
    if not artifact.is_file() or not os.access(artifact, os.X_OK):
        result["state"] = "absent"
        result["diagnostics"] = ["canonical-artifact-missing-or-not-executable"]
        print(json.dumps(result, indent=2, sort_keys=True))
        return 0

    try:
        expected_digest = source_digest(route_root)
    except OSError:
        result["state"] = "incompatible"
        result["diagnostics"] = ["sum-checkout-unreadable"]
        print(json.dumps(result, indent=2, sort_keys=True))
        return 0

    try:
        completed = run_bounded([str(artifact), "contract"], args.timeout_ms / 1000)
    except OSError:
        result["state"] = "failed"
        result["diagnostics"] = ["contract-probe-start-failed"]
    else:
        if completed["timed_out"]:
            result["state"] = "timed-out"
            result["diagnostics"] = ["contract-probe-timed-out"]
        elif completed["oversized"]:
            result["state"] = "malformed-output"
            result["diagnostics"] = ["contract-output-oversized"]
        elif completed["returncode"] != 0:
            result["state"] = "failed"
            result["diagnostics"] = ["contract-probe-exited-nonzero"]
        else:
            try:
                contract = parse_json(completed["stdout"])
            except (ValueError, UnicodeDecodeError):
                result["state"] = "malformed-output"
                result["diagnostics"] = ["contract-output-not-strict-json"]
            else:
                compatible, diagnostics, contract_value = validate_contract(
                    contract, package_version, expected_digest
                )
                result["contract"] = contract_value
                if not compatible:
                    if any(item == "contract-not-object" or item.endswith("-malformed") for item in diagnostics):
                        result["state"] = "malformed-output"
                    else:
                        result["state"] = "incompatible"
                    result["diagnostics"] = diagnostics
                else:
                    result["state"] = "available"
                    result["available"] = True

    if result["state"] == "available" and args.coordination_dir is not None:
        coordination = Path(os.path.abspath(args.coordination_dir.expanduser()))
        state, diagnostics = reservation_probe(coordination)
        result["reservation"] = state
        if state != "compatible":
            result["state"] = "inaccessible-reservation"
            result["available"] = False
            result["diagnostics"] = diagnostics
    elif args.coordination_dir is not None:
        result["reservation"] = "unchecked"

    print(json.dumps(result, indent=2, sort_keys=True))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
