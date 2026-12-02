"""Exercise the sum-verify release build guard that the tag-only release workflow runs."""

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
SCRIPT = ROOT / "scripts" / "build-sum-verify-release.sh"
FIXTURE_GIT_ENV = ROOT / "scripts" / "fixture_git_env.py"
WORKFLOW = ROOT / ".github" / "workflows" / "release-sum-verify.yml"
TARGETS = ("darwin-amd64", "darwin-arm64", "linux-amd64", "linux-arm64")

spec = importlib.util.spec_from_file_location("fixture_git_env", FIXTURE_GIT_ENV)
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


class ReleaseBuildGuardTest(unittest.TestCase):
    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp(prefix="release-build-"))
        self.addCleanup(shutil.rmtree, self.tmp, ignore_errors=True)
        self.pin = pinned_go()
        self.repo = self.tmp / "repo"
        (self.repo / "scripts").mkdir(parents=True)
        (self.repo / "tools" / "verify").mkdir(parents=True)
        shutil.copy2(SCRIPT, self.repo / "scripts" / SCRIPT.name)
        shutil.copy2(ROOT / "mise.toml", self.repo / "mise.toml")
        self.git_env = fixture_git_env.environment(self.tmp)
        subprocess.run(["git", "init"], cwd=self.repo, env=self.git_env, check=True, capture_output=True)
        subprocess.run(["git", "config", "user.name", "Sum Test"], cwd=self.repo, env=self.git_env, check=True)
        subprocess.run(["git", "config", "user.email", "sum-test@example.invalid"], cwd=self.repo, env=self.git_env, check=True)
        subprocess.run(["git", "add", "mise.toml", "scripts/build-sum-verify-release.sh"], cwd=self.repo, env=self.git_env, check=True)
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
        self.out = self.tmp / "out dir"

    def build(self, script=None, out=None, **env):
        output = self.out if out is None else out
        return subprocess.run(
            ["bash", str(script or self.repo / "scripts" / SCRIPT.name), "1.2.3", str(output)],
            env={**self.env, "FAKE_OUT_DIR": str(output), **env}, capture_output=True, text=True,
        )

    def assert_refused(self, result, message):
        self.assertNotEqual(result.returncode, 0, result.stdout)
        self.assertIn(message, result.stderr)
        self.assertFalse((self.out / "checksums.txt").exists())

    def test_pin_is_exact(self):
        self.assertRegex(self.pin, r"^\d+\.\d+\.\d+$")

    def test_matching_go_builds_every_target_with_checksums(self):
        result = self.build()
        self.assertEqual(result.returncode, 0, result.stderr)
        checksums = (self.out / "checksums.txt").read_text()
        for target in TARGETS:
            self.assertIn(f"sum-verify-{target}", checksums)
            self.assertIn(f"sum-verify-{target}: go{self.pin}", result.stdout)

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

        def cancel_and_retry(signum):
            stem = f"cp-signal-{signum}"
            cp_env = {
                "PATH": f"{shim_dir}{os.pathsep}{self.env['PATH']}",
                "FAKE_CP_COUNT": str(self.tmp / f"{stem}-count"),
                "FAKE_CP_PAUSE_ARMED": str(self.tmp / f"{stem}-armed"),
                "FAKE_CP_PAUSE_READY": str(self.tmp / f"{stem}-ready"),
            }
            shutil.rmtree(self.out, ignore_errors=True)
            ready = Path(cp_env["FAKE_CP_PAUSE_READY"])
            process = subprocess.Popen(
                ["bash", str(self.repo / "scripts" / SCRIPT.name), "1.2.3", str(self.out)],
                env={**self.env, "FAKE_OUT_DIR": str(self.out), **cp_env},
                stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True, start_new_session=True,
            )
            try:
                deadline = time.monotonic() + 10
                while time.monotonic() < deadline and not ready.exists() and process.poll() is None:
                    time.sleep(0.01)
                self.assertTrue(ready.exists(), "copy shim did not reach the second copy")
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
            self.assertNotEqual(process.returncode, 0)
            self.assertFalse(self.out.exists())
            retry = self.build(**cp_env)
            self.assertEqual(retry.returncode, 0, retry.stderr)
            for target in TARGETS:
                self.assertTrue((self.out / f"sum-verify-{target}").exists())
            self.assertTrue((self.out / "checksums.txt").exists())

        for signum in (signal.SIGTERM, signal.SIGINT):
            with self.subTest(signum=signum):
                cancel_and_retry(signum)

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
            ["bash", str(self.repo / "scripts" / SCRIPT.name), "1.2.3", ""],
            env=self.env, cwd=self.tmp, capture_output=True, text=True,
        )
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("output directory must not be empty", result.stderr)
        self.assertFalse((self.tmp / "dist").exists())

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
        self.assertIn("scripts/build-sum-verify-release.sh", workflow)
        self.assertNotIn("go build", workflow)
        self.assertNotIn("mise current", workflow)


if __name__ == "__main__":
    unittest.main()
