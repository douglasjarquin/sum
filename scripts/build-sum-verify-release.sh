#!/usr/bin/env bash
# Build the sum-verify release binaries and checksums.txt, refusing any Go other
# than the exact version the committed mise.toml pins. The tag-only release
# workflow runs this script; tests/test_release_build.py exercises it on pull
# requests.
#
# Usage: scripts/build-sum-verify-release.sh <version> [<output dir>]
set -euo pipefail

version="${1:?usage: build-sum-verify-release.sh <version> [<output dir>]}"
out="${2-dist}"
[[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "version $version is not X.Y.Z" >&2; exit 1; }
if [[ -z "$out" ]]; then
  echo "output directory must not be empty" >&2
  exit 1
fi
while [[ "$out" == */ && "$out" != "/" ]]; do
  out="${out%/}"
done

case "$out" in /*) ;; *) out="$PWD/$out" ;; esac
repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)"
cd "$repo_root"

# Released binaries embed the toolchain that built them. Read the pin with
# mise's TOML parser from the committed file only: `mise current go` follows
# MISE_GO_VERSION, `mise shell`, and local config, which could lower both the
# compiler and the expected version together. Never let GOTOOLCHAIN switch
# toolchains, and refuse any other go found first on PATH.
export GOTOOLCHAIN=local
# Command substitution drops NUL bytes and strips every trailing newline, so a
# pin such as "1.27.4\n" or "1.27.4\u0000" could look exact once in a variable.
# Keep mise's raw output and require it to be byte-for-byte the value plus the
# single terminator mise prints.
raw_pin_file="$(mktemp)"
staging=""
publish_dir=""
published=0
cleanup() {
  rm -f "$raw_pin_file"
  if [[ -n "$staging" ]]; then
    rm -rf "$staging"
  fi
  if [[ -n "$publish_dir" && "$published" -eq 0 ]]; then
    rm -rf "$publish_dir"
  fi
}
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM
trap cleanup EXIT

# Publish with one atomic no-clobber rename. A signal before the rename leaves no
# output at all; a signal after it can only leave the complete output. Keep this
# in Python so the operation is the platform's rename syscall even when tests
# substitute a fake go command.
publish_no_clobber() {
python3 - "$1" "$2" <<'PY'
import ctypes
import errno
import os
import sys

source_arg = sys.argv[1]
dest_arg = sys.argv[2]
source = os.fsencode(source_arg)
dest = os.fsencode(dest_arg)
libc = ctypes.CDLL(None, use_errno=True)

if sys.platform == "darwin":
    operation = "renamex_np(RENAME_EXCL)"
    try:
        rename = libc.renamex_np
    except AttributeError:
        print("renamex_np is unavailable on this macOS Python", file=sys.stderr)
        raise SystemExit(1)
    rename.argtypes = [ctypes.c_char_p, ctypes.c_char_p, ctypes.c_uint]
    rename.restype = ctypes.c_int
    result = rename(source, dest, 0x00000004)
elif sys.platform.startswith("linux"):
    operation = "renameat2(RENAME_NOREPLACE)"
    try:
        rename = libc.renameat2
    except AttributeError:
        print("renameat2 is unavailable on this Linux Python", file=sys.stderr)
        raise SystemExit(1)
    rename.argtypes = [ctypes.c_int, ctypes.c_char_p, ctypes.c_int, ctypes.c_char_p, ctypes.c_uint]
    rename.restype = ctypes.c_int
    result = rename(-100, source, -100, dest, 1)
else:
    print(f"atomic no-clobber publication is unsupported on {sys.platform}", file=sys.stderr)
    raise SystemExit(1)

if result != 0:
    error = ctypes.get_errno()
    if error == errno.EEXIST:
        print(f"output directory {dest_arg} already exists", file=sys.stderr)
    else:
        print(f"cannot publish {source_arg} to {dest_arg} with {operation}: {os.strerror(error)}", file=sys.stderr)
    raise SystemExit(1)
PY
}
mise config get --file mise.toml tools.go > "$raw_pin_file" || { echo "cannot read tools.go from mise.toml" >&2; exit 1; }
pinned_go="$(cat "$raw_pin_file")"
if ! printf '%s\n' "$pinned_go" | cmp -s - "$raw_pin_file"; then
  echo "mise.toml tools.go must read back as exactly an x.y.z Go version followed by one LF; mise printed other bytes" >&2
  exit 1
fi
if [[ ! "$pinned_go" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  echo "mise.toml must pin an exact Go version (x.y.z) as tools.go, not '$pinned_go'" >&2
  exit 1
fi
want_go="go$pinned_go"
build_go="$(go env GOVERSION)"
if [[ "$build_go" != "$want_go" ]]; then
  echo "build Go $build_go is not the mise-pinned $want_go" >&2
  exit 1
fi

# A fresh output directory keeps stale binaries out of checksums.txt. Refuse an
# existing one before spending time on the build; create it only after every
# binary has been verified.
if [[ -e "$out" || -L "$out" ]]; then
  echo "output directory $out already exists" >&2
  exit 1
fi
out_parent="$(dirname "$out")"
if [[ ! -d "$out_parent" ]]; then
  echo "output parent directory $out_parent does not exist" >&2
  exit 1
fi
if ! command -v python3 >/dev/null 2>&1; then
  echo "python3 is required for atomic release publication" >&2
  exit 1
fi

# Go stamps vcs.modified by inspecting the worktree at each build. Stage every
# binary outside the repository so the first artifact cannot make later targets
# look dirty when the requested output directory is inside the worktree.
staging="$(mktemp -d "${TMPDIR:-/tmp}/sum-verify-release.XXXXXX")"
staging="$(cd "$staging" && pwd -P)"
case "$staging" in
  "$repo_root"/*)
    echo "temporary build directory $staging must be outside the repository" >&2
    exit 1
    ;;
esac

if ! head_revision="$(git rev-parse HEAD)"; then
  echo "cannot read the HEAD revision for release build provenance" >&2
  exit 1
fi
if ! initial_status="$(git status --porcelain)"; then
  echo "cannot inspect worktree cleanliness for release build provenance" >&2
  exit 1
fi
if [[ -n "$initial_status" ]]; then
  want_modified=true
else
  want_modified=false
fi

bins=()
for target in darwin/arm64 darwin/amd64 linux/arm64 linux/amd64; do
  os="${target%/*}"
  arch="${target#*/}"
  bin="sum-verify-$os-$arch"
  bins+=("$bin")
  (cd tools/verify && CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -trimpath \
    -ldflags "-s -w -X github.com/douglasjarquin/sum/tools/verify/internal/tool.Version=$version" \
    -o "$staging/$bin" ./cmd/sum-verify)
  # Read build info by basename so an output path with spaces cannot split the field.
  info="$(cd "$staging" && go version -m "$bin")"
  embedded_go="$(printf '%s\n' "$info" | awk 'NR == 1 {print $2}')"
  if [[ "$embedded_go" != "$want_go" ]]; then
    echo "$bin embeds $embedded_go, want $want_go" >&2
    exit 1
  fi
  revision="$(printf '%s\n' "$info" | awk '$1 == "build" && $2 ~ /^vcs\.revision=/ {print substr($2, 14)}')"
  if [[ "$revision" != "$head_revision" ]]; then
    echo "$bin reports vcs.revision=$revision, want $head_revision" >&2
    exit 1
  fi
  modified="$(printf '%s\n' "$info" | awk '$1 == "build" && $2 ~ /^vcs\.modified=/ {print substr($2, 14)}')"
  if [[ "$modified" != "$want_modified" ]]; then
    echo "$bin reports vcs.modified=$modified, want $want_modified for the pre-build worktree" >&2
    exit 1
  fi
done

(
  cd "$staging"
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum sum-verify-* > checksums.txt
  else
    shasum -a 256 sum-verify-* > checksums.txt
  fi
)

if ! publish_dir="$(mktemp -d "$out_parent/.sum-verify-release.XXXXXX")"; then
  echo "cannot create temporary publication directory in $out_parent" >&2
  exit 1
fi
for bin in "${bins[@]}"; do
  cp "$staging/$bin" "$publish_dir/$bin"
done
cp "$staging/checksums.txt" "$publish_dir/checksums.txt"
publish_no_clobber "$publish_dir" "$out"
published=1
cd "$out"
go version sum-verify-*
