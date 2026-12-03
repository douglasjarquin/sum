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

    def test_relative_sum_bin_dir_resolves_from_the_caller(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            caller = root / "caller"
            caller.mkdir()
            home = root / "home"
            home.mkdir()
            target = root / "cargo-target"
            log = root / "cargo-args"
            env = self._env(home, None, target, log, cargo=True)
            env["SUM_BIN_DIR"] = "relbin"
            result = subprocess.run(
                [str(SCRIPTS["sum-judge"]["install"])],
                cwd=caller,
                capture_output=True,
                text=True,
                env=env,
            )
            self.assertEqual(result.returncode, 0, result.stderr)
            installed = caller / "relbin" / "sum-judge"
            self.assertEqual(Path(result.stdout.strip()).resolve(), installed.resolve())
            self.assertEqual(installed.read_text(), "fake sum-judge\n")

    def test_mise_run_resolves_relative_dirs_from_the_invoking_directory(self):
        mise = shutil.which("mise")
        self.assertIsNotNone(mise)
        accidental = (ROOT / "relbin", ROOT / "cargotarget")
        self.assertFalse(any(path.exists() for path in accidental))
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            caller = root / "caller"
            caller.mkdir()
            home = root / "home"
            home.mkdir()
            log = root / "cargo-args"
            bin_dir = home / "fake-bin"
            bin_dir.mkdir()
            cargo = bin_dir / "cargo"
            cargo.write_text(FAKE_CARGO)
            cargo.chmod(0o755)
            env = os.environ.copy()
            for key in (
                "MISE_ORIGINAL_CWD",
                "MISE_TASK_NAME",
                "MISE_TASK_FILE",
                "MISE_TASK_DIR",
                "SUM_BIN_DIR",
                "CARGO_TARGET_DIR",
            ):
                env.pop(key, None)
            env.update(
                {
                    "HOME": str(home),
                    "TMPDIR": str(root),
                    "PATH": os.pathsep.join(
                        (str(bin_dir), str(Path(mise).parent), "/usr/bin", "/bin")
                    ),
                    "SUM_BIN_DIR": "relbin",
                    "CARGO_TARGET_DIR": "cargotarget",
                    "CARGO_ARGS_LOG": str(log),
                }
            )
            try:
                result = subprocess.run(
                    [mise, "--cd", str(ROOT), "run", "judge:install"],
                    cwd=caller,
                    capture_output=True,
                    text=True,
                    env=env,
                )
                self.assertEqual(result.returncode, 0, result.stderr)
                installed = caller / "relbin" / "sum-judge"
                self.assertTrue(installed.is_file(), result.stdout)
                self.assertEqual(installed.read_text(), "fake sum-judge\n")
                printed = [
                    line
                    for line in result.stdout.splitlines()
                    if line.endswith(f"{os.sep}relbin{os.sep}sum-judge")
                ]
                self.assertEqual(len(printed), 1, result.stdout)
                self.assertEqual(Path(printed[0]).resolve(), installed.resolve())
                self.assertNotEqual(installed.resolve(), (ROOT / "relbin" / "sum-judge").resolve())
                target = (caller / "cargotarget").resolve()
                self.assertTrue((target / "release" / "sum-judge").is_file())
                logged = log.read_text()
                self.assertIn(f"--target-dir {target}", logged)
                self.assertNotIn(str((ROOT / "cargotarget").resolve()), logged)
                self.assertFalse((ROOT / "relbin").exists())
                self.assertFalse((ROOT / "cargotarget").exists())
                self.assertFalse((home / ".local" / "bin").exists())
            finally:
                for path in accidental:
                    if path.exists():
                        shutil.rmtree(path)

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
