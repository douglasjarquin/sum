#!/usr/bin/env python3
"""Read-only compatibility probe and bounded invocation owner for sum-route."""

import argparse
import hashlib
import json
import math
import os
from decimal import Decimal
from pathlib import Path
import re
import selectors
import signal
import stat
import subprocess
import sys
import time

if sys.version_info >= (3, 11):
    import tomllib
else:
    tomllib = None

DISCOVERY_SCHEMA = "sum-route-discovery-v1"
INVOCATION_SCHEMA = "sum-route-invocation-v1"
CONTRACT_SCHEMA = "sum-route-contract-v1"
DECISION_SCHEMA = "sum-route-decision-v1"
RESERVATION_SCHEMA = "sum-route-reservation-v1"
EXPECTED_PACKAGE = "sum-route"
EXPECTED_CLI_CONTRACT_VERSION = 1
EXPECTED_OUTPUT_SCHEMA_VERSION = 1
EXPECTED_DIGEST_ALGORITHM = "sha256-length-prefixed-source-v1"
DEFAULT_TIMEOUT_MS = 5000
MAX_CONTRACT_BYTES = 65536
MAX_JSON_DEPTH = 64
ARTIFACT_PARTS = ("tools", "route", "target", "release", "sum-route")
GIT_REPOSITORY_ENVIRONMENT = (
    "GIT_DIR",
    "GIT_WORK_TREE",
    "GIT_COMMON_DIR",
    "GIT_INDEX_FILE",
    "GIT_OBJECT_DIRECTORY",
    "GIT_ALTERNATE_OBJECT_DIRECTORIES",
    "GIT_PREFIX",
    "GIT_SUPER_PREFIX",
    "GIT_CEILING_DIRECTORIES",
    "GIT_DISCOVERY_ACROSS_FILESYSTEM",
)
JSON_NUMBER = re.compile(r"-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?\Z")
DIGEST_RE = re.compile(r"sha256:[0-9a-f]{64}\Z")


class UsageError(Exception):
    pass


class SourceUnsupportedError(Exception):
    pass


class DuplicateKeyError(ValueError):
    pass


def frame_bytes(data):
    return len(data).to_bytes(8, "big") + data


def encoded_relative(path):
    encoded = []
    for part in path.parts:
        try:
            encoded.append(part.encode("utf-8", "strict"))
        except UnicodeEncodeError as error:
            raise SourceUnsupportedError(f"unsupported source path encoding: {path}") from error
    return b"/".join(encoded)


def reject_symlink(path):
    try:
        mode = os.lstat(path).st_mode
    except OSError as error:
        raise SourceUnsupportedError(f"cannot inspect source input {path}: {error}") from error
    if stat.S_ISLNK(mode):
        raise SourceUnsupportedError(f"symlinked source input is unsupported: {path}")
    return mode


def source_digest(checkout):
    """Compute the exact build.rs digest or refuse unsupported source inputs."""
    root = Path(checkout) / "tools" / "route"
    digest_input = bytearray()
    digest_input += frame_bytes(b"sum-route-source-v1")
    for fixed in ("Cargo.toml", "Cargo.lock", "build.rs"):
        path = root / fixed
        mode = reject_symlink(path)
        if not stat.S_ISREG(mode):
            raise SourceUnsupportedError(f"required source input is not a regular file: {path}")
        digest_input += frame_bytes(fixed.encode("utf-8"))
        digest_input += frame_bytes(path.read_bytes())
    src = root / "src"
    mode = reject_symlink(src)
    if not stat.S_ISDIR(mode):
        raise SourceUnsupportedError(f"source input is not a real directory: {src}")

    walk_errors = []

    def onerror(error):
        walk_errors.append(error)

    files = []
    for directory, dirnames, filenames in os.walk(src, topdown=True, onerror=onerror, followlinks=False):
        if walk_errors:
            raise SourceUnsupportedError(f"cannot enumerate source inputs: {walk_errors[0]}")
        dirnames.sort()
        filenames.sort()
        for dirname in dirnames:
            mode = reject_symlink(Path(directory) / dirname)
            if not stat.S_ISDIR(mode):
                raise SourceUnsupportedError(f"unsupported non-directory source input: {Path(directory) / dirname}")
        for filename in filenames:
            path = Path(directory) / filename
            mode = reject_symlink(path)
            if stat.S_ISREG(mode):
                files.append((encoded_relative(path.relative_to(src)), path))
            elif not stat.S_ISLNK(mode):
                continue
    if walk_errors:
        raise SourceUnsupportedError(f"cannot enumerate source inputs: {walk_errors[0]}")
    files.sort(key=lambda item: item[0])
    for relative, path in files:
        digest_input += frame_bytes(relative)
        digest_input += frame_bytes(path.read_bytes())
    return "sha256:" + hashlib.sha256(bytes(digest_input)).hexdigest()


def reject_duplicate_keys(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise DuplicateKeyError(f"duplicate key {key!r}")
        result[key] = value
    return result


def reject_non_finite_constant(_value):
    raise ValueError("non-strict JSON constant")


def strict_float(raw):
    value = Decimal(raw)
    if not value.is_finite():
        raise ValueError("non-finite JSON number")
    return value


def check_json_depth(data, maximum=MAX_JSON_DEPTH):
    depth = 0
    in_string = False
    escaped = False
    for byte in data:
        if in_string:
            if escaped:
                escaped = False
            elif byte == 0x5C:
                escaped = True
            elif byte == 0x22:
                in_string = False
            continue
        if byte == 0x22:
            in_string = True
        elif byte in (0x7B, 0x5B):
            depth += 1
            if depth > maximum:
                raise ValueError("JSON nesting depth exceeds the discovery bound")
        elif byte in (0x7D, 0x5D):
            depth -= 1


def parse_json(data):
    if len(data) > MAX_CONTRACT_BYTES:
        raise ValueError("JSON input exceeds the discovery byte bound")
    check_json_depth(data)
    return json.loads(
        data,
        object_pairs_hook=reject_duplicate_keys,
        parse_constant=reject_non_finite_constant,
        parse_float=strict_float,
        parse_int=int,
    )


def decimal_json_lexeme(value):
    if not value.is_finite():
        raise ValueError("non-finite decimal")
    rendered = str(value)
    if not JSON_NUMBER.fullmatch(rendered):
        raise ValueError("decimal is not representable as strict JSON")
    return rendered


def strict_json_dumps(value):
    if value is None:
        return "null"
    if value is True:
        return "true"
    if value is False:
        return "false"
    if type(value) is int:
        return str(value)
    if type(value) is float:
        if not math.isfinite(value):
            raise ValueError("non-finite float")
        return json.dumps(value, allow_nan=False, separators=(",", ":"))
    if isinstance(value, Decimal):
        return decimal_json_lexeme(value)
    if type(value) is str:
        return json.dumps(value, ensure_ascii=False, allow_nan=False, separators=(",", ":"))
    if type(value) is list:
        return "[" + ",".join(strict_json_dumps(item) for item in value) + "]"
    if type(value) is dict:
        items = []
        for key in sorted(value):
            if type(key) is not str:
                raise ValueError("non-string JSON object key")
            items.append(strict_json_dumps(key) + ":" + strict_json_dumps(value[key]))
        return "{" + ",".join(items) + "}"
    raise ValueError(f"unsupported JSON value type {type(value).__name__}")


def emit_result(result):
    try:
        output = strict_json_dumps(result).encode("utf-8")
    except (ValueError, TypeError, RecursionError, MemoryError):
        output = b""
    if len(output) > MAX_CONTRACT_BYTES or not output:
        fallback = {
            "schema": result.get("schema", DISCOVERY_SCHEMA),
            "state": "malformed-output",
            "available": False,
            "artifact": result.get("artifact"),
            "diagnostics": ["json-output-oversized-or-unserializable"],
        }
        output = strict_json_dumps(fallback).encode("utf-8")
    print(output.decode("utf-8"))


def kill_process_group(process):
    try:
        os.killpg(process.pid, signal.SIGKILL)
    except ProcessLookupError:
        return
    except PermissionError:
        try:
            process.kill()
        except ProcessLookupError:
            pass


def run_bounded(command, timeout_ms):
    started = time.monotonic()
    try:
        process = subprocess.Popen(
            command,
            stdin=subprocess.DEVNULL,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            start_new_session=True,
        )
    except (OSError, ValueError) as error:
        return {
            "timed_out": False,
            "exit_code": None,
            "stdout": b"",
            "stderr": str(error).encode("utf-8", "replace"),
            "elapsed_ms": int((time.monotonic() - started) * 1000),
            "output_limited": False,
        }

    deadline = started + timeout_ms / 1000.0
    stdout = bytearray()
    stderr = bytearray()
    output_limited = False
    timed_out = False
    selector = selectors.DefaultSelector()
    streams = ((process.stdout, stdout), (process.stderr, stderr))
    try:
        for stream, _buffer in streams:
            os.set_blocking(stream.fileno(), False)
            selector.register(stream.fileno(), selectors.EVENT_READ, stream)
        while selector.get_map():
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                timed_out = True
                kill_process_group(process)
                break
            events = selector.select(remaining)
            if not events:
                timed_out = True
                kill_process_group(process)
                break
            for key, _mask in events:
                stream = key.data
                buffer = stdout if stream is process.stdout else stderr
                allowance = MAX_CONTRACT_BYTES + 1 - len(buffer)
                if allowance <= 0:
                    output_limited = True
                    continue
                try:
                    chunk = os.read(key.fd, min(65536, allowance))
                except BlockingIOError:
                    continue
                except OSError:
                    chunk = b""
                if chunk:
                    buffer.extend(chunk)
                    if len(buffer) > MAX_CONTRACT_BYTES:
                        output_limited = True
                else:
                    try:
                        selector.unregister(key.fd)
                    except KeyError:
                        pass
            if output_limited:
                kill_process_group(process)
                break

        if not timed_out and not output_limited:
            remaining = deadline - time.monotonic()
            try:
                process.wait(timeout=max(remaining, 0))
            except subprocess.TimeoutExpired:
                timed_out = True
                kill_process_group(process)
        if timed_out or output_limited:
            process.wait()
    finally:
        selector.close()

    stdout = stdout[:MAX_CONTRACT_BYTES]
    stderr = stderr[:MAX_CONTRACT_BYTES]
    return {
        "timed_out": timed_out,
        "exit_code": process.returncode,
        "stdout": bytes(stdout),
        "stderr": bytes(stderr),
        "elapsed_ms": int((time.monotonic() - started) * 1000),
        "output_limited": output_limited,
    }


def scrubbed_git_environment():
    environment = os.environ.copy()
    for key in GIT_REPOSITORY_ENVIRONMENT:
        environment.pop(key, None)
    return environment


def validate_git_worktree(target):
    command = ["git", "-C", str(target), "rev-parse", "--show-toplevel"]
    try:
        completed = subprocess.run(
            command,
            stdin=subprocess.DEVNULL,
            stdout=subprocess.PIPE,
            stderr=subprocess.DEVNULL,
            env=scrubbed_git_environment(),
            timeout=2,
            check=False,
        )
    except (OSError, subprocess.TimeoutExpired) as error:
        raise UsageError(f"target is not inside a valid Git worktree: {error}") from error
    if completed.returncode != 0 or len(completed.stdout) > 4096:
        raise UsageError("target is not inside a valid Git worktree")
    try:
        text = completed.stdout.decode("utf-8", "strict")
    except UnicodeDecodeError as error:
        raise UsageError("target Git worktree path is not valid UTF-8") from error
    lines = text.splitlines()
    if len(lines) != 1 or not lines[0]:
        raise UsageError("target Git worktree resolution is malformed")
    try:
        root = Path(lines[0]).resolve(strict=True)
    except (OSError, RuntimeError) as error:
        raise UsageError(f"target Git worktree cannot be resolved: {error}") from error
    try:
        target.relative_to(root)
    except ValueError as error:
        raise UsageError("target is outside its resolved Git worktree") from error


def resolve_existing_directory(value, what):
    try:
        resolved = Path(value).expanduser().resolve(strict=True)
    except (OSError, RuntimeError) as error:
        raise UsageError(f"{what} cannot be resolved: {error}") from error
    if not resolved.is_dir():
        raise UsageError(f"{what} is not a directory")
    return resolved


def resolve_checkout(args):
    explicit_checkout = None
    explicit_skill_checkout = None
    if args.sum_checkout:
        explicit_checkout = resolve_existing_directory(args.sum_checkout, "explicit Sum checkout")
    if args.sum_skill:
        try:
            skill = Path(args.sum_skill).expanduser().resolve(strict=True)
        except (OSError, RuntimeError) as error:
            raise UsageError(f"explicit Sum skill cannot be resolved: {error}") from error
        if skill.name != "SKILL.md" or skill.parent.parent.name != "skills":
            raise UsageError("--sum-skill must resolve to skills/<name>/SKILL.md")
        explicit_skill_checkout = skill.parent.parent.parent
    if explicit_checkout and explicit_skill_checkout and explicit_checkout != explicit_skill_checkout:
        raise UsageError("--sum-checkout and --sum-skill identify different Sum checkouts")
    checkout = explicit_checkout or explicit_skill_checkout
    if checkout is None:
        raise UsageError("pass --sum-checkout or an explicit --sum-skill reference")
    return checkout


def package_release(checkout):
    manifest = Path(checkout) / "tools" / "route" / "Cargo.toml"
    try:
        data = tomllib.loads(manifest.read_text(encoding="utf-8"))
    except (OSError, UnicodeDecodeError, tomllib.TOMLDecodeError) as error:
        raise UsageError(f"cannot parse the sum-route manifest: {error}") from error
    package = data.get("package")
    if not isinstance(package, dict):
        raise UsageError("sum-route manifest lacks a package table")
    return package.get("name"), package.get("version")


def validate_checkout(checkout):
    route = Path(checkout) / "tools" / "route"
    required = [
        route / "Cargo.toml",
        route / "Cargo.lock",
        route / "build.rs",
        route / "src",
    ]
    for path in required:
        try:
            mode = os.stat(path).st_mode
        except OSError as error:
            raise UsageError(f"applicable checkout lacks {path}: {error}") from error
        wanted = stat.S_ISDIR(mode) if path.name == "src" else stat.S_ISREG(mode)
        if not wanted:
            raise UsageError(f"applicable checkout source input has the wrong type: {path}")
    name, version = package_release(checkout)
    if name != EXPECTED_PACKAGE or not isinstance(version, str) or not version:
        raise UsageError("applicable checkout does not contain the expected sum-route package")
    return version


def canonical_artifact(checkout):
    """Return the canonical artifact path, rejecting symlink traversal components."""
    canonical = Path(checkout).joinpath(*ARTIFACT_PARTS)
    artifact = Path(checkout)
    missing = False
    for index, part in enumerate(ARTIFACT_PARTS):
        artifact = artifact / part
        try:
            mode = os.lstat(artifact).st_mode
        except FileNotFoundError:
            missing = True
            break
        except OSError as error:
            return canonical, "unsafe", f"canonical-artifact-uninspectable:{error.errno}"
        if stat.S_ISLNK(mode):
            return canonical, "unsafe", "canonical-artifact-symlink-unsafe"
        final = index == len(ARTIFACT_PARTS) - 1
        if final:
            if not stat.S_ISREG(mode):
                return canonical, "unsafe", "canonical-artifact-not-regular"
        elif not stat.S_ISDIR(mode):
            return canonical, "unsafe", "canonical-artifact-parent-not-directory"
    if missing:
        return canonical, "absent", "canonical-artifact-absent"
    if not os.access(artifact, os.X_OK):
        return canonical, "unsafe", "canonical-artifact-not-executable"
    return canonical, "present", None


def contract_valid(contract):
    if type(contract) is not dict:
        return "contract-root-malformed"
    required_strings = {
        "schema": CONTRACT_SCHEMA,
        "package": EXPECTED_PACKAGE,
        "decision_schema": DECISION_SCHEMA,
        "reservation_schema": RESERVATION_SCHEMA,
        "source_digest_algorithm": EXPECTED_DIGEST_ALGORITHM,
    }
    for key, expected in required_strings.items():
        if type(contract.get(key)) is not str or not contract[key]:
            return f"contract-{key.replace('_', '-')}-malformed"
        if contract[key] != expected:
            return f"contract-{key.replace('_', '-')}-mismatch"
    if type(contract.get("package_version")) is not str or not contract["package_version"]:
        return "contract-package-version-malformed"
    for key, expected in (
        ("cli_contract_version", EXPECTED_CLI_CONTRACT_VERSION),
        ("output_schema_version", EXPECTED_OUTPUT_SCHEMA_VERSION),
    ):
        if type(contract.get(key)) is not int:
            return f"contract-{key.replace('_', '-')}-malformed"
        if contract[key] != expected:
            return f"contract-{key.replace('_', '-')}-mismatch"
    digest = contract.get("source_digest")
    if type(digest) is not str or not DIGEST_RE.fullmatch(digest):
        return "contract-source-digest-malformed"
    return None


def writable_parent_for_new_coordination(path):
    parent = path.parent
    return parent.is_dir() and not parent.is_symlink() and os.access(parent, os.W_OK | os.X_OK)


def classify_reservation_error(stderr):
    text = stderr.decode("utf-8", "replace").lower()
    if "lock is held" in text:
        return "reservation-locked"
    if "reservation-store-malformed" in text or "reservation-malformed" in text or "cannot read reservation" in text:
        return "reservation-corrupt"
    if "reservations directory" in text or "cannot read reservations" in text:
        return "reservation-store-inaccessible"
    if "coordination directory" in text:
        return "reservation-coordination-inaccessible"
    if "reservation lock" in text:
        return "reservation-lock-inaccessible"
    return "reservation-inaccessible"


def reservation_compatibility(artifact, coordination, timeout_ms):
    path = Path(coordination).expanduser()
    try:
        mode = os.lstat(path).st_mode
    except FileNotFoundError:
        if writable_parent_for_new_coordination(path):
            return "compatible", []
        return "incompatible", ["reservation-coordination-inaccessible"]
    except OSError:
        return "incompatible", ["reservation-coordination-inaccessible"]
    if stat.S_ISLNK(mode) or not stat.S_ISDIR(mode):
        return "incompatible", ["reservation-coordination-inaccessible"]
    completed = run_bounded(
        [str(artifact), "check-reservations", "--coordination-dir", str(path)], timeout_ms
    )
    if completed["timed_out"]:
        return "incompatible", ["reservation-check-timed-out"]
    if completed["output_limited"]:
        return "incompatible", ["reservation-check-output-oversized"]
    if completed["exit_code"] == 0:
        return "compatible", []
    return "incompatible", [classify_reservation_error(completed["stderr"])]


def result_base(artifact):
    return {
        "schema": DISCOVERY_SCHEMA,
        "artifact": str(artifact) if artifact is not None else None,
        "available": False,
        "state": "failed",
        "helper": None,
        "contract": None,
        "reservation": "not-probed",
        "diagnostics": [],
    }


def probe(args):
    target = resolve_existing_directory(args.target, "target")
    validate_git_worktree(target)
    checkout = resolve_checkout(args)
    package_version = validate_checkout(checkout)
    artifact, artifact_state, artifact_diagnostic = canonical_artifact(checkout)
    result = result_base(artifact)
    result["target"] = str(target)
    result["sum_checkout"] = str(checkout)
    result["routing_policy"] = args.routing_policy
    if not args.routing_policy:
        result["state"] = "explicitly-disabled"
        result["diagnostics"] = ["routing-policy-not-configured"]
        return result, artifact, checkout
    if artifact_state == "absent":
        result["state"] = "absent"
        result["diagnostics"] = [artifact_diagnostic]
        return result, artifact, checkout
    if artifact_state == "unsafe":
        result["state"] = "incompatible"
        result["diagnostics"] = [artifact_diagnostic]
        return result, artifact, checkout

    completed = run_bounded([str(artifact), "contract"], args.timeout_ms)
    result["helper"] = {
        "exit_code": completed["exit_code"],
        "elapsed_ms": completed["elapsed_ms"],
        "stderr": completed["stderr"].decode("utf-8", "replace"),
    }
    if completed["timed_out"]:
        result["state"] = "timed-out"
        result["diagnostics"] = ["contract-probe-timed-out"]
        return result, artifact, checkout
    if completed["output_limited"] or len(completed["stdout"]) > MAX_CONTRACT_BYTES:
        result["state"] = "malformed-output"
        result["diagnostics"] = ["contract-output-oversized"]
        return result, artifact, checkout
    if completed["exit_code"] != 0:
        result["state"] = "failed"
        result["diagnostics"] = ["contract-probe-nonzero-exit"]
        return result, artifact, checkout
    try:
        contract = parse_json(completed["stdout"])
    except (ValueError, DuplicateKeyError, RecursionError, MemoryError, OverflowError, UnicodeDecodeError) as error:
        result["state"] = "malformed-output"
        result["diagnostics"] = [f"contract-json-malformed:{type(error).__name__}"]
        return result, artifact, checkout
    result["contract"] = contract
    invalid = contract_valid(contract)
    if invalid:
        result["state"] = "malformed-output" if invalid.endswith("-malformed") else "incompatible"
        result["diagnostics"] = [invalid]
        return result, artifact, checkout
    if contract["package_version"] != package_version:
        result["state"] = "incompatible"
        result["diagnostics"] = ["contract-package-version-mismatch"]
        return result, artifact, checkout
    try:
        digest = source_digest(checkout)
    except (SourceUnsupportedError, OSError) as error:
        result["state"] = "incompatible"
        result["diagnostics"] = [f"sum-checkout-unsupported-source:{type(error).__name__}"]
        return result, artifact, checkout
    if contract["source_digest"] != digest:
        result["state"] = "incompatible"
        result["diagnostics"] = ["contract-source-digest-mismatch"]
        return result, artifact, checkout

    reservation_state = "not-requested"
    reservation_diagnostics = []
    if args.coordination_dir:
        reservation_state, reservation_diagnostics = reservation_compatibility(
            artifact, args.coordination_dir, args.timeout_ms
        )
    result["reservation"] = reservation_state
    if reservation_state == "incompatible":
        result["state"] = "inaccessible-reservation"
        result["diagnostics"] = reservation_diagnostics
        return result, artifact, checkout
    result["state"] = "available"
    result["available"] = True
    result["diagnostics"] = []
    return result, artifact, checkout


def strings_only(value):
    return type(value) is list and all(type(item) is str for item in value)


def valid_reservation_output(value):
    return (
        type(value) is dict
        and value.get("schema") == RESERVATION_SCHEMA
        and type(value.get("reservation_id")) is str
        and type(value.get("state")) is str
    )


def validate_invocation_output(command, argv, output, exit_code):
    if command in {"reserve", "commit", "release", "reconcile"}:
        return valid_reservation_output(output)
    if command == "reservations":
        return type(output) is list and all(valid_reservation_output(item) for item in output)
    if command == "check-reservations":
        return type(output) is dict and output.get("state") == "compatible"
    if command == "inspect":
        return (
            type(output) is dict
            and type(output.get("template")) is str
            and type(output.get("template_revision")) is str
            and type(output.get("launch_digest")) is str
        )
    if command in {"explain", "select"}:
        if "--json" not in argv and command == "explain":
            return False
        if type(output) is not dict or output.get("schema") != DECISION_SCHEMA:
            return False
        if type(output.get("role")) is not str or type(output.get("outcome")) is not str:
            return False
        if not strings_only(output.get("reasons")) or not strings_only(output.get("observations")):
            return False
        if exit_code == 0:
            return output.get("outcome") == "selected"
        if exit_code == 3:
            return output.get("outcome") == "no-eligible-route"
    return type(output) is dict


def invocation_fallback_state(discovery):
    return {
        "schema": INVOCATION_SCHEMA,
        "state": discovery["state"],
        "available": False,
        "artifact": discovery["artifact"],
        "exit_code": None,
        "output": None,
        "diagnostics": list(discovery["diagnostics"]),
    }


def invoke(args, artifact, discovery):
    argv = list(args.invoke_args)
    command = argv[0] if argv else ""
    allowed = {
        "inspect",
        "explain",
        "select",
        "reserve",
        "commit",
        "release",
        "reconcile",
        "reservations",
        "check-reservations",
    }
    if command not in allowed:
        raise UsageError("--invoke needs an inspect, explain, select, or admission subcommand")
    if not discovery["available"]:
        return invocation_fallback_state(discovery), 0
    completed = run_bounded([str(artifact)] + argv, args.timeout_ms)
    result = {
        "schema": INVOCATION_SCHEMA,
        "state": "failed",
        "available": True,
        "artifact": str(artifact),
        "exit_code": completed["exit_code"],
        "output": None,
        "diagnostics": [],
    }
    if completed["timed_out"]:
        result["state"] = "timed-out"
        result["diagnostics"] = ["helper-invocation-timed-out"]
        if command in {"reserve", "commit", "release", "reconcile"}:
            result["diagnostics"].append("reservation-effect-uncertain-reconcile-required")
        return result, 2
    if completed["exit_code"] is None:
        result["state"] = "failed"
        result["diagnostics"] = ["helper-invocation-spawn-failed"]
        return result, 2
    if completed["output_limited"] or len(completed["stdout"]) > MAX_CONTRACT_BYTES:
        result["state"] = "malformed-output"
        result["diagnostics"] = ["helper-output-oversized"]
        return result, 2
    structured_status = completed["exit_code"] == 0 or (
        command in {"explain", "select"} and completed["exit_code"] == 3
    )
    if not structured_status:
        stderr = completed["stderr"].decode("utf-8", "replace").strip()
        result["diagnostics"] = ["helper-invocation-failed" + (f":{stderr[:160]}" if stderr else "")]
        return result, 2
    try:
        output = parse_json(completed["stdout"])
    except (ValueError, DuplicateKeyError, RecursionError, MemoryError, OverflowError, UnicodeDecodeError) as error:
        result["state"] = "malformed-output"
        result["diagnostics"] = [f"helper-json-malformed:{type(error).__name__}"]
        return result, 2
    if not validate_invocation_output(command, argv, output, completed["exit_code"]):
        result["state"] = "malformed-output"
        result["diagnostics"] = ["helper-output-schema-mismatch"]
        return result, 2
    result["output"] = output
    if completed["exit_code"] == 0:
        result["state"] = "completed"
        return result, 0
    if command in {"explain", "select"} and completed["exit_code"] == 3:
        result["state"] = "no-eligible"
        return result, 3
    result["state"] = "failed"
    stderr = completed["stderr"].decode("utf-8", "replace").strip()
    result["diagnostics"] = ["helper-invocation-failed" + (f":{stderr[:160]}" if stderr else "")]
    return result, 2


def split_invocation(argv):
    if "--invoke" not in argv:
        return argv, None
    index = argv.index("--invoke")
    invocation = argv[index + 1 :]
    if invocation and invocation[0] == "--":
        invocation = invocation[1:]
    return argv[:index], invocation


def parse_args(argv):
    argv, invocation = split_invocation(argv)
    parser = argparse.ArgumentParser(
        description="Resolve and validate the canonical checkout-scoped sum-route artifact.",
        epilog="Append --invoke SUBCOMMAND [ARGS...] as the final arguments to run one bounded helper invocation through the verified canonical artifact.",
    )
    parser.add_argument("--target", required=True, help="target worktree path")
    parser.add_argument("--sum-checkout", help="explicit applicable Sum checkout")
    parser.add_argument("--sum-skill", help="explicit skills/<name>/SKILL.md reference")
    parser.add_argument("--routing-policy", help="private routing policy opt-in")
    parser.add_argument("--coordination-dir", help="caller-owned admission directory to inspect")
    parser.add_argument("--timeout-ms", type=int, default=DEFAULT_TIMEOUT_MS, help="bounded helper timeout")
    args = parser.parse_args(argv)
    args.invoke_args = invocation
    if args.timeout_ms <= 0 or args.timeout_ms > 60000:
        raise UsageError("--timeout-ms must be between 1 and 60000")
    return args


def main(argv=None):
    args = parse_args(sys.argv[1:] if argv is None else argv)
    if tomllib is None:
        print(
            "sum-route discovery requires Python 3.11 or newer for tomllib; use a Python 3.11+ interpreter",
            file=sys.stderr,
        )
        return 2
    try:
        discovery, artifact, _checkout = probe(args)
        if args.invoke_args is None:
            emit_result(discovery)
            return 0
        invocation, status = invoke(args, artifact, discovery)
        emit_result(invocation)
        return status
    except UsageError as error:
        print(f"sum-route discovery: {error}", file=sys.stderr)
        return 2


if __name__ == "__main__":
    sys.exit(main())
