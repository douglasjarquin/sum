"""Exercise the sum-verify release build guard that the tag-only release workflow runs."""

import importlib.machinery
import importlib.util
import os
from pathlib import Path
import shlex
import shutil
import signal
import subprocess
import tempfile
import time
import unittest

ROOT = Path(__file__).resolve().parents[1]
SCRIPT = ROOT / "mise-tasks" / "build-sum-verify-release"
FIXTURE_GIT_ENV = ROOT / "mise-tasks" / "fixture-git-env"
WORKFLOW = ROOT / ".github" / "workflows" / "release-sum-verify.yml"
TARGETS = ("darwin-amd64", "darwin-arm64", "linux-amd64", "linux-arm64")

loader = importlib.machinery.SourceFileLoader("fixture_git_env", str(FIXTURE_GIT_ENV))
spec = importlib.util.spec_from_loader("fixture_git_env", loader)
fixture_git_env = importlib.util.module_from_spec(spec)
spec.loader.exec_module(fixture_git_env)

# Stand-in go: reports FAKE_GOVERSION as the build Go and FAKE_EMBEDDED as the
# version embedded in each binary, supplies scripted VCS build metadata, fails
# when the output directory already exists during a build, and records the
# GOTOOLCHAIN it was given.
FAKE_GO = """#!/usr/bin/env bash
set -euo pipefail
echo "${GOTOOLCHAIN-unset}" >> "$FAKE_LOG"
case "$1" in
  env) echo "$FAKE_GOVERSION" ;;
  build)
    if [ -n "${FAKE_BUILD_LOG:-}" ]; then echo build >> "$FAKE_BUILD_LOG"; fi
    if [ -n "${FAKE_OUT_DIR:-}" ] && [ -e "$FAKE_OUT_DIR" ]; then
      echo "output directory exists during go build" >&2
      exit 3
    fi
    while [ "$1" != "-o" ]; do shift; done
    echo binary > "$2"
    ;;
  version)
    shift
    module=false
    if [ "${1:-}" = "-m" ]; then module=true; shift; fi
    for f in "$@"; do
      echo "$f: ${FAKE_EMBEDDED:-$FAKE_GOVERSION}"
      if [ "$module" = true ]; then
        revision="${FAKE_VCS_REVISION:-unknown}"
        modified="${FAKE_VCS_MODIFIED:-false}"
        if [ "$f" = "${FAKE_DIRTY_TARGET:-}" ]; then modified=true; fi
        if [ "$f" = "${FAKE_FOREIGN_REVISION_TARGET:-}" ]; then revision="${FAKE_FOREIGN_REVISION:-0000000000000000000000000000000000000000}"; fi
        printf '\tpath\texample.invalid/bin\n'
        printf '\tbuild\tvcs.revision=%s\n' "$revision"
        printf '\tbuild\tvcs.modified=%s\n' "$modified"
      fi
    done
    ;;
  *) exit 2 ;;
esac
"""


def pinned_go():
    return subprocess.run(
        ["mise", "config", "get", "--file", str(ROOT / "mise.toml"), "tools.go"],
        check=True, capture_output=True, text=True,
    ).stdout.strip()


def release_shells(path):
    shells = []
    seen = set()
    for shell in (shutil.which("bash", path=path), "/bin/bash"):
        if not shell or not os.path.exists(shell):
            continue
        real = os.path.realpath(shell)
        if real in seen:
            continue
        seen.add(real)
        shells.append(shell)
    return shells


class ReleaseBuildGuardTest(unittest.TestCase):
    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp(prefix="release-build-"))
        self.addCleanup(shutil.rmtree, self.tmp, ignore_errors=True)
        self.pin = pinned_go()
        self.repo = self.tmp / "repo"
        (self.repo / "mise-tasks").mkdir(parents=True)
        (self.repo / "tools" / "verify").mkdir(parents=True)
        shutil.copy2(SCRIPT, self.repo / "mise-tasks" / SCRIPT.name)
        shutil.copy2(ROOT / "mise.toml", self.repo / "mise.toml")
        self.git_env = fixture_git_env.environment(self.tmp)
        subprocess.run(["git", "init"], cwd=self.repo, env=self.git_env, check=True, capture_output=True)
        subprocess.run(["git", "config", "user.name", "Sum Test"], cwd=self.repo, env=self.git_env, check=True)
        subprocess.run(["git", "config", "user.email", "sum-test@example.invalid"], cwd=self.repo, env=self.git_env, check=True)
        subprocess.run(["git", "add", "mise.toml", "mise-tasks/build-sum-verify-release"], cwd=self.repo, env=self.git_env, check=True)
        subprocess.run(["git", "commit", "-m", "fixture"], cwd=self.repo, env=self.git_env, check=True, capture_output=True)
        self.revision = subprocess.run(
            ["git", "rev-parse", "HEAD"], cwd=self.repo, env=self.git_env, check=True, capture_output=True, text=True,
        ).stdout.strip()
        fake_bin = self.tmp / "fake-bin"
        fake_bin.mkdir()
        (fake_bin / "go").write_text(FAKE_GO)
        (fake_bin / "go").chmod(0o755)
        self.log = self.tmp / "go.log"
        self.env = {
            **self.git_env,
            "PATH": f"{fake_bin}{os.pathsep}{self.git_env['PATH']}",
            "FAKE_LOG": str(self.log),
            "FAKE_GOVERSION": f"go{self.pin}",
            "FAKE_VCS_REVISION": self.revision,
            "MISE_TRUSTED_CONFIG_PATHS": str(self.repo),
        }
        for key in ("MISE_ORIGINAL_CWD", "MISE_TASK_NAME", "MISE_TASK_FILE", "MISE_TASK_DIR"):
            self.env.pop(key, None)
        self.out = self.tmp / "out dir"

    def build(self, script=None, out=None, shell="bash", **env):
        output = self.out if out is None else out
        return subprocess.run(
            [shell, str(script or self.repo / "mise-tasks" / SCRIPT.name), "1.2.3", str(output)],
            env={**self.env, "FAKE_OUT_DIR": str(output), **env}, capture_output=True, text=True,
        )

    def assert_refused(self, result, message):
        self.assertNotEqual(result.returncode, 0, result.stdout)
        self.assertIn(message, result.stderr)
        self.assertFalse((self.out / "checksums.txt").exists())

    def remove_path(self, path):
        if path.is_symlink() or path.is_file():
            path.unlink()
        elif path.exists():
            shutil.rmtree(path)

    def assert_complete_output(self):
        for target in TARGETS:
            self.assertTrue((self.out / f"sum-verify-{target}").exists())
        self.assertTrue((self.out / "checksums.txt").exists())

    def cancel_build(self, shell, signum, env, ready):
        process = subprocess.Popen(
            [shell, str(self.repo / "mise-tasks" / SCRIPT.name), "1.2.3", str(self.out)],
            env={**self.env, "FAKE_OUT_DIR": str(self.out), **env},
            stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, start_new_session=True,
        )
        try:
            deadline = time.monotonic() + 10
            while time.monotonic() < deadline and not ready.exists() and process.poll() is None:
                time.sleep(0.01)
            self.assertTrue(ready.exists(), "script did not reach the cancellation point")
            os.killpg(process.pid, signum)
            process.communicate(timeout=10)
        except Exception:
            if process.poll() is None:
                try:
                    os.killpg(process.pid, signal.SIGKILL)
                except ProcessLookupError:
                    pass
                process.communicate()
            raise
        return process

    def write_python_publish_shim(self, name):
        shim_dir = self.tmp / name
        shim_dir.mkdir()
        real_python = shutil.which("python3", path=os.environ["PATH"])
        self.assertIsNotNone(real_python)
        shim = shim_dir / "python3"
        shim.write_text(f"""#!{real_python}
import os
from pathlib import Path
import subprocess
import sys
import time

real_python = {real_python!r}


def delegate():
    os.execv(real_python, [real_python] + sys.argv[1:])


if len(sys.argv) > 1 and sys.argv[1] == "-":
    competitor = os.environ.get("FAKE_PUBLISH_COMPETITOR")
    done = os.environ.get("FAKE_PUBLISH_COMPETITOR_DONE")
    if competitor and not done:
        raise SystemExit("FAKE_PUBLISH_COMPETITOR_DONE is required")
    if competitor and not os.path.exists(done):
        Path(done).touch()
        compete_out = Path(os.environ["FAKE_COMPETE_OUT"])
        if competitor == "nonempty":
            compete_out.mkdir()
            (compete_out / "sentinel").write_text("sentinel" + chr(10))
        elif competitor == "emptydir":
            compete_out.mkdir()
        elif competitor == "file":
            compete_out.write_text("sentinel" + chr(10))
        elif competitor == "dangling":
            compete_out.symlink_to(os.environ["FAKE_COMPETE_MISSING"])
        else:
            raise SystemExit(f"unknown competitor {{competitor}}")

    pause = os.environ.get("FAKE_PUBLISH_PAUSE", "")
    if pause == "before":
        Path(os.environ["FAKE_PUBLISH_READY"]).touch()
        time.sleep(60)
    elif pause == "after":
        result = subprocess.run([real_python] + sys.argv[1:]).returncode
        if result != 0:
            raise SystemExit(result)
        Path(os.environ["FAKE_PUBLISH_READY"]).touch()
        time.sleep(60)
        raise SystemExit(result)
    elif pause:
        raise SystemExit(f"unknown publish pause {{pause}}")

delegate()
""")
        shim.chmod(0o755)
        return shim_dir

    def test_pin_is_exact(self):
        self.assertRegex(self.pin, r"^\d+\.\d+\.\d+$")

    def test_matching_go_builds_every_target_with_checksums(self):
        result = self.build()
        self.assertEqual(result.returncode, 0, result.stderr)
        checksums = (self.out / "checksums.txt").read_text()
        for target in TARGETS:
            self.assertIn(f"sum-verify-{target}", checksums)
            self.assertIn(f"sum-verify-{target}: go{self.pin}", result.stdout)

    def test_direct_executable_builds_every_target_with_checksums(self):
        output = self.repo / "direct out"
        result = subprocess.run(
            ["./mise-tasks/build-sum-verify-release", "1.2.3", "direct out"],
            cwd=self.repo,
            env={
                **self.env,
                "FAKE_OUT_DIR": str(output),
                "MISE_ORIGINAL_CWD": str(self.tmp),
                "MISE_TASK_NAME": "test",
            },
            capture_output=True, text=True,
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        for target in TARGETS:
            self.assertTrue((output / f"sum-verify-{target}").exists())
        self.assertTrue((output / "checksums.txt").exists())
        shutil.rmtree(output)

    def prepare_real_mise_build(self):
        # Some mise environments put the pinned real Go before the stand-in on PATH.
        # Give the disposable repository a minimal module so either implementation can build it.
        verify = self.repo / "tools" / "verify"
        (verify / "cmd" / "sum-verify").mkdir(parents=True)
        (verify / "internal" / "tool").mkdir(parents=True)
        (verify / "go.mod").write_text(f"module github.com/douglasjarquin/sum/tools/verify\n\ngo {self.pin}\n")
        (verify / "internal" / "tool" / "tool.go").write_text('package tool\n\nvar Version = "dev"\n')
        (verify / "cmd" / "sum-verify" / "main.go").write_text('package main\n\nimport "github.com/douglasjarquin/sum/tools/verify/internal/tool"\n\nvar _ = tool.Version\n\nfunc main() {}\n')
        subprocess.run(["git", "add", "tools/verify"], cwd=self.repo, env=self.git_env, check=True)
        subprocess.run(["git", "commit", "-m", "minimal verify module"], cwd=self.repo, env=self.git_env, check=True, capture_output=True)
        self.env["FAKE_VCS_REVISION"] = subprocess.run(
            ["git", "rev-parse", "HEAD"], cwd=self.repo, env=self.git_env, check=True, capture_output=True, text=True,
        ).stdout.strip()

    def test_mise_run_relative_output_uses_the_callers_directory(self):
        self.prepare_real_mise_build()
        for name, cwd in (("root", self.repo), ("subdirectory", self.repo / "caller")):
            with self.subTest(location=name):
                cwd.mkdir(exist_ok=True)
                relative = f"{name} out"
                output = cwd / relative
                result = subprocess.run(
                    ["mise", "run", "-q", "build-sum-verify-release", "--", "1.2.3", relative],
                    cwd=cwd, env={**self.env, "FAKE_OUT_DIR": str(output)}, capture_output=True, text=True,
                )
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(result.stderr, "")
                self.assertEqual(len(result.stdout.splitlines()), len(TARGETS), result.stdout)
                for target in TARGETS:
                    self.assertIn(f"sum-verify-{target}: go{self.pin}", result.stdout)
                    self.assertTrue((output / f"sum-verify-{target}").exists())
                self.assertTrue((output / "checksums.txt").exists())
                if output != self.repo / relative:
                    self.assertFalse((self.repo / relative).exists())
                shutil.rmtree(output)

    def test_foreign_same_named_mise_task_cannot_redirect_output(self):
        self.prepare_real_mise_build()
        sibling = self.tmp / "sibling"
        (sibling / "mise-tasks").mkdir(parents=True)
        (sibling / "mise.toml").write_text("")
        task = sibling / "mise-tasks" / SCRIPT.name
        task.write_text("#!/bin/bash\nset -eu\ncd \"$1\"\nexec ./mise-tasks/build-sum-verify-release 1.2.3 review-out\n")
        task.chmod(0o755)
        output = self.repo / "review-out"
        foreign_output = sibling / "review-out"
        result = subprocess.run(
            ["mise", "run", "-q", "build-sum-verify-release", "--", str(self.repo)],
            cwd=sibling,
            env={
                **self.env,
                "FAKE_OUT_DIR": str(output),
                "MISE_TRUSTED_CONFIG_PATHS": f"{self.repo}{os.pathsep}{sibling}",
            },
            capture_output=True, text=True,
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stderr, "")
        self.assertEqual(len(result.stdout.splitlines()), len(TARGETS), result.stdout)
        for target in TARGETS:
            self.assertIn(f"sum-verify-{target}: go{self.pin}", result.stdout)
            self.assertTrue((output / f"sum-verify-{target}").exists())
        self.assertTrue((output / "checksums.txt").exists())
        self.assertFalse(foreign_output.exists())

    def test_in_tree_output_is_not_created_until_every_target_builds(self):
        out = self.repo / "dist"
        result = self.build(out=out)
        self.assertEqual(result.returncode, 0, result.stderr)
        for target in TARGETS:
            self.assertTrue((out / f"sum-verify-{target}").exists())
        self.assertTrue((out / "checksums.txt").exists())

    def test_mid_copy_failure_cleans_output_and_retry_succeeds(self):
        shim_dir = self.tmp / "cp-shim"
        shim_dir.mkdir()
        real_cp = shutil.which("cp", path=os.environ["PATH"])
        self.assertIsNotNone(real_cp)
        shim = shim_dir / "cp"
        shim.write_text(f"""#!/usr/bin/env bash
set -euo pipefail
count_file="${{FAKE_CP_COUNT:?}}"
failed_file="${{FAKE_CP_FAILED_ONCE:?}}"
count=0
if [ -e "$count_file" ]; then count="$(cat "$count_file")"; fi
count=$((count + 1))
printf '%s\n' "$count" > "$count_file"
if [ "$count" -eq 2 ] && [ ! -e "$failed_file" ]; then
  touch "$failed_file"
  exit 7
fi
exec {shlex.quote(real_cp)} "$@"
""")
        shim.chmod(0o755)
        cp_env = {
            "PATH": f"{shim_dir}{os.pathsep}{self.env['PATH']}",
            "FAKE_CP_COUNT": str(self.tmp / "cp-count"),
            "FAKE_CP_FAILED_ONCE": str(self.tmp / "cp-failed-once"),
        }
        failed = self.build(**cp_env)
        self.assertNotEqual(failed.returncode, 0)
        self.assertFalse(self.out.exists())
        self.assertEqual([], list(self.tmp.glob(".sum-verify-release.*")))
        retry = self.build(**cp_env)
        self.assertEqual(retry.returncode, 0, retry.stderr)
        for target in TARGETS:
            self.assertTrue((self.out / f"sum-verify-{target}").exists())
        self.assertTrue((self.out / "checksums.txt").exists())

    def test_cancellation_mid_copy_cleans_output_and_retry_succeeds(self):
        shim_dir = self.tmp / "cp-pause-shim"
        shim_dir.mkdir()
        real_cp = shutil.which("cp", path=os.environ["PATH"])
        self.assertIsNotNone(real_cp)
        shim = shim_dir / "cp"
        shim.write_text(f"""#!/usr/bin/env bash
set -euo pipefail
count_file="${{FAKE_CP_COUNT:?}}"
armed_file="${{FAKE_CP_PAUSE_ARMED:?}}"
ready_file="${{FAKE_CP_PAUSE_READY:?}}"
count=0
if [ -e "$count_file" ]; then count="$(cat "$count_file")"; fi
count=$((count + 1))
printf '%s\n' "$count" > "$count_file"
if [ "$count" -eq 2 ] && [ ! -e "$armed_file" ]; then
  touch "$armed_file"
  touch "$ready_file"
  sleep 60
fi
exec {shlex.quote(real_cp)} "$@"
""")
        shim.chmod(0o755)

        def cancel_and_retry(shell, shell_index, signum):
            stem = f"cp-signal-{shell_index}-{signum}"
            cp_env = {
                "PATH": f"{shim_dir}{os.pathsep}{self.env['PATH']}",
                "FAKE_CP_COUNT": str(self.tmp / f"{stem}-count"),
                "FAKE_CP_PAUSE_ARMED": str(self.tmp / f"{stem}-armed"),
                "FAKE_CP_PAUSE_READY": str(self.tmp / f"{stem}-ready"),
            }
            self.remove_path(self.out)
            ready = Path(cp_env["FAKE_CP_PAUSE_READY"])
            process = self.cancel_build(shell, signum, cp_env, ready)
            self.assertNotEqual(process.returncode, 0)
            self.assertFalse(self.out.exists() or self.out.is_symlink())
            self.assertEqual([], list(self.tmp.glob(".sum-verify-release.*")))
            retry = self.build(shell=shell, **cp_env)
            self.assertEqual(retry.returncode, 0, retry.stderr)
            self.assert_complete_output()

        for shell_index, shell in enumerate(release_shells(self.env["PATH"])):
            for signum in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP):
                with self.subTest(shell=shell, signum=signum):
                    cancel_and_retry(shell, shell_index, signum)

    def test_cancellation_during_publication_leaves_no_output_and_retry_succeeds(self):
        shim_dir = self.write_python_publish_shim("python-pause-shim")

        for shell_index, shell in enumerate(release_shells(self.env["PATH"])):
            for signum in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP):
                with self.subTest(shell=shell, signum=signum):
                    stem = f"publish-signal-{shell_index}-{signum}"
                    ready = self.tmp / f"{stem}-ready"
                    publish_env = {
                        "PATH": f"{shim_dir}{os.pathsep}{self.env['PATH']}",
                        "FAKE_PUBLISH_PAUSE": "before",
                        "FAKE_PUBLISH_READY": str(ready),
                    }
                    self.remove_path(self.out)
                    process = self.cancel_build(shell, signum, publish_env, ready)
                    self.assertNotEqual(process.returncode, 0)
                    self.assertFalse(self.out.exists() or self.out.is_symlink())
                    self.assertEqual([], list(self.tmp.glob(".sum-verify-release.*")))
                    retry = self.build(shell=shell)
                    self.assertEqual(retry.returncode, 0, retry.stderr)
                    self.assert_complete_output()

    def test_cancellation_after_atomic_publish_preserves_complete_output(self):
        shim_dir = self.write_python_publish_shim("python-after-shim")

        for shell_index, shell in enumerate(release_shells(self.env["PATH"])):
            for signum in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP):
                with self.subTest(shell=shell, signum=signum):
                    stem = f"after-publish-signal-{shell_index}-{signum}"
                    ready = self.tmp / f"{stem}-ready"
                    publish_env = {
                        "PATH": f"{shim_dir}{os.pathsep}{self.env['PATH']}",
                        "FAKE_PUBLISH_PAUSE": "after",
                        "FAKE_PUBLISH_READY": str(ready),
                    }
                    self.remove_path(self.out)
                    process = self.cancel_build(shell, signum, publish_env, ready)
                    self.assertNotEqual(process.returncode, 0)
                    self.assert_complete_output()
                    self.assertEqual([], list(self.tmp.glob(".sum-verify-release.*")))

    def test_competing_destination_at_atomic_publish_fails_closed(self):
        shim_dir = self.write_python_publish_shim("python-competitor-shim")

        for kind in ("nonempty", "emptydir", "file", "dangling"):
            with self.subTest(kind=kind):
                self.remove_path(self.out)
                missing = self.tmp / f"missing-for-{kind}"
                publish_env = {
                    "PATH": f"{shim_dir}{os.pathsep}{self.env['PATH']}",
                    "FAKE_PUBLISH_COMPETITOR": kind,
                    "FAKE_PUBLISH_COMPETITOR_DONE": str(self.tmp / f"competitor-{kind}-done"),
                    "FAKE_COMPETE_OUT": str(self.out),
                    "FAKE_COMPETE_MISSING": str(missing),
                }
                result = self.build(**publish_env)
                self.assertEqual(result.returncode, 1, result.stderr)
                self.assertIn("already exists", result.stderr)
                if kind == "nonempty":
                    self.assertTrue(self.out.is_dir())
                    self.assertEqual((self.out / "sentinel").read_text(), "sentinel\n")
                elif kind == "emptydir":
                    self.assertTrue(self.out.is_dir())
                    self.assertEqual([], list(self.out.iterdir()))
                elif kind == "file":
                    self.assertTrue(self.out.is_file())
                    self.assertEqual(self.out.read_text(), "sentinel\n")
                else:
                    self.assertTrue(self.out.is_symlink())
                    self.assertEqual(os.readlink(self.out), str(missing))
                    self.assertFalse(missing.exists())
                self.assertEqual([], list(self.tmp.glob(".sum-verify-release.*")))

    def test_existing_output_is_refused_before_build(self):
        self.out.mkdir()
        (self.out / "sentinel").write_text("sentinel\n")
        build_log = self.tmp / "builds.log"
        result = self.build(FAKE_BUILD_LOG=str(build_log))
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("already exists", result.stderr)
        self.assertEqual((self.out / "sentinel").read_text(), "sentinel\n")
        self.assertFalse(build_log.exists())

    def test_dangling_output_symlink_is_refused_before_build(self):
        missing = self.tmp / "missing destination"
        self.out.symlink_to(missing)
        build_log = self.tmp / "builds.log"
        for suffix in ("", "/"):
            with self.subTest(suffix=suffix):
                result = self.build(out=str(self.out) + suffix, FAKE_BUILD_LOG=str(build_log))
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("already exists", result.stderr)
                self.assertTrue(self.out.is_symlink())
                self.assertEqual(os.readlink(self.out), str(missing))
                self.assertFalse(missing.exists())
                self.assertFalse(build_log.exists())

    def test_empty_output_path_is_refused(self):
        result = subprocess.run(
            ["bash", str(self.repo / "mise-tasks" / SCRIPT.name), "1.2.3", ""],
            env=self.env, cwd=self.tmp, capture_output=True, text=True,
        )
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("output directory must not be empty", result.stderr)
        self.assertFalse((self.tmp / "dist").exists())

    def test_missing_output_parent_is_refused_before_build(self):
        out = self.tmp / "missing parent" / "out"
        build_log = self.tmp / "builds.log"
        result = self.build(out=out, FAKE_BUILD_LOG=str(build_log))
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("output parent directory", result.stderr)
        self.assertFalse((self.tmp / "missing parent").exists())
        self.assertFalse(build_log.exists())

    def test_last_target_with_dirty_vcs_stamp_is_refused(self):
        target = "sum-verify-linux-amd64"
        result = self.build(FAKE_DIRTY_TARGET=target)
        self.assert_refused(result, f"{target} reports vcs.modified=true, want false")

    def test_last_target_with_foreign_vcs_revision_is_refused(self):
        target = "sum-verify-linux-amd64"
        revision = "0000000000000000000000000000000000000000"
        result = self.build(FAKE_FOREIGN_REVISION_TARGET=target, FAKE_FOREIGN_REVISION=revision)
        self.assert_refused(result, f"{target} reports vcs.revision={revision}, want {self.revision}")

    def test_older_go_first_on_path_is_refused(self):
        self.assert_refused(self.build(FAKE_GOVERSION="go1.27.1"), f"build Go go1.27.1 is not the mise-pinned go{self.pin}")
        self.assertFalse(self.out.exists())

    def test_mise_go_override_does_not_lower_the_expected_version(self):
        result = self.build(FAKE_GOVERSION="go1.27.1", MISE_GO_VERSION="1.27.1")
        self.assert_refused(result, f"is not the mise-pinned go{self.pin}")

    def test_incoming_gotoolchain_is_neutralized(self):
        self.assertEqual(self.build(GOTOOLCHAIN="go1.27.1").returncode, 0)
        self.assertEqual(set(self.log.read_text().split()), {"local"})

    def test_binary_embedding_another_go_is_refused(self):
        self.assert_refused(self.build(FAKE_EMBEDDED="go1.27.1"), f"embeds go1.27.1, want go{self.pin}")

    def test_floating_or_missing_pin_is_refused(self):
        for toml in (
            '[tools]\ngo = "1.27"\n',
            '[tools]\npython = "3.13.5"\n',
            f'[tools]\ngo = "{self.pin}\\n"\n',
            f'[tools]\ngo = "{self.pin}\\n\\n"\n',
            f'[tools]\ngo = "{self.pin}\\u0000"\n',
            f'[tools]\ngo = "\\u0000{self.pin}"\n',
            f'[tools]\ngo = "{self.pin}\\r\\n"\n',
        ):
            with self.subTest(toml=toml):
                shutil.rmtree(self.out, ignore_errors=True)
                (self.repo / "mise.toml").write_text(toml)
                result = self.build()
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("mise.toml", result.stderr)
                self.assertFalse(self.out.exists())

    def test_pin_comes_from_toml_structure_not_text(self):
        # A multiline task string holding a fake [tools] table must not be read as the pin.
        (self.repo / "mise.toml").write_text(
            f'[tools] # pinned\ngo = "{self.pin}"\n\n[tasks.x]\nrun = """\n[tools]\ngo = "1.27.1"\n"""\n'
        )
        self.assert_refused(self.build(FAKE_GOVERSION="go1.27.1", MISE_GO_VERSION="1.27.1"), f"go{self.pin}")

    def test_real_pinned_go_ignores_incoming_overrides(self):
        real_env = {**self.git_env, "GOTOOLCHAIN": "go1.27.1", "MISE_GO_VERSION": "1.27.1"}
        result = subprocess.run(["bash", str(SCRIPT), "1.2.3", str(self.out)], env=real_env, capture_output=True, text=True)
        self.assertEqual(result.returncode, 0, result.stderr)
        revision = subprocess.run(
            ["git", "rev-parse", "HEAD"], cwd=ROOT, env=real_env, check=True, capture_output=True, text=True,
        ).stdout.strip()
        status = subprocess.run(
            ["git", "status", "--porcelain"], cwd=ROOT, env=real_env, check=True, capture_output=True, text=True,
        ).stdout
        want_modified = "true" if status else "false"
        for target in TARGETS:
            binary = self.out / f"sum-verify-{target}"
            self.assertIn(f"sum-verify-{target}: go{self.pin}", result.stdout)
            info = subprocess.run(["go", "version", "-m", str(binary)], check=True, capture_output=True, text=True).stdout
            lines = info.splitlines()
            self.assertIn(f"\tbuild\tvcs.revision={revision}", lines)
            self.assertIn(f"\tbuild\tvcs.modified={want_modified}", lines)

    def test_release_workflow_builds_through_the_guarded_script(self):
        workflow = WORKFLOW.read_text()
        self.assertIn("mise run -q build-sum-verify-release --", workflow)
        self.assertNotIn("scripts/build-sum-verify-release.sh", workflow)
        self.assertNotIn("go build", workflow)
        self.assertNotIn("mise current", workflow)


if __name__ == "__main__":
    unittest.main()
