#!/usr/bin/env python3
"""Read-only compatibility probe and bounded invocation owner for sum-route."""

import argparse
import hashlib
import json
import math
import os
from decimal import Decimal, DecimalException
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
RECOVERY_INPUT_SCHEMA = "sum-route-recovery-input-v1"
RECOVERY_SCHEMA = "sum-route-recovery-decision-v1"
EXPECTED_PACKAGE = "sum-route"
EXPECTED_CLI_CONTRACT_VERSION = 2
EXPECTED_OUTPUT_SCHEMA_VERSION = 1
EXPECTED_DIGEST_ALGORITHM = "sha256-length-prefixed-source-v1"
DEFAULT_TIMEOUT_MS = 5000
DEFAULT_LIVE_TIMEOUT_MS = 60000
MAX_TIMEOUT_MS = 60000
MAX_CONTRACT_BYTES = 65536
MAX_JSON_DEPTH = 64
HELPERS_INPUT_JSON_DEPTH = 127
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


class DeadlineExpired(Exception):
    pass


class DuplicateKeyError(ValueError):
    pass


def check_deadline(deadline):
    if deadline is not None and time.monotonic() >= deadline:
        raise DeadlineExpired("shared monotonic deadline expired")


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


def source_digest(checkout, deadline=None):
    """Compute the exact build.rs digest or refuse unsupported source inputs."""
    root = Path(checkout) / "tools" / "route"
    digest = hashlib.sha256()

    def frame(data):
        digest.update(len(data).to_bytes(8, "big"))
        digest.update(data)

    def hash_file(path):
        flags = os.O_RDONLY | os.O_NOFOLLOW
        if hasattr(os, "O_NONBLOCK"):
            flags |= os.O_NONBLOCK
        if hasattr(os, "O_CLOEXEC"):
            flags |= os.O_CLOEXEC
        try:
            descriptor = os.open(path, flags)
        except OSError as error:
            raise SourceUnsupportedError(f"cannot read source input {path}: {error}") from error
        try:
            info = os.fstat(descriptor)
            if not stat.S_ISREG(info.st_mode):
                raise SourceUnsupportedError(f"source input is not a regular file: {path}")
            remaining = info.st_size
            digest.update(remaining.to_bytes(8, "big"))
            while remaining:
                check_deadline(deadline)
                chunk = os.read(descriptor, min(1024 * 1024, remaining))
                if not chunk:
                    raise SourceUnsupportedError(f"source input changed during verification: {path}")
                digest.update(chunk)
                remaining -= len(chunk)
                check_deadline(deadline)
            if os.read(descriptor, 1):
                raise SourceUnsupportedError(f"source input changed during verification: {path}")
        finally:
            os.close(descriptor)

    check_deadline(deadline)
    frame(b"sum-route-source-v1")
    for fixed in ("Cargo.toml", "Cargo.lock", "build.rs"):
        check_deadline(deadline)
        path = root / fixed
        mode = reject_symlink(path)
        if not stat.S_ISREG(mode):
            raise SourceUnsupportedError(f"required source input is not a regular file: {path}")
        frame(fixed.encode("utf-8"))
        hash_file(path)
    src = root / "src"
    mode = reject_symlink(src)
    if not stat.S_ISDIR(mode):
        raise SourceUnsupportedError(f"source input is not a real directory: {src}")

    walk_errors = []

    def onerror(error):
        walk_errors.append(error)

    files = []
    for directory, dirnames, filenames in os.walk(src, topdown=True, onerror=onerror, followlinks=False):
        check_deadline(deadline)
        if walk_errors:
            raise SourceUnsupportedError(f"cannot enumerate source inputs: {walk_errors[0]}")
        dirnames.sort()
        filenames.sort()
        for dirname in dirnames:
            check_deadline(deadline)
            mode = reject_symlink(Path(directory) / dirname)
            if not stat.S_ISDIR(mode):
                raise SourceUnsupportedError(f"unsupported non-directory source input: {Path(directory) / dirname}")
        for filename in filenames:
            check_deadline(deadline)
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
        check_deadline(deadline)
        frame(relative)
        hash_file(path)
    check_deadline(deadline)
    return "sha256:" + digest.hexdigest()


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
    try:
        value = Decimal(raw)
    except DecimalException as error:
        raise ValueError("unsupported JSON number") from error
    if not value.is_finite():
        raise ValueError("non-finite JSON number")
    return value


U64_MAX = (1 << 64) - 1
I32_MIN = -(1 << 31)
I32_MAX = (1 << 31) - 1


def significand_step(value, digit):
    if value > (U64_MAX - digit) // 10:
        return None
    return value * 10 + digit


def serde_json_number_parts(raw):
    """Return serde_json's non-float-roundtrip significand and decimal exponent."""
    index = 1 if raw.startswith("-") else 0
    significand = int(raw[index])
    index += 1
    exponent = 0
    if significand != 0:
        while index < len(raw) and raw[index].isdigit():
            digit = ord(raw[index]) - ord("0")
            stepped = significand_step(significand, digit)
            if stepped is None:
                while index < len(raw) and raw[index].isdigit():
                    exponent += 1
                    index += 1
                break
            significand = stepped
            index += 1
    if index < len(raw) and raw[index] == ".":
        index += 1
        fractional_exponent = 0
        while index < len(raw) and raw[index].isdigit():
            digit = ord(raw[index]) - ord("0")
            stepped = significand_step(significand, digit)
            if stepped is None:
                while index < len(raw) and raw[index].isdigit():
                    index += 1
                break
            significand = stepped
            fractional_exponent -= 1
            index += 1
        exponent += fractional_exponent
    if index < len(raw) and raw[index] in "eE":
        index += 1
        positive_exponent = True
        if raw[index] in "+-":
            positive_exponent = raw[index] == "+"
            index += 1
        explicit = 0
        overflowed = False
        while index < len(raw) and raw[index].isdigit():
            digit = ord(raw[index]) - ord("0")
            if not overflowed:
                if explicit > (I32_MAX - digit) // 10:
                    overflowed = True
                else:
                    explicit = explicit * 10 + digit
            index += 1
        if overflowed:
            if significand != 0 and positive_exponent:
                raise ValueError("JSON number out of range")
            return 0, 0
        if positive_exponent:
            exponent = min(I32_MAX, exponent + explicit)
        else:
            exponent = max(I32_MIN, exponent - explicit)
    return significand, exponent


def serde_json_f64_finite(significand, exponent):
    converted = float(significand)
    while True:
        magnitude = abs(exponent)
        if magnitude < 309:
            power = float(f"1e{magnitude}")
            if exponent >= 0:
                converted *= power
                if math.isinf(converted):
                    return False
            else:
                converted /= power
            return math.isfinite(converted)
        if converted == 0.0:
            return True
        if exponent >= 0:
            return False
        converted /= 1e308
        exponent += 308


def reject_non_finite_f64(raw):
    try:
        significand, exponent = serde_json_number_parts(raw)
    except (IndexError, ValueError) as error:
        raise ValueError("JSON number out of range") from error
    if not serde_json_f64_finite(significand, exponent):
        raise ValueError("JSON number out of range")


def shape_float(raw):
    try:
        value = Decimal(raw)
    except DecimalException as error:
        mantissa, separator, exponent = raw.lower().partition("e")
        significand = mantissa.lstrip("-").replace(".", "")
        if separator and (exponent.startswith("-") or not any(digit != "0" for digit in significand)):
            return Decimal(0)
        raise ValueError("JSON number out of range") from error
    if not value.is_finite():
        raise ValueError("non-finite JSON number")
    reject_non_finite_f64(raw)
    return value


def shape_int(raw):
    value = int(raw)
    negative = raw.startswith("-")
    if (not negative and value <= (1 << 64) - 1) or (negative and value != 0 and value >= -(1 << 63)):
        return value
    reject_non_finite_f64(raw)
    return Decimal(raw)


def require_json_string(text):
    try:
        text.encode("utf-8", "strict")
    except UnicodeEncodeError as error:
        raise ValueError("JSON string is not Unicode scalar text") from error


def validate_shape_scalars(value, deadline=None):
    check_deadline(deadline)
    if type(value) is ShapeObject:
        for key, item in value.pairs:
            require_json_string(key)
            validate_shape_scalars(item, deadline)
    elif type(value) is list:
        for item in value:
            validate_shape_scalars(item, deadline)
    elif type(value) is str:
        require_json_string(value)


def check_json_depth(data, maximum=MAX_JSON_DEPTH, deadline=None):
    depth = 0
    in_string = False
    escaped = False
    for index, byte in enumerate(data):
        if index & 4095 == 0:
            check_deadline(deadline)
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


def parse_json(data, maximum=MAX_CONTRACT_BYTES):
    if len(data) > maximum:
        raise ValueError("JSON input exceeds the discovery byte bound")
    # Helper output is UTF-8 JSON. Python's bytes decoder otherwise silently
    # accepts UTF-16/32, whose NUL bytes would bypass the raw structural scan.
    text = data.decode("utf-8", "strict")
    if text.startswith("\ufeff"):
        raise UnicodeDecodeError("utf-8", data, 0, 1, "byte-order mark is not part of the wire format")
    # One enclosing discovery/invocation level is added before emission, so
    # accepted helper payloads must leave room for that frame within depth 64.
    check_json_depth(data, MAX_JSON_DEPTH - 1)
    return json.loads(
        text,
        object_pairs_hook=reject_duplicate_keys,
        parse_constant=reject_non_finite_constant,
        parse_float=strict_float,
        parse_int=int,
    )


class ShapeObject:
    def __init__(self, pairs):
        self.pairs = pairs


def parse_json_shape(data, maximum=MAX_CONTRACT_BYTES, depth_maximum=MAX_JSON_DEPTH - 1, deadline=None):
    if len(data) > maximum:
        raise ValueError("JSON input exceeds the discovery byte bound")
    check_deadline(deadline)
    text = data.decode("utf-8", "strict")
    check_deadline(deadline)
    if text.startswith("\ufeff"):
        raise UnicodeDecodeError("utf-8", data, 0, 1, "byte-order mark is not part of the wire format")
    check_json_depth(data, depth_maximum, deadline)
    shape = json.loads(
        text,
        object_pairs_hook=ShapeObject,
        parse_constant=reject_non_finite_constant,
        parse_float=shape_float,
        parse_int=shape_int,
    )
    check_deadline(deadline)
    validate_shape_scalars(shape, deadline)
    check_deadline(deadline)
    return shape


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


def json_depth(value):
    if type(value) is list:
        return 1 + max((json_depth(item) for item in value), default=0)
    if type(value) is dict:
        return 1 + max((json_depth(item) for item in value.values()), default=0)
    return 0


def invocation_fallback(result, diagnostic):
    return {
        "schema": INVOCATION_SCHEMA,
        "state": "malformed-output",
        "available": bool(result.get("available")),
        "artifact": result.get("artifact"),
        "exit_code": result.get("exit_code"),
        "output": None,
        "diagnostics": [diagnostic],
    }


def invocation_timeout_fallback(result, mutation_uncertain=False):
    diagnostics = ["helper-response-validation-timed-out"]
    if mutation_uncertain:
        diagnostics.append("reservation-effect-uncertain-reconcile-required")
    return {
        "schema": INVOCATION_SCHEMA,
        "state": "timed-out",
        "available": bool(result.get("available")),
        "artifact": result.get("artifact"),
        "exit_code": result.get("exit_code"),
        "output": None,
        "diagnostics": diagnostics,
    }


def discovery_fallback(result, diagnostic):
    return {
        "schema": result.get("schema", DISCOVERY_SCHEMA),
        "state": "malformed-output",
        "available": False,
        "target": result.get("target"),
        "sum_checkout": result.get("sum_checkout"),
        "routing_policy": result.get("routing_policy"),
        "artifact": result.get("artifact"),
        "helper": None,
        "contract": None,
        "reservation": None,
        "diagnostics": [diagnostic],
    }


def write_stdout_frame(output):
    sys.stdout.buffer.write(output + b"\n")
    sys.stdout.buffer.flush()


def bounded_fallback_frame(fallback):
    output = strict_json_dumps(fallback).encode("utf-8")
    if len(output) + 1 > MAX_CONTRACT_BYTES or json_depth(fallback) > MAX_JSON_DEPTH:
        # Keep every required key present while dropping only overlong
        # path-like values that make the bounded frame impossible.
        for key in ("artifact", "target", "sum_checkout", "routing_policy"):
            fallback[key] = None
            output = strict_json_dumps(fallback).encode("utf-8")
            if len(output) + 1 <= MAX_CONTRACT_BYTES and json_depth(fallback) <= MAX_JSON_DEPTH:
                break
    return output


def emit_result(result, mutation_uncertain=False, deadline=None, timeout_fallback=None):
    """Emit one UTF-8 frame whose newline-inclusive bytes and depth are bounded.

    Return False when the requested result could not be represented or its
    deadline expired before emission and a fallback was emitted instead.
    """
    try:
        output = strict_json_dumps(result).encode("utf-8")
        representable = bool(output) and json_depth(result) <= MAX_JSON_DEPTH
    except (ValueError, TypeError, RecursionError, MemoryError):
        output = b""
        representable = False
    if not representable or len(output) + 1 > MAX_CONTRACT_BYTES:
        diagnostic = "json-output-oversized-or-unserializable"
        if result.get("schema") == INVOCATION_SCHEMA:
            fallback = invocation_fallback(result, diagnostic)
            if mutation_uncertain:
                fallback["diagnostics"].append("reservation-effect-uncertain-reconcile-required")
        else:
            fallback = discovery_fallback(result, diagnostic)
        write_stdout_frame(bounded_fallback_frame(fallback))
        return False
    try:
        check_deadline(deadline)
    except DeadlineExpired:
        if timeout_fallback is not None:
            write_stdout_frame(bounded_fallback_frame(timeout_fallback()))
        return False
    write_stdout_frame(output)
    return True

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


def run_bounded(command, timeout_ms, deadline=None):
    started = time.monotonic()
    if deadline is None:
        deadline = started + timeout_ms / 1000.0
    if deadline <= started:
        return {
            "timed_out": True,
            "exit_code": None,
            "stdout": b"",
            "stderr": b"",
            "elapsed_ms": 0,
            "output_limited": False,
            "spawned": False,
        }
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
            "spawned": False,
        }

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
        "spawned": True,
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
    root = canonical_existing_path(lines[0], "dir")
    if root is None:
        raise UsageError("target Git worktree cannot be resolved")
    root = Path(root)
    try:
        target.relative_to(root)
    except ValueError as error:
        raise UsageError("target is outside its resolved Git worktree") from error


def resolve_existing_directory(value, what):
    resolved = canonical_existing_path(Path(value).expanduser(), "dir")
    if resolved is None:
        raise UsageError(f"{what} cannot be resolved")
    resolved = Path(resolved)
    if not resolved.is_dir():
        raise UsageError(f"{what} is not a directory")
    return resolved


def resolve_checkout(args):
    explicit_checkout = None
    explicit_skill_checkout = None
    if args.sum_checkout:
        explicit_checkout = resolve_existing_directory(args.sum_checkout, "explicit Sum checkout")
    if args.sum_skill:
        resolved_skill = canonical_existing_path(Path(args.sum_skill).expanduser(), "file")
        if resolved_skill is None:
            raise UsageError("explicit Sum skill cannot be resolved")
        skill = Path(resolved_skill)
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


def artifact_path_components_safe(path):
    current = Path(path)
    chain = []
    for _part in ARTIFACT_PARTS:
        chain.append(current)
        parent = current.parent
        if parent == current:
            return False
        current = parent
    if [part.name for part in chain] != list(reversed(ARTIFACT_PARTS)):
        return False
    components = list(reversed(chain))
    for index, component in enumerate(components):
        try:
            mode = os.lstat(component).st_mode
        except OSError:
            return False
        if stat.S_ISLNK(mode):
            return False
        if index == len(components) - 1:
            if not stat.S_ISREG(mode):
                return False
        elif not stat.S_ISDIR(mode):
            return False
    return True


def artifact_identity(path, deadline=None):
    if not artifact_path_components_safe(path):
        raise UsageError("canonical artifact path is unsafe")
    flags = os.O_RDONLY | os.O_NOFOLLOW
    if hasattr(os, "O_NONBLOCK"):
        flags |= os.O_NONBLOCK
    if hasattr(os, "O_CLOEXEC"):
        flags |= os.O_CLOEXEC
    try:
        fd = os.open(path, flags)
    except OSError as error:
        raise UsageError(f"canonical artifact cannot be opened safely: {error}") from error
    try:
        info = os.fstat(fd)
        if not stat.S_ISREG(info.st_mode):
            raise UsageError("canonical artifact is not a regular file")
        if not (info.st_mode & 0o111):
            raise UsageError("canonical artifact is not executable")
        digest = hashlib.sha256()
        while True:
            check_deadline(deadline)
            chunk = os.read(fd, 1024 * 1024)
            if not chunk:
                break
            digest.update(chunk)
        check_deadline(deadline)
        return {
            "dev": info.st_dev,
            "ino": info.st_ino,
            "size": info.st_size,
            "mtime_ns": info.st_mtime_ns,
            "sha256": digest.hexdigest(),
        }
    finally:
        os.close(fd)


def artifact_changed(path, expected, deadline=None):
    try:
        return artifact_identity(path, deadline) != expected
    except UsageError:
        return True


def verify_artifact_unchanged(path, expected):
    if artifact_changed(path, expected):
        raise SourceUnsupportedError("artifact-changed-during-verification")


def contract_valid(contract):
    if type(contract) is not dict:
        return "contract-root-malformed"
    required_strings = {
        "schema": CONTRACT_SCHEMA,
        "package": EXPECTED_PACKAGE,
        "decision_schema": DECISION_SCHEMA,
        "reservation_schema": RESERVATION_SCHEMA,
        "refusal_schema": "sum-route-refusal-v1",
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
    for key, expected in (
        ("recovery_input_schema", RECOVERY_INPUT_SCHEMA),
        ("recovery_output_schema", RECOVERY_SCHEMA),
    ):
        if key in contract:
            if type(contract[key]) is not str or not contract[key]:
                return f"contract-{key.replace('_', '-')}-malformed"
            if contract[key] != expected:
                return f"contract-{key.replace('_', '-')}-mismatch"
    features = contract.get("admission_features")
    if not strings_only(features) or not {"expect-dispatch-id", "structured-pre-mutation-refusals", "fixed-command-identity", "governed-receipt-qualification"}.issubset(set(features)):
        return "contract-admission-features-mismatch"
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


def reservation_compatibility(artifact, coordination, timeout_ms, deadline=None):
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
        [str(artifact), "check-reservations", "--coordination-dir", str(path)],
        timeout_ms,
        deadline=deadline,
    )
    if completed["timed_out"]:
        return "incompatible", ["reservation-check-timed-out"]
    if completed["output_limited"]:
        return "incompatible", ["reservation-check-output-oversized"]
    if completed["exit_code"] == 0:
        try:
            check_deadline(deadline)
            output = parse_json(completed["stdout"])
            check_deadline(deadline)
        except DeadlineExpired:
            return "incompatible", ["reservation-check-timed-out"]
        except (ValueError, DuplicateKeyError, RecursionError, MemoryError, OverflowError, UnicodeDecodeError):
            return "incompatible", ["reservation-check-malformed-output"]
        if not valid_check_reservations_output(output):
            return "incompatible", ["reservation-check-malformed-output"]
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


def probe(args, deadline=None):
    target = resolve_existing_directory(args.target, "target")
    validate_git_worktree(target)
    checkout = resolve_checkout(args)
    package_version = validate_checkout(checkout)
    artifact, artifact_state, artifact_diagnostic = canonical_artifact(checkout)
    result = result_base(artifact)
    result["target"] = str(target)
    result["sum_checkout"] = str(checkout)
    result["routing_policy"] = args.routing_policy
    identity = None
    invoke_args = getattr(args, "invoke_args", None) or []
    admission_command = bool(invoke_args) and invoke_args[0] in {
        "reserve",
        "commit",
        "release",
        "reconcile",
        "qualify-reservation",
        "reservations",
        "check-reservations",
    }
    if not args.routing_policy and not admission_command:
        result["state"] = "explicitly-disabled"
        result["diagnostics"] = ["routing-policy-not-configured"]
        return result, artifact, checkout, identity
    if artifact_state == "absent":
        result["state"] = "absent"
        result["diagnostics"] = [artifact_diagnostic]
        return result, artifact, checkout, identity
    if artifact_state == "unsafe":
        result["state"] = "incompatible"
        result["diagnostics"] = [artifact_diagnostic]
        return result, artifact, checkout, identity

    try:
        identity = artifact_identity(artifact, deadline)
    except DeadlineExpired:
        result["state"] = "timed-out"
        result["diagnostics"] = ["artifact-verification-timed-out"]
        return result, artifact, checkout, None
    except UsageError as error:
        result["state"] = "incompatible"
        result["diagnostics"] = [f"canonical-artifact-uninspectable:{type(error).__name__}"]
        return result, artifact, checkout, None

    completed = run_bounded([str(artifact), "contract"], args.timeout_ms, deadline=deadline)
    try:
        changed_after_contract = artifact_changed(artifact, identity, deadline)
    except DeadlineExpired:
        result["state"] = "timed-out"
        result["diagnostics"] = [
            "contract-probe-timed-out" if completed["timed_out"] else "artifact-verification-timed-out"
        ]
        return result, artifact, checkout, identity
    if changed_after_contract:
        result["state"] = "incompatible"
        result["diagnostics"] = ["artifact-changed-during-verification"]
        return result, artifact, checkout, None
    result["helper"] = {
        "exit_code": completed["exit_code"],
        "elapsed_ms": completed["elapsed_ms"],
        "stderr": completed["stderr"].decode("utf-8", "replace"),
    }
    if completed["timed_out"]:
        result["state"] = "timed-out"
        result["diagnostics"] = ["contract-probe-timed-out"]
        return result, artifact, checkout, identity
    if completed["output_limited"] or len(completed["stdout"]) > MAX_CONTRACT_BYTES:
        result["state"] = "malformed-output"
        result["diagnostics"] = ["contract-output-oversized"]
        return result, artifact, checkout, identity
    if completed["exit_code"] != 0:
        result["state"] = "failed"
        result["diagnostics"] = ["contract-probe-nonzero-exit"]
        return result, artifact, checkout, identity
    try:
        check_deadline(deadline)
        contract = parse_json(completed["stdout"])
        check_deadline(deadline)
    except DeadlineExpired:
        result["state"] = "timed-out"
        result["diagnostics"] = ["contract-validation-timed-out"]
        return result, artifact, checkout, identity
    except (ValueError, DuplicateKeyError, RecursionError, MemoryError, OverflowError, UnicodeDecodeError) as error:
        result["state"] = "malformed-output"
        result["diagnostics"] = [f"contract-json-malformed:{type(error).__name__}"]
        return result, artifact, checkout, identity
    result["contract"] = contract
    invalid = contract_valid(contract)
    if invalid:
        result["state"] = "malformed-output" if invalid.endswith("-malformed") else "incompatible"
        result["diagnostics"] = [invalid]
        return result, artifact, checkout, identity
    if contract["package_version"] != package_version:
        result["state"] = "incompatible"
        result["diagnostics"] = ["contract-package-version-mismatch"]
        return result, artifact, checkout, identity
    try:
        digest = source_digest(checkout, deadline)
        check_deadline(deadline)
    except DeadlineExpired:
        result["state"] = "timed-out"
        result["diagnostics"] = ["source-verification-timed-out"]
        return result, artifact, checkout, identity
    except (SourceUnsupportedError, OSError) as error:
        result["state"] = "incompatible"
        result["diagnostics"] = [f"sum-checkout-unsupported-source:{type(error).__name__}"]
        return result, artifact, checkout, identity
    if contract["source_digest"] != digest:
        result["state"] = "incompatible"
        result["diagnostics"] = ["contract-source-digest-mismatch"]
        return result, artifact, checkout, identity

    try:
        changed_after_source = artifact_changed(artifact, identity, deadline)
    except DeadlineExpired:
        result["state"] = "timed-out"
        result["diagnostics"] = ["artifact-verification-timed-out"]
        return result, artifact, checkout, identity
    if changed_after_source:
        result["state"] = "incompatible"
        result["diagnostics"] = ["artifact-changed-during-verification"]
        return result, artifact, checkout, None

    reservation_state = "not-requested"
    reservation_diagnostics = []
    if args.coordination_dir:
        reservation_state, reservation_diagnostics = reservation_compatibility(
            artifact, args.coordination_dir, args.timeout_ms, deadline=deadline
        )
        try:
            changed_after_preflight = artifact_changed(artifact, identity, deadline)
        except DeadlineExpired:
            result["state"] = "timed-out"
            result["diagnostics"] = (
                list(reservation_diagnostics)
                if "reservation-check-timed-out" in reservation_diagnostics
                else ["artifact-verification-timed-out"]
            )
            return result, artifact, checkout, identity
        if changed_after_preflight:
            result["state"] = "incompatible"
            result["diagnostics"] = ["artifact-changed-during-verification"]
            return result, artifact, checkout, None
    result["reservation"] = reservation_state
    if reservation_state == "incompatible":
        if deadline is not None and "reservation-check-timed-out" in reservation_diagnostics:
            result["state"] = "timed-out"
        else:
            result["state"] = "inaccessible-reservation"
        result["diagnostics"] = reservation_diagnostics
        return result, artifact, checkout, identity
    result["state"] = "available"
    result["available"] = True
    result["diagnostics"] = []
    return result, artifact, checkout, identity


def strings_only(value):
    return type(value) is list and all(type(item) is str for item in value)


def nonempty_string(value):
    return type(value) is str and bool(value) and "\x00" not in value


def persisted_identity_string(value):
    return type(value) is str and bool(value) and len(value.encode("utf-8")) <= 512


def absolute_path_string(value):
    return nonempty_string(value) and value.startswith("/") and "\x00" not in value


VALUED_HELPER_OPTIONS = {
    "--after",
    "--assignment-id",
    "--checkout",
    "--checkout-limit",
    "--context",
    "--coordination-dir",
    "--estimate-amount",
    "--estimate-unit",
    "--evidence",
    "--facts",
    "--helpers",
    "--limit",
    "--account-evidence",
    "--expect-assignment-id",
    "--expect-dispatch-id",
    "--expect-role",
    "--expect-task-id",
    "--expect-template",
    "--input",
    "--launch-cwd",
    "--operation",
    "--require-technical-boundary",
    "--machine",
    "--min-quality",
    "--pin",
    "--policy",
    "--policy-revision",
    "--pool-key",
    "--pool-limit",
    "--prefer-machine",
    "--prefer-template",
    "--previous",
    "--project",
    "--remainder-bin",
    "--remainder-file",
    "--remainder-live",
    "--repository",
    "--repository-limit",
    "--require",
    "--reservation-id",
    "--role",
    "--state",
    "--task-id",
    "--template",
    "--template-limit",
    "--template-revision",
    "--templates-dir",
    "--total-limit",
    "--allowance-preference",
}
BOOLEAN_HELPER_OPTIONS = {"--json", "--fixed-command"}


def scan_helper_argv(argv):
    options = {}
    positional = []
    index = 1
    end_of_options = False
    while index < len(argv):
        item = argv[index]
        if not end_of_options and item == "--":
            end_of_options = True
        elif not end_of_options and item in VALUED_HELPER_OPTIONS:
            if index + 1 < len(argv):
                options[item] = argv[index + 1]
                index += 1
        elif not end_of_options and item in BOOLEAN_HELPER_OPTIONS:
            options[item] = True
        elif end_of_options or not item.startswith("--"):
            positional.append(item)
        index += 1
    return options, positional


def option_value(argv, name):
    return scan_helper_argv(argv)[0].get(name)


def option_values(argv, name):
    values = []
    index = 1
    end_of_options = False
    while index < len(argv):
        item = argv[index]
        if not end_of_options and item == "--":
            end_of_options = True
        elif not end_of_options and item == name and index + 1 < len(argv):
            values.append(argv[index + 1])
            index += 1
        index += 1
    return values


def valid_digest_string(value):
    return type(value) is str and bool(DIGEST_RE.fullmatch(value))


def valid_permission(value):
    return nonempty_string(value) and len(value) <= 256


def valid_env_wrapper(value):
    return value is None or nonempty_string(value)


def valid_launch_facts(launch, template=None, allow_missing=False):
    if type(launch) is not dict:
        return False
    if not nonempty_string(launch.get("template")):
        return False
    if template is not None and launch.get("template") != template:
        return False
    if not valid_digest_string(launch.get("template_revision")):
        return False
    if not valid_digest_string(launch.get("launch_digest")):
        return False
    executable_source = launch.get("executable_source")
    if executable_source == "missing":
        if (
            not allow_missing
            or "executable" not in launch
            or launch.get("executable") is not None
            or "launch_executable" not in launch
            or launch.get("launch_executable") is not None
        ):
            return False
    else:
        if not absolute_path_string(launch.get("executable")):
            return False
        if type(executable_source) is not str or executable_source not in {"absolute", "path"}:
            return False
    if not nonempty_string(launch.get("executable_spec")):
        return False
    if not valid_env_wrapper(launch.get("env_wrapper")):
        return False
    if launch.get("env_wrapper") is not None and not absolute_path_string(launch.get("env_wrapper")):
        return False
    if launch.get("launch_executable") is not None and not nonempty_string(launch.get("launch_executable")):
        return False
    if not nonempty_string(launch.get("harness")):
        return False
    if not strings_only(launch.get("env_keys")):
        return False
    if not valid_permission(launch.get("permission")):
        return False
    if launch.get("effective_permission") is not None and not valid_permission(launch.get("effective_permission")):
        return False
    if launch.get("permission_posture") is not None and not valid_permission_posture(launch.get("permission_posture")):
        return False
    if launch.get("permission_config_digest") is not None and not valid_digest_string(launch.get("permission_config_digest")):
        return False
    if launch.get("exec_rules_present") is not None and type(launch.get("exec_rules_present")) is not bool:
        return False
    if type(launch.get("no_daemon")) is not bool:
        return False
    if launch.get("submit") is not None and type(launch.get("submit")) is not str:
        return False
    return True


def valid_selected_launch_facts(launch, template=None):
    if not valid_launch_facts(launch, template):
        return False
    if launch.get("executable_source") == "missing":
        return False
    if not absolute_path_string(launch.get("executable")):
        return False
    if not absolute_path_string(launch.get("launch_executable")):
        return False
    if launch.get("harness") == "codex" and launch.get("no_daemon") is not True:
        return False
    return True


def valid_permission_posture(value):
    return type(value) is str and value in {"requested", "observed", "unknown"}


def valid_task_scope(value):
    return (
        type(value) is dict
        and optional_string(value.get("grant_id"))
        and optional_string(value.get("task_id"))
        and nonempty_string(value.get("role"))
        and optional_string(value.get("project"))
        and optional_string(value.get("operation"))
        and optional_nonnegative_int(value.get("expires_at"))
    )


def valid_authorization(value):
    if value is None:
        return True
    return (
        type(value) is dict
        and type(value.get("source")) is str
        and value["source"] in {"user-pin", "helpers-pin", "standing-policy", "task-grant", "none"}
        and optional_digest(value.get("policy_revision"))
        and optional_digest(value.get("template_revision"))
        and optional_digest(value.get("launch_digest"))
        and optional_digest(value.get("permission_config_digest"))
        and valid_permission_posture(value.get("permission_posture"))
        and type(value.get("account_context_redacted")) is bool
        and (value.get("managed_policy_scope") is None or nonempty_string(value.get("managed_policy_scope")))
        and (value.get("task_scope") is None or valid_task_scope(value.get("task_scope")))
    )


def valid_allowance(value):
    if value is None:
        return True
    if type(value) is not dict:
        return False
    enum_values = {
        "status": {"zero", "unknown", "unlimited", "partial", "stale", "unavailable", "fresh", "fresh-historical-binding"},
        "value": {"defined", "zero", "unlimited", "unknown", "not-applicable"},
    }
    for key, allowed in enum_values.items():
        if value.get(key) is not None and (type(value.get(key)) is not str or value[key] not in allowed):
            return False
    return (
        nonempty_string(value.get("provider"))
        and nonempty_string(value.get("account_binding"))
        and (value.get("account_identity") is None or nonempty_string(value.get("account_identity")))
        and nonempty_string(value.get("source_context"))
        and nonempty_string(value.get("applicability"))
        and (value.get("pace") is None or nonempty_string(value.get("pace")))
        and strings_only(value.get("pool_keys"))
        and strings_only(value.get("windows"))
        and strings_only(value.get("metadata_keys"))
        and strings_only(value.get("availability_control_keys"))
        and strings_only(value.get("failures"))
        and strings_only(value.get("diagnostic_categories"))
        and type(value.get("reserve_blocked")) is bool
        and type(value.get("current_zero")) is bool
    )


def valid_spend(value):
    if value is None:
        return True
    return (
        type(value) is dict
        and type(value.get("route")) is str
        and value["route"] in {"included-allowance", "paid", "saved-reset", "none"}
        and type(value.get("included_preferred")) is bool
        and type(value.get("paid_authorization")) is str
        and value["paid_authorization"] in {"denied", "standing"}
    )


def valid_candidate(value):
    return (
        type(value) is dict
        and nonempty_string(value.get("template"))
        and type(value.get("preference")) is int
        and type(value.get("eligible")) is bool
        and (value.get("eligibility") is None or (type(value.get("eligibility")) is str and value["eligibility"] in {"eligible", "ineligible", "missing_evidence"}))
        and valid_authorization(value.get("authorization"))
        and type(value.get("quota")) is str
        and value["quota"] in {"available", "low", "exhausted", "unknown"}
        and valid_allowance(value.get("allowance"))
        and valid_spend(value.get("spend"))
        and strings_only(value.get("reasons"))
    )


def valid_template_name(value):
    return (
        type(value) is str
        and bool(value)
        and not value.startswith(".")
        and len(value) <= 64
        and value not in {".", ".."}
        and all(c.isascii() and (c.isalnum() or c in "-_.") for c in value)
    )


def read_helpers_document(path, deadline=None):
    check_deadline(deadline)
    try:
        descriptor = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK | os.O_NOCTTY)
    except (OSError, AttributeError):
        return None
    try:
        with os.fdopen(descriptor, "rb") as file:
            if not stat.S_ISREG(os.fstat(file.fileno()).st_mode):
                return None
            data = file.read(16 * 1024 * 1024 + 1)
            check_deadline(deadline)
            if len(data) > 16 * 1024 * 1024:
                return None
        return parse_json_shape(data, 16 * 1024 * 1024, HELPERS_INPUT_JSON_DEPTH, deadline)
    except (OSError, ValueError, DuplicateKeyError, RecursionError, MemoryError, OverflowError, UnicodeDecodeError):
        return None


def helper_role_shape(document, role, deadline=None):
    check_deadline(deadline)
    if type(document) is not ShapeObject:
        return None
    envelope_keys = set()
    legacy_roles = {}
    version = None
    versioned_roles = None
    has_version = False
    has_roles = False
    for key, value in document.pairs:
        check_deadline(deadline)
        if key in envelope_keys:
            return None
        envelope_keys.add(key)
        if key == "version":
            has_version = True
            version = value
        elif key == "roles":
            has_roles = True
            versioned_roles = value
        else:
            legacy_roles[key] = value
    if has_version or has_roles:
        if legacy_roles or not has_version or not has_roles:
            return None
        if type(version) is not int or version != 1:
            return None
        if type(versioned_roles) is not ShapeObject:
            return None
        roles = {}
        for name, entry in versioned_roles.pairs:
            check_deadline(deadline)
            if name in roles:
                return None
            roles[name] = entry
        return roles.get(role)
    return legacy_roles.get(role)


def helper_entry_from_shape(raw, deadline=None):
    check_deadline(deadline)
    if type(raw) is not ShapeObject:
        return None
    seen = set()
    template = None
    argv_pin = None
    auto = False
    for field, value in raw.pairs:
        check_deadline(deadline)
        if field in seen:
            return None
        seen.add(field)
        if field == "template":
            if type(value) is not str:
                return None
            template = value
        elif field == "argv":
            if type(value) is not list:
                return None
            for item in value:
                check_deadline(deadline)
                if type(item) is not str:
                    return None
            argv_pin = value
        elif field == "auto":
            if type(value) is not bool:
                return None
            auto = value
        else:
            return None
    return {"template": template, "argv": argv_pin, "auto": auto}


def configured_helper_pin(argv, role, deadline=None):
    path = option_value(argv, "--helpers")
    if path is None or not role:
        return None
    raw = helper_role_shape(read_helpers_document(path, deadline), role, deadline)
    check_deadline(deadline)
    entry = helper_entry_from_shape(raw, deadline)
    check_deadline(deadline)
    if entry is None:
        return None
    template = entry["template"]
    argv_pin = entry["argv"]
    auto = entry["auto"]
    if auto and (template is not None or argv_pin is not None):
        return None
    if not auto and template is None and argv_pin is None:
        return None
    if template is not None and not valid_template_name(template):
        return None
    if argv_pin is not None and (not argv_pin or not argv_pin[0].startswith("/")):
        return None
    if argv_pin is not None:
        try:
            digest_input = bytearray()
            digest_input += frame_bytes(b"sum-route-argv-v2")
            for part in argv_pin:
                check_deadline(deadline)
                digest_input += frame_bytes(part.encode("utf-8", "strict"))
            argv_digest = "sha256:" + hashlib.sha256(bytes(digest_input)).hexdigest()
        except UnicodeEncodeError:
            return None
    else:
        argv_digest = None
    return {"template": template, "argv": argv_pin, "argv_digest": argv_digest, "auto": auto}


def valid_env_name(key):
    return bool(key) and "=" not in key and "\x00" not in key


def executable_file(path):
    return os.path.isfile(path) and os.access(path, os.X_OK)


def fixed_argv_shape(argv_pin, deadline=None):
    if os.path.basename(argv_pin[0]) != "env":
        return {"program": argv_pin[0], "wrapper": None, "env_keys": [], "search_path": None}
    if not executable_file(argv_pin[0]):
        return None
    wrapper = canonical_existing_path(argv_pin[0], "file")
    if wrapper is None:
        return None
    if os.path.basename(wrapper) != "env":
        return None
    keys = []
    assignments = False
    search_path = None
    index = 1
    while index < len(argv_pin):
        check_deadline(deadline)
        arg = argv_pin[index]
        if not assignments:
            if arg in {"-i", "-"}:
                return None
            if arg == "-u":
                if index + 1 >= len(argv_pin):
                    return None
                key = argv_pin[index + 1]
                if not valid_env_name(key) or key in {"HC_TERMINAL_ID", "HC_TERMINAL_SOCKET", "HC_SCOPE"}:
                    return None
                if key == "PATH":
                    search_path = None
                index += 2
                continue
            if arg.startswith("-"):
                return None
        if "=" in arg:
            key, value = arg.split("=", 1)
            if not valid_env_name(key) or key in {"HC_TERMINAL_ID", "HC_TERMINAL_SOCKET", "HC_SCOPE"}:
                return None
            assignments = True
            if key == "PATH":
                search_path = value
            keys.append(key)
            index += 1
            continue
        if assignments and arg.startswith("-"):
            return None
        return {"program": arg, "wrapper": wrapper, "env_keys": sorted(set(keys)), "search_path": search_path}
    return None


def canonical_path_type_matches(mode, expected_type):
    if expected_type is None:
        return True
    if expected_type == "dir":
        return stat.S_ISDIR(mode)
    if expected_type == "file":
        return stat.S_ISREG(mode)
    return False


def canonical_existing_path(path, expected_type=None):
    if sys.platform == "darwin":
        try:
            import fcntl
        except ImportError:
            fcntl = None
        if fcntl is not None and hasattr(fcntl, "F_GETPATH"):
            flags = getattr(os, "O_EVTONLY", os.O_RDONLY) | getattr(os, "O_NONBLOCK", 0) | getattr(os, "O_CLOEXEC", 0)
            try:
                descriptor = os.open(path, flags)
            except OSError:
                return None
            try:
                if not canonical_path_type_matches(os.fstat(descriptor).st_mode, expected_type):
                    return None
                try:
                    resolved = fcntl.fcntl(descriptor, fcntl.F_GETPATH, bytearray(1024))
                except TypeError:
                    resolved = fcntl.fcntl(descriptor, fcntl.F_GETPATH, bytes(1024))
            except OSError:
                return None
            finally:
                os.close(descriptor)
            try:
                return resolved.split(b"\0", 1)[0].decode("utf-8", "strict")
            except UnicodeDecodeError:
                return None
    try:
        resolved = str(Path(path).resolve(strict=True))
        if expected_type is not None and not canonical_path_type_matches(os.stat(resolved).st_mode, expected_type):
            return None
        return resolved
    except (OSError, RuntimeError):
        return None


def fixed_argv_executable_facts(program, search_path):
    if "/" in program:
        if not program.startswith("/"):
            return None
        launch_executable = program if executable_file(program) else None
        return {
            "source": "absolute" if launch_executable is not None else "missing",
            "launch_executable": launch_executable,
        }
    if search_path is None:
        return None
    directories = search_path.split(":")
    if any(not directory or not directory.startswith("/") for directory in directories):
        return None
    for directory in directories:
        candidate = os.path.join(directory, program)
        if executable_file(candidate):
            return {"source": "path", "launch_executable": candidate}
    return {"source": "missing", "launch_executable": None}


def fixed_argv_receipt_matches(output, configured, allow_missing=False, deadline=None):
    if output.get("template") is not None or output.get("requested_pin") is not None:
        return False
    if output.get("argv_digest") != configured["argv_digest"]:
        return False
    shape = fixed_argv_shape(configured["argv"], deadline)
    argv_executable = output.get("argv_executable")
    launch = output.get("launch")
    if argv_executable is None and launch is None:
        return True
    if argv_executable is None or type(launch) is not dict or shape is None:
        return False
    if argv_executable != shape["program"]:
        return False
    if allow_missing:
        if not valid_launch_facts(launch, "argv", allow_missing=True):
            return False
    elif not valid_selected_launch_facts(launch, "argv"):
        return False
    if launch.get("executable_spec") != argv_executable:
        return False
    if launch.get("template_revision") != configured["argv_digest"] or launch.get("launch_digest") != configured["argv_digest"]:
        return False
    if launch.get("env_wrapper") != shape["wrapper"] or launch.get("env_keys") != shape["env_keys"]:
        return False
    if "argv_digest" in launch and launch.get("argv_digest") != configured["argv_digest"]:
        return False
    if "argv" in launch and launch.get("argv") != configured["argv"]:
        return False
    expected = fixed_argv_executable_facts(shape["program"], shape["search_path"])
    if expected is None or launch.get("executable_source") != expected["source"]:
        return False
    if expected["source"] == "missing":
        return True
    if launch.get("launch_executable") != expected["launch_executable"]:
        return False
    canonical = canonical_existing_path(expected["launch_executable"], "file")
    if canonical is None or launch.get("executable") != canonical:
        return False
    return True

def optional_string(value):
    return value is None or type(value) is str


def optional_digest(value):
    return value is None or valid_digest_string(value)


def optional_nonnegative_int(value):
    return value is None or (type(value) is int and value >= 0)


def valid_decision_output(command, argv, output, exit_code, deadline=None):
    if type(output) is not dict or output.get("schema") != DECISION_SCHEMA:
        return False
    requested_role = option_value(argv, "--role")
    if not requested_role or output.get("role") != requested_role:
        return False
    for flag, key in (
        ("--task-id", "task_id"),
        ("--operation", "operation"),
        ("--project", "project"),
        ("--context", "context"),
    ):
        requested_value = option_value(argv, flag)
        if output.get(key) != requested_value:
            return False
    requested_boundaries = set(option_values(argv, "--require-technical-boundary"))
    output_boundaries = output.get("technical_boundaries")
    if output_boundaries is None:
        if requested_boundaries:
            return False
    elif not strings_only(output_boundaries) or set(output_boundaries) != requested_boundaries:
        return False
    requested_pin = option_value(argv, "--pin")
    if requested_pin is not None:
        if output.get("requested_pin") != requested_pin:
            return False
        if exit_code == 0 and (
            output.get("source") != "user-pin" or output.get("template") != requested_pin
        ):
            return False
    else:
        if output.get("source") == "user-pin":
            return False
        if output.get("requested_pin") is not None and output.get("source") != "helpers-pin":
            return False
    if type(output.get("outcome")) is not str or output["outcome"] not in {"selected", "no-eligible-route"}:
        return False
    if type(output.get("source")) is not str or output["source"] not in {"user-pin", "helpers-pin", "policy", "none"}:
        return False
    if requested_pin is not None and exit_code == 0:
        launch = output.get("launch")
        if type(launch) is not dict or launch.get("template") != requested_pin:
            return False
    configured = configured_helper_pin(argv, requested_role, deadline) if requested_pin is None else None
    if output.get("source") == "policy":
        if requested_pin is not None:
            return False
        if option_value(argv, "--helpers") is not None and (
            configured is None
            or not configured["auto"]
            or configured["template"] is not None
            or configured["argv"] is not None
        ):
            return False
    if output.get("source") == "helpers-pin":
        if requested_pin is not None:
            return False
        if configured is None:
            return False
        if configured["template"] is not None:
            if output.get("requested_pin") != configured["template"]:
                return False
            if output.get("template") is not None and output.get("template") != configured["template"]:
                return False
            launch = output.get("launch")
            if (
                type(launch) is dict
                and launch.get("template") is not None
                and launch.get("template") != configured["template"]
            ):
                return False
        elif configured["argv"] is not None:
            if not fixed_argv_receipt_matches(output, configured, allow_missing=exit_code == 3, deadline=deadline):
                return False
        else:
            return False
    if not all(optional_string(output.get(key)) for key in ("template", "requested_pin", "argv_executable", "machine", "project", "context", "prefer_template", "prefer_machine")):
        return False
    if not optional_digest(output.get("argv_digest")):
        return False
    if not optional_digest(output.get("policy_revision")) or not optional_digest(output.get("facts_revision")):
        return False
    if not strings_only(output.get("require")) or not strings_only(output.get("effective_require")):
        return False
    if not optional_nonnegative_int(output.get("min_quality")) or type(output.get("effective_min_quality")) is not int or output["effective_min_quality"] < 0:
        return False
    if output.get("launch") is not None and type(output.get("launch")) is not dict:
        return False
    if not valid_authorization(output.get("authorization")):
        return False
    if not strings_only(output.get("reasons")) or not strings_only(output.get("observations")):
        return False
    if type(output.get("candidates")) is not list or not all(valid_candidate(item) for item in output["candidates"]):
        return False
    if exit_code == 3:
        return output.get("outcome") == "no-eligible-route" and bool(output["reasons"])
    if exit_code != 0 or output.get("outcome") != "selected":
        return False
    if output.get("source") == "none":
        return False
    launch = output.get("launch")
    named_template = nonempty_string(output.get("template"))
    has_argv_executable = output.get("argv_executable") is not None
    has_argv_digest = output.get("argv_digest") is not None
    fixed_argv = has_argv_executable or has_argv_digest
    if named_template and fixed_argv:
        return False
    if named_template:
        return valid_selected_launch_facts(launch, output["template"])
    if not fixed_argv:
        return False
    if output.get("source") != "helpers-pin" or output.get("requested_pin") is not None:
        return False
    if not nonempty_string(output.get("argv_executable")) or not valid_digest_string(output.get("argv_digest")):
        return False
    if not valid_selected_launch_facts(launch, "argv"):
        return False
    if launch.get("executable_spec") != output["argv_executable"]:
        return False
    if launch.get("template_revision") != output["argv_digest"] or launch.get("launch_digest") != output["argv_digest"]:
        return False
    if "argv_digest" in launch and launch.get("argv_digest") != output["argv_digest"]:
        return False
    if "argv" in launch:
        argv = launch.get("argv")
        if not strings_only(argv) or not argv:
            return False
    return True


def valid_inspect_output(argv, output):
    if type(output) is not dict:
        return False
    if "--private-command" in argv:
        command = output.get("command_argv")
        if (
            type(command) is not list
            or len(command) == 0
            or not all(nonempty_string(item) for item in command)
        ):
            return False
        facts = {key: value for key, value in output.items() if key != "command_argv"}
        _options, positional = scan_helper_argv(argv)
        template = positional[-1] if positional else None
        return valid_launch_facts(facts, template, allow_missing=True)
    _options, positional = scan_helper_argv(argv)
    template = positional[-1] if positional else None
    if not template or output.get("template") != template:
        return False
    return valid_launch_facts(output, template, allow_missing=True)


def valid_reservation_state(value):
    return type(value) is str and value in {"reserved", "active", "settled", "failed", "released", "uncertain"}


def valid_json_amount(value):
    if type(value) is int:
        return value >= 0
    if type(value) is float:
        return math.isfinite(value) and value >= 0
    if type(value) is Decimal:
        return value.is_finite() and value >= 0
    return False


def valid_estimate(value):
    return (
        value is None
        or (
            type(value) is dict
            and valid_json_amount(value.get("amount"))
            and nonempty_string(value.get("unit"))
            and len(value["unit"]) <= 64
        )
    )


def valid_limits(value):
    return type(value) is dict and all(
        optional_nonnegative_int(value.get(key))
        for key in ("total", "per_repository", "per_pool", "per_checkout")
    )


def valid_pool_keys_receipt(value):
    if "pool_keys" in value:
        pool_keys = value["pool_keys"]
        return strings_only(pool_keys) and all(nonempty_string(item) for item in pool_keys)
    count = value.get("pool_keys_count")
    return (
        type(count) is int
        and count >= 0
        and valid_digest_string(value.get("pool_keys_digest"))
    )


def valid_reservation_output(value):
    if type(value) is not dict:
        return False
    reservation_id = value.get("reservation_id")
    return (
        value.get("schema") == RESERVATION_SCHEMA
        and nonempty_string(reservation_id)
        and len(reservation_id) <= 128
        and all(c.isascii() and (c.isalnum() or c in "_-") for c in reservation_id)
        and valid_reservation_state(value.get("state"))
        and persisted_identity_string(value.get("task_id"))
        and persisted_identity_string(value.get("assignment_id"))
        and persisted_identity_string(value.get("role"))
        and (persisted_identity_string(value.get("template")) or (value.get("fixed_command") is True and value.get("template") == ""))
        and (value.get("fixed_command") in {None, True, False})
        and type(value.get("pool_key")) is str
        and valid_pool_keys_receipt(value)
        and nonempty_string(value.get("policy_revision"))
        and nonempty_string(value.get("template_revision"))
        and valid_estimate(value.get("estimate"))
        and optional_string(value.get("repository"))
        and optional_string(value.get("checkout"))
        and valid_limits(value.get("limits"))
        and nonempty_string(value.get("created_at"))
        and nonempty_string(value.get("updated_at"))
    )


def valid_check_reservations_output(output):
    return type(output) is dict and output.get("state") == "compatible"


def valid_recovery_output(command, argv, output, exit_code, deadline=None):
    if type(output) is not dict or output.get("schema") != RECOVERY_SCHEMA:
        return False
    if option_value(argv, "--role") != output.get("role"):
        return False
    if type(output.get("action")) is not str or output["action"] not in {"select", "wait", "blocked", "reconcile-required"}:
        return False
    expected_exit = {"select": 0, "wait": 3, "blocked": 4, "reconcile-required": 5}
    if exit_code != expected_exit[output["action"]]:
        return False
    if type(output.get("reservation_action")) is not str or output["reservation_action"] not in {"none", "release-allowed", "reconcile-required"}:
        return False
    if not strings_only(output.get("blockers")) or not strings_only(output.get("reconciliation_assignment_ids")):
        return False
    if type(output.get("attempts_used")) is not int or type(output.get("max_attempts")) is not int:
        return False
    for key in ("checkpoint_required", "writer_reconciliation_required", "external_action_recheck_required"):
        if type(output.get(key)) is not bool:
            return False
    boundary = output.get("permission_boundary")
    if type(boundary) is not dict or not all(type(boundary.get(key)) is bool for key in (
        "account_preserved",
        "permission_profile_preserved",
        "context_preserved",
        "paid_route_within_standing_authorization",
        "pin_preserved",
        "merge_authorization_changed",
        "deployment_authorization_changed",
    )):
        return False
    if not all(
        type(item) is dict and nonempty_string(item.get("template")) and strings_only(item.get("reasons"))
        for item in output.get("excluded_routes", [])
    ):
        return False
    if not all(
        type(item) is dict and nonempty_string(item.get("template")) and nonempty_string(item.get("unblock_at")) and strings_only(item.get("pool_keys"))
        for item in output.get("wait_candidates", [])
    ):
        return False
    if not all(
        type(item) is dict and nonempty_string(item.get("assignment_id")) and nonempty_string(item.get("reservation_id"))
        for item in output.get("reconciliation_reservations", [])
    ):
        return False
    launch_decision = output.get("launch_decision")
    if output["action"] == "select":
        if type(launch_decision) is not dict:
            return False
        if not valid_decision_output("select", argv, launch_decision, 0, deadline):
            return False
    elif launch_decision is not None and type(launch_decision) is not dict:
        return False
    return True


def validate_invocation_output(command, argv, output, exit_code, deadline=None):
    if command == "qualify-reservation":
        if not valid_reservation_output(output) or output.get("state") != "active":
            return False
        requested = option_value(argv, "--reservation-id")
        return requested is None or output.get("reservation_id") == requested
    if command in {"reserve", "commit", "release", "reconcile"}:
        if not valid_reservation_output(output):
            return False
        if command == "release":
            if output.get("state") not in {"released", "settled", "failed"}:
                return False
        else:
            expected_state = {"reserve": "reserved", "commit": "active"}.get(command)
            if expected_state is not None and output.get("state") != expected_state:
                return False
        requested = option_value(argv, "--reservation-id")
        if command != "reserve" and requested is not None and output.get("reservation_id") != requested:
            return False
        if command == "reserve":
            for flag, key in (
                ("--task-id", "task_id"),
                ("--assignment-id", "assignment_id"),
                ("--role", "role"),
                ("--template", "template"),
                ("--policy-revision", "policy_revision"),
                ("--template-revision", "template_revision"),
            ):
                requested_value = option_value(argv, flag)
                if requested_value is not None and output.get(key) != requested_value:
                    return False
        if command == "commit":
            for flag, key in (
                ("--policy-revision", "policy_revision"),
                ("--template-revision", "template_revision"),
            ):
                requested_value = option_value(argv, flag)
                if requested_value is not None and output.get(key) != requested_value:
                    return False
        if command == "reconcile":
            evidence = option_value(argv, "--evidence")
            terminal = {"released", "settled", "failed"}
            allowed = {
                "live": {"active"} | terminal,
                "settled": {"settled"} | terminal,
                "failed": {"failed"} | terminal,
                "uncertain": {"uncertain"} | terminal,
            }.get(evidence)
            if allowed is None or output.get("state") not in allowed:
                return False
        return True
    if command == "reservations":
        if type(output) is not list or not all(valid_reservation_output(item) for item in output):
            return False
        for flag, key in (
            ("--reservation-id", "reservation_id"),
            ("--task-id", "task_id"),
            ("--assignment-id", "assignment_id"),
            ("--state", "state"),
        ):
            requested_value = option_value(argv, flag)
            if requested_value is not None and any(item.get(key) != requested_value for item in output):
                return False
        after = option_value(argv, "--after")
        if after is not None and any(item["reservation_id"] <= after for item in output):
            return False
        limit = option_value(argv, "--limit")
        if limit is not None:
            try:
                if len(output) > int(limit):
                    return False
            except ValueError:
                return False
        ids = [item["reservation_id"] for item in output]
        return all(ids[index] < ids[index + 1] for index in range(len(ids) - 1))
    if command == "check-reservations":
        return valid_check_reservations_output(output)
    if command == "recover":
        return valid_recovery_output(command, argv, output, exit_code, deadline)
    if command == "inspect":
        return valid_inspect_output(argv, output)
    if command in {"explain", "select"}:
        if "--json" not in argv and command == "explain":
            return False
        return valid_decision_output(command, argv, output, exit_code, deadline)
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


def mutating(command):
    return command in {"reserve", "commit", "release", "reconcile"}


PRE_MUTATION_REFUSALS = {
    "checkout-identity-required",
    "checkout-limit-full",
    "checkout-writer-active",
    "configured-limit-mismatch",
    "invalid reservation identity",
    "policy-revision-mismatch",
    "policy-source-mismatch",
    "policy-source-required",
    "pool-key-required",
    "pool-limit-full",
    "repository-identity-required",
    "repository-limit-full",
    "reservation-identity-mismatch",
    "reservation-not-committable",
    "reservation-not-releasable",
    "reservation-state-changed",
    "template-limit-mismatch",
    "template-limit-not-in-policy",
    "template occupancy is full",
    "template-revision-changed",
    "total-limit-full",
}


def structured_pre_mutation_refusal(stdout, command, exit_code, timed_out):
    if timed_out or exit_code != 2 or not stdout.strip():
        return None
    try:
        payload = parse_json(stdout)
    except (ValueError, DuplicateKeyError, RecursionError, MemoryError, OverflowError, UnicodeDecodeError):
        return None
    if type(payload) is not dict:
        return None
    if set(payload) != {"schema", "phase", "command", "diagnostic"}:
        return None
    diagnostic = payload.get("diagnostic")
    if (
        payload.get("schema") != "sum-route-refusal-v1"
        or payload.get("phase") != "pre-mutation"
        or payload.get("command") != command
        or type(diagnostic) is not str
        or not diagnostic
        or len(diagnostic) > 512
        or any(ord(character) < 32 or ord(character) == 127 for character in diagnostic)
    ):
        return None
    return payload


def verified_pre_mutation_refusal(stderr):
    text = stderr.strip()
    prefix = "sum-route: "
    if text.startswith(prefix):
        text = text[len(prefix):].strip()
    if text in PRE_MUTATION_REFUSALS:
        return text
    return None


def unstructured_failure(stderr, exit_code, timed_out):
    if timed_out or exit_code != 2:
        return None
    refusal = verified_pre_mutation_refusal(stderr)
    if refusal is None:
        return None
    return {"state": "failed", "diagnostics": [refusal], "uncertain": False}


def add_uncertainty(result, command, spawned):
    if spawned and mutating(command) and "reservation-effect-uncertain-reconcile-required" not in result["diagnostics"]:
        result["diagnostics"].append("reservation-effect-uncertain-reconcile-required")


def invoke(args, artifact, discovery, identity, deadline=None):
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
        "qualify-reservation",
        "reservations",
        "check-reservations",
        "recover",
    }
    if command not in allowed:
        raise UsageError("--invoke needs an inspect, explain, select, recover, or admission subcommand")
    if not discovery["available"]:
        status = (
            2
            if discovery["state"] == "timed-out"
            or "artifact-changed-during-verification" in discovery["diagnostics"]
            else 0
        )
        return invocation_fallback_state(discovery), status, False
    result = {
        "schema": INVOCATION_SCHEMA,
        "state": "failed",
        "available": True,
        "artifact": str(artifact),
        "exit_code": None,
        "output": None,
        "diagnostics": [],
    }

    def pre_spawn_timeout():
        result["state"] = "timed-out"
        result["diagnostics"] = ["helper-invocation-timed-out"]
        return result, 2, False

    def validation_timeout(spawned):
        result["state"] = "timed-out"
        result["output"] = None
        result["diagnostics"] = ["helper-response-validation-timed-out"]
        add_uncertainty(result, command, spawned)
        return result, 2, spawned

    try:
        if identity is None or artifact_changed(artifact, identity, deadline):
            result["state"] = "incompatible"
            result["diagnostics"] = ["artifact-changed-during-verification"]
            return result, 2, False
    except DeadlineExpired:
        return pre_spawn_timeout()

    completed = run_bounded([str(artifact)] + argv, args.timeout_ms, deadline=deadline)
    spawned = completed["spawned"]
    result["exit_code"] = completed["exit_code"]
    if completed["timed_out"] and not spawned:
        return pre_spawn_timeout()
    try:
        changed_after_spawn = artifact_changed(artifact, identity, deadline)
    except DeadlineExpired:
        if completed["timed_out"]:
            result["state"] = "timed-out"
            result["diagnostics"] = ["helper-invocation-timed-out"]
            add_uncertainty(result, command, spawned)
            return result, 2, spawned
        return validation_timeout(spawned)
    if changed_after_spawn:
        result["state"] = "incompatible"
        result["diagnostics"] = ["artifact-changed-during-verification"]
        add_uncertainty(result, command, spawned)
        return result, 2, spawned
    if completed["timed_out"]:
        result["state"] = "timed-out"
        result["diagnostics"] = ["helper-invocation-timed-out"]
        add_uncertainty(result, command, spawned)
        return result, 2, spawned
    if completed["exit_code"] is None:
        result["state"] = "failed"
        result["diagnostics"] = ["helper-invocation-spawn-failed"]
        add_uncertainty(result, command, spawned)
        return result, 2, spawned
    if completed["output_limited"] or len(completed["stdout"]) > MAX_CONTRACT_BYTES:
        result["state"] = "malformed-output"
        result["diagnostics"] = ["helper-output-oversized"]
        add_uncertainty(result, command, spawned)
        return result, 2, spawned
    structured_status = completed["exit_code"] == 0 or (
        command in {"explain", "select"} and completed["exit_code"] == 3
    ) or (command == "recover" and completed["exit_code"] in {3, 4, 5})
    if not structured_status:
        structured_refusal = structured_pre_mutation_refusal(
            completed["stdout"], command, completed["exit_code"], completed["timed_out"]
        )
        if structured_refusal is not None:
            result["state"] = "failed"
            result["output"] = structured_refusal
            result["diagnostics"] = [structured_refusal["diagnostic"]]
            return result, 2, spawned
        stderr = completed["stderr"].decode("utf-8", "replace").strip()
        classified = unstructured_failure(stderr, completed["exit_code"], completed["timed_out"])
        if classified is not None:
            result["state"] = classified["state"]
            result["diagnostics"] = classified["diagnostics"]
            return result, 2, spawned
        result["diagnostics"] = ["helper-invocation-failed" + (f":{stderr[:160]}" if stderr else "")]
        add_uncertainty(result, command, spawned)
        return result, 2, spawned
    try:
        check_deadline(deadline)
        output = parse_json(completed["stdout"])
        check_deadline(deadline)
    except DeadlineExpired:
        return validation_timeout(spawned)
    except (ValueError, DuplicateKeyError, RecursionError, MemoryError, OverflowError, UnicodeDecodeError) as error:
        result["state"] = "malformed-output"
        result["diagnostics"] = [f"helper-json-malformed:{type(error).__name__}"]
        add_uncertainty(result, command, spawned)
        return result, 2, spawned
    try:
        valid_output = validate_invocation_output(command, argv, output, completed["exit_code"], deadline)
        check_deadline(deadline)
    except DeadlineExpired:
        return validation_timeout(spawned)
    except Exception:
        valid_output = False
    if not valid_output:
        result["state"] = "malformed-output"
        result["diagnostics"] = ["helper-output-schema-mismatch"]
        add_uncertainty(result, command, spawned)
        return result, 2, spawned
    try:
        check_deadline(deadline)
    except DeadlineExpired:
        return validation_timeout(spawned)
    result["output"] = output
    if completed["exit_code"] == 0:
        result["state"] = "completed"
        return result, 0, spawned
    if command in {"explain", "select"} and completed["exit_code"] == 3:
        result["state"] = "no-eligible"
        return result, 3, spawned
    if command == "recover" and completed["exit_code"] in {3, 4, 5}:
        result["state"] = "completed"
        return result, completed["exit_code"], spawned
    result["state"] = "failed"
    stderr = completed["stderr"].decode("utf-8", "replace").strip()
    result["diagnostics"] = ["helper-invocation-failed" + (f":{stderr[:160]}" if stderr else "")]
    add_uncertainty(result, command, spawned)
    return result, 2, spawned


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
    parser.add_argument("--timeout-ms", type=int, help="bounded helper timeout in milliseconds")
    args = parser.parse_args(argv)
    args.invoke_args = invocation
    if args.timeout_ms is None:
        live = (
            bool(invocation)
            and invocation[0] in {"select", "explain", "recover"}
            and "--remainder-live" in scan_helper_argv(invocation)[0]
        )
        args.timeout_ms = DEFAULT_LIVE_TIMEOUT_MS if live else DEFAULT_TIMEOUT_MS
    if args.timeout_ms <= 0 or args.timeout_ms > MAX_TIMEOUT_MS:
        raise UsageError("--timeout-ms must be between 1 and 60000")
    return args


def main(argv=None):
    try:
        args = parse_args(sys.argv[1:] if argv is None else argv)
        if tomllib is None:
            print(
                "sum-route discovery requires Python 3.11 or newer for tomllib; use a Python 3.11+ interpreter",
                file=sys.stderr,
            )
            return 2
        invocation_deadline = None
        if args.invoke_args is not None:
            invocation_deadline = time.monotonic() + args.timeout_ms / 1000.0
        discovery, artifact, _checkout, identity = probe(args, deadline=invocation_deadline)
        if args.invoke_args is None:
            emit_result(discovery)
            return 2 if "artifact-changed-during-verification" in discovery["diagnostics"] else 0
        invocation, status, invocation_spawned = invoke(args, artifact, discovery, identity, deadline=invocation_deadline)
        mutation_uncertain = invocation_spawned and bool(args.invoke_args) and mutating(args.invoke_args[0])
        consumable = invocation["state"] in {"completed", "no-eligible"}
        represented = emit_result(
            invocation,
            mutation_uncertain,
            deadline=invocation_deadline if consumable else None,
            timeout_fallback=lambda: invocation_timeout_fallback(invocation, mutation_uncertain),
        )
        if not represented:
            return 2
        return status
    except UsageError as error:
        print(f"sum-route discovery: {error}", file=sys.stderr)
        return 2


if __name__ == "__main__":
    sys.exit(main())
