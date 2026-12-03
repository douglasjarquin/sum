"""Optional sum-judge and sum-route file tasks stay off the ordinary Sum path."""

import json
import os
import shutil
import stat
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
REAL_HOME = Path.home()
HELPERS = ("sum-judge", "sum-route")
TASKS = {
    "judge:build": ROOT / "mise-tasks/judge/build",
    "judge:install": ROOT / "mise-tasks/judge/install",
    "route:build": ROOT / "mise-tasks/route/build",
    "route:install": ROOT / "mise-tasks/route/install",
}
SCRIPTS = {
    "sum-judge": {
        "build": ROOT / "mise-tasks/judge/build",
        "install": ROOT / "mise-tasks/judge/install",
        "manifest": "tools/judge/Cargo.toml",
    },
    "sum-route": {
        "build": ROOT / "mise-tasks/route/build",
        "install": ROOT / "mise-tasks/route/install",
        "manifest": "tools/route/Cargo.toml",
    },
}


def live_bin_snapshot():
    found = {}
    for name in HELPERS:
        path = REAL_HOME / ".local/bin" / name
        if path.exists():
            st = path.stat()
            found[name] = (st.st_ino, st.st_mtime_ns, st.st_size)
        else:
            found[name] = None
    return found


FAKE_CARGO = """#!/bin/sh
set -eu
printf '%s\\n' "$*" >> "$CARGO_ARGS_LOG"
manifest=""
target=""
prev=""
for arg in "$@"; do
  if [ "$prev" = "--manifest-path" ]; then
    manifest="$arg"
  elif [ "$prev" = "--target-dir" ]; then
    target="$arg"
  fi
  prev="$arg"
done
case "$manifest" in
  */judge/Cargo.toml) bin=sum-judge ;;
  */route/Cargo.toml) bin=sum-route ;;
  *) echo "unexpected manifest: $manifest" >&2; exit 1 ;;
esac
mkdir -p "$target/release"
printf 'fake %s\\n' "$bin" > "$target/release/$bin"
chmod 755 "$target/release/$bin"
"""


class OptionalHelperTasksTest(unittest.TestCase):
    def setUp(self):
        self.live_bins = live_bin_snapshot()

    def tearDown(self):
        self.assertEqual(live_bin_snapshot(), self.live_bins)

    def test_file_tasks_are_listed_and_route_build_is_not_shadowed(self):
        library = ROOT / "mise-tasks/optional-helper.bash"
        self.assertTrue(library.is_file())
        self.assertFalse(os.access(library, os.X_OK))
        toml = (ROOT / "mise.toml").read_text()
        self.assertNotIn("[tasks.\"route:build\"]", toml)
        for path in TASKS.values():
            self.assertTrue(os.access(path, os.X_OK), path)
            self.assertIn("#MISE description=", path.read_text())
        listed = subprocess.run(
            ["mise", "tasks", "ls", "--json"],
            cwd=ROOT,
            check=True,
            capture_output=True,
            text=True,
        )
        tasks = {item["name"]: item for item in json.loads(listed.stdout)}
        self.assertNotIn("optional-helper", tasks)
        self.assertNotIn("optional-helper.bash", tasks)
        for name, path in TASKS.items():
            self.assertEqual(tasks[name]["file"], str(path))
            self.assertTrue(tasks[name]["description"])

    def test_portable_fake_lists_nested_helper_tasks(self):
        env = os.environ.copy()
        env["FAKE_MISE_STOP"] = str(ROOT)
        env.pop("FAKE_MISE_MISSING", None)
        listed = subprocess.run(
            [sys.executable, str(ROOT / "tests/fixtures/mise.py"), "tasks", "ls", "--json"],
            cwd=ROOT,
            check=True,
            capture_output=True,
            text=True,
            env=env,
        )
        tasks = {item["name"]: item for item in json.loads(listed.stdout)}
        self.assertNotIn("optional-helper.bash", tasks)
        for name, path in TASKS.items():
            self.assertEqual(Path(tasks[name]["source"]).resolve(), path.resolve())
            self.assertEqual(Path(tasks[name]["file"]).resolve(), path.resolve())
        self.assertIn("verify", tasks)

    def test_missing_cargo_fails_closed_without_creating_a_destination(self):
        with tempfile.TemporaryDirectory() as tmp:
            home = Path(tmp) / "home"
            dest = Path(tmp) / "bin"
            home.mkdir()
            for helper, scripts in SCRIPTS.items():
                for mode in ("build", "install"):
                    result = subprocess.run(
                        [str(scripts[mode])],
                        cwd=ROOT,
                        capture_output=True,
                        text=True,
                        env=self._env(home, dest, Path(tmp) / "target", Path(tmp) / "args", cargo=False),
                    )
                    self.assertEqual(result.returncode, 127, (helper, mode, result.stderr))
                    self.assertIn("cargo is not available", result.stderr)
                    self.assertIn("Ordinary native Sum does not need Cargo", result.stderr)
                    self.assertIn(helper, result.stderr)
                    self.assertFalse(dest.exists(), (helper, mode))

    def test_stubbed_install_uses_custom_directory_and_locked_build(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            home = root / "home"
            dest = root / "custom-bin"
            target = root / "cargo-target"
            log = root / "cargo-args"
            caller = root / "not-the-repo"
            home.mkdir()
            caller.mkdir()
            for helper, scripts in SCRIPTS.items():
                log.write_text("")
                result = subprocess.run(
                    [str(scripts["install"])],
                    cwd=caller,
                    capture_output=True,
                    text=True,
                    env=self._env(home, dest, target, log, cargo=True),
                )
                self.assertEqual(result.returncode, 0, (helper, result.stderr))
                installed = dest / helper
                self.assertEqual(result.stdout.strip(), str(installed))
                self.assertEqual(installed.read_text(), f"fake {helper}\n")
                self.assertTrue(installed.stat().st_mode & stat.S_IXUSR)
                args = log.read_text()
                self.assertIn("--locked", args)
                self.assertIn("--release", args)
                self.assertIn(f"--manifest-path {scripts['manifest']}", args)
                self.assertIn(f"--target-dir {target}", args)
            self.assertFalse((home / ".local/bin").exists())

    def test_relative_overrides_fail_closed_on_direct_invocation(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            caller = root / "caller"
            caller.mkdir()
            home = root / "home"
            home.mkdir()
            log = root / "cargo-args"
            abs_target = root / "cargo-target"
            abs_dest = root / "custom-bin"
            install = str(SCRIPTS["sum-judge"]["install"])
            cases = (
                (
                    install,
                    {"SUM_BIN_DIR": "relbin", "CARGO_TARGET_DIR": str(abs_target)},
                    "SUM_BIN_DIR must be an absolute path.",
                ),
                (
                    install,
                    {"SUM_BIN_DIR": str(abs_dest), "CARGO_TARGET_DIR": "cargotarget"},
                    "CARGO_TARGET_DIR must be an absolute path.",
                ),
                (
                    str(SCRIPTS["sum-judge"]["build"]),
                    {"CARGO_TARGET_DIR": "cargotarget"},
                    "CARGO_TARGET_DIR must be an absolute path.",
                ),
            )
            for command, overrides, needle in cases:
                if log.exists():
                    log.unlink()
                env = self._env(home, None, abs_target, log, cargo=True)
                env.pop("SUM_BIN_DIR", None)
                env.update(overrides)
                result = subprocess.run(
                    [command],
                    cwd=caller,
                    capture_output=True,
                    text=True,
                    env=env,
                )
                self._assert_relative_refusal(result, needle, log, home, caller, root)
            env = self._env(home, None, abs_target, log, cargo=True)
            env.pop("SUM_BIN_DIR", None)
            env["HOME"] = "relative-home"
            env["CARGO_TARGET_DIR"] = str(abs_target)
            if log.exists():
                log.unlink()
            result = subprocess.run(
                [install],
                cwd=caller,
                capture_output=True,
                text=True,
                env=env,
            )
            self._assert_relative_refusal(
                result,
                "HOME must be an absolute path.",
                log,
                home,
                caller,
                root,
            )
            self.assertFalse((caller / "relative-home").exists())

    def test_mise_run_accepts_absolute_dirs_and_rejects_relative_ones(self):
        mise = shutil.which("mise")
        self.assertIsNotNone(mise)
        accidental = (ROOT / "relbin", ROOT / "cargotarget")
        self.assertFalse(any(path.exists() for path in accidental))
        judge_bin = ROOT / "tools/judge/target/release/sum-judge"
        judge_existed = judge_bin.exists()
        judge_bytes = judge_bin.read_bytes() if judge_existed else None
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            caller = root / "caller"
            caller.mkdir()
            home = root / "home"
            home.mkdir()
            log = root / "cargo-args"
            abs_dest = root / "custom-bin"
            abs_target = root / "cargo-target"
            bin_dir = home / "fake-bin"
            bin_dir.mkdir()
            cargo = bin_dir / "cargo"
            cargo.write_text(FAKE_CARGO)
            cargo.chmod(0o755)
            try:
                env = self._mise_env(
                    mise,
                    home,
                    log,
                    bin_dir,
                    {
                        "SUM_BIN_DIR": str(abs_dest),
                        "CARGO_TARGET_DIR": str(abs_target),
                    },
                )
                result = subprocess.run(
                    [mise, "--cd", str(ROOT), "run", "judge:install"],
                    cwd=caller,
                    capture_output=True,
                    text=True,
                    env=env,
                )
                self.assertEqual(result.returncode, 0, result.stderr)
                installed = abs_dest / "sum-judge"
                self.assertEqual(installed.read_text(), "fake sum-judge\n")
                self.assertIn(str(installed), result.stdout)
                self.assertIn(f"--target-dir {abs_target}", log.read_text())
                self.assertFalse((home / ".local" / "bin").exists())
                self._assert_checkout_untouched(accidental, judge_bin, judge_existed, judge_bytes)
                self.assertFalse((caller / "relbin").exists())
                self.assertFalse((caller / "cargotarget").exists())

                refusals = (
                    (
                        {"SUM_BIN_DIR": "relbin", "CARGO_TARGET_DIR": str(abs_target)},
                        "SUM_BIN_DIR must be an absolute path.",
                    ),
                    (
                        {"SUM_BIN_DIR": str(abs_dest), "CARGO_TARGET_DIR": "cargotarget"},
                        "CARGO_TARGET_DIR must be an absolute path.",
                    ),
                )
                for overrides, needle in refusals:
                    if log.exists():
                        log.unlink()
                    env = self._mise_env(mise, home, log, bin_dir, overrides)
                    result = subprocess.run(
                        [mise, "--cd", str(ROOT), "run", "judge:install"],
                        cwd=caller,
                        capture_output=True,
                        text=True,
                        env=env,
                    )
                    self._assert_relative_refusal(result, needle, log, home, caller, root)
                    self._assert_checkout_untouched(
                        accidental, judge_bin, judge_existed, judge_bytes
                    )
            finally:
                for path in accidental:
                    if path.exists():
                        shutil.rmtree(path)
                if judge_existed:
                    judge_bin.parent.mkdir(parents=True, exist_ok=True)
                    judge_bin.write_bytes(judge_bytes)
                elif judge_bin.exists() and judge_bin.read_bytes() == b"fake sum-judge\n":
                    judge_bin.unlink()

    def test_default_destination_is_home_local_bin(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            home = root / "home"
            home.mkdir()
            result = subprocess.run(
                [str(SCRIPTS["sum-judge"]["install"])],
                cwd=ROOT,
                capture_output=True,
                text=True,
                env=self._env(home, None, root / "target", root / "args", cargo=True),
            )
            self.assertEqual(result.returncode, 0, result.stderr)
            installed = home / ".local/bin/sum-judge"
            self.assertEqual(Path(result.stdout.strip()).resolve(), installed.resolve())
            self.assertEqual(installed.read_text(), "fake sum-judge\n")
            self.assertNotEqual(installed.resolve(), (REAL_HOME / ".local/bin/sum-judge").resolve())

    def test_build_does_not_install(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            home = root / "home"
            dest = root / "custom-bin"
            target = root / "cargo-target"
            log = root / "cargo-args"
            home.mkdir()
            result = subprocess.run(
                [str(SCRIPTS["sum-route"]["build"])],
                cwd=ROOT,
                capture_output=True,
                text=True,
                env=self._env(home, dest, target, log, cargo=True),
            )
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(result.stdout.strip(), str(target / "release" / "sum-route"))
            self.assertEqual((target / "release" / "sum-route").read_text(), "fake sum-route\n")
            self.assertFalse(dest.exists())
            self.assertFalse((home / ".local/bin").exists())

    def test_install_replaces_an_existing_binary(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            home = root / "home"
            dest = root / "custom-bin"
            home.mkdir()
            dest.mkdir()
            current = dest / "sum-judge"
            current.write_text("stale\n")
            current.chmod(0o755)
            result = subprocess.run(
                [str(SCRIPTS["sum-judge"]["install"])],
                cwd=ROOT,
                capture_output=True,
                text=True,
                env=self._env(home, dest, root / "target", root / "args", cargo=True),
            )
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(current.read_text(), "fake sum-judge\n")
            self.assertFalse(any(path.name.startswith(".sum-judge.") for path in dest.iterdir()))

    def _assert_relative_refusal(self, result, needle, log, home, caller, root):
        self.assertNotEqual(result.returncode, 0, result.stdout)
        self.assertIn(needle, result.stderr)
        self.assertIn("absolute path", result.stderr)
        self.assertFalse(log.exists())
        self.assertFalse((home / ".local" / "bin").exists())
        for base in (ROOT, caller, root, home):
            self.assertFalse((base / "relbin").exists(), base)
            self.assertFalse((base / "cargotarget").exists(), base)

    def _assert_checkout_untouched(self, accidental, judge_bin, judge_existed, judge_bytes):
        for path in accidental:
            self.assertFalse(path.exists(), path)
        if judge_existed:
            self.assertEqual(judge_bin.read_bytes(), judge_bytes)
        else:
            self.assertFalse(judge_bin.exists())

    def _mise_env(self, mise, home, log, bin_dir, overrides):
        env = os.environ.copy()
        for key in (
            "MISE_ORIGINAL_CWD",
            "MISE_TASK_NAME",
            "MISE_TASK_FILE",
            "MISE_TASK_DIR",
            "MISE_ENABLE_TOOLS",
            "MISE_RUST_VERSION",
            "CARGO_HOME",
            "RUSTUP_HOME",
            "RUSTUP_TOOLCHAIN",
            "SUM_BIN_DIR",
            "CARGO_TARGET_DIR",
        ):
            env.pop(key, None)
        env.update(
            {
                "HOME": str(home),
                "TMPDIR": str(home.parent),
                "MISE_DISABLE_TOOLS": "rust",
                "MISE_TRUSTED_CONFIG_PATHS": str(ROOT),
                "PATH": os.pathsep.join(
                    (str(bin_dir), str(Path(mise).parent), "/usr/bin", "/bin")
                ),
                "CARGO_ARGS_LOG": str(log),
            }
        )
        env.update(overrides)
        return env

    def _env(self, home, dest, target, log, cargo):
        path = "/usr/bin:/bin"
        env = {
            "PATH": path,
            "HOME": str(home),
            "CARGO_TARGET_DIR": str(target),
            "CARGO_ARGS_LOG": str(log),
            "TMPDIR": str(home),
        }
        if dest is not None:
            env["SUM_BIN_DIR"] = str(dest)
        if cargo:
            bin_dir = home / "fake-bin"
            bin_dir.mkdir(exist_ok=True)
            script = bin_dir / "cargo"
            if not script.exists():
                script.write_text(FAKE_CARGO)
                script.chmod(0o755)
            env["PATH"] = str(bin_dir) + ":" + path
        return env


if __name__ == "__main__":
    unittest.main()
