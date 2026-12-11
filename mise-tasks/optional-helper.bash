# Sourced by the optional sum-judge and sum-route file tasks.
# This file is not executable, so mise does not list it as a task.
# shellcheck shell=bash

# Build one optional helper with a locked release, and optionally install it.
# SUM_BIN_DIR is the directory that receives the binary, defaulting to
# $HOME/.local/bin. A custom SUM_BIN_DIR or CARGO_TARGET_DIR must be an
# absolute path. A relative value exits before Cargo runs and creates no
# directories. Without CARGO_TARGET_DIR, the build uses
# tools/<helper>/target inside this checkout.
OPTIONAL_HELPER_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)"
OPTIONAL_HELPER_TMP=""

# Fail before any build or install work when an override is not absolute.
optional_helper_require_absolute() {
  local name="$1"
  local value="$2"
  case "$value" in
    /*) return 0 ;;
  esac
  echo "${name} must be an absolute path." >&2
  exit 1
}

optional_helper_cleanup() {
  if [[ -n "${OPTIONAL_HELPER_TMP}" && -e "${OPTIONAL_HELPER_TMP}" ]]; then
    rm -f "${OPTIONAL_HELPER_TMP}"
  fi
}

optional_helper_main() {
  local bin="${1:?usage: optional_helper_main <sum-judge|sum-route> <manifest> <build|install>}"
  local manifest="${2:?usage: optional_helper_main <sum-judge|sum-route> <manifest> <build|install>}"
  local mode="${3:?usage: optional_helper_main <sum-judge|sum-route> <manifest> <build|install>}"
  local target_dir built dest

  case "$bin:$manifest:$mode" in
    sum-judge:tools/judge/Cargo.toml:build|sum-judge:tools/judge/Cargo.toml:install) ;;
    sum-route:tools/route/Cargo.toml:build|sum-route:tools/route/Cargo.toml:install) ;;
    *)
      echo "refusing unexpected optional helper invocation: $bin $manifest $mode" >&2
      exit 2
      ;;
  esac

  # Reject relative overrides before Cargo or mkdir. mise 2026.9.3 with
  # --cd sets both pwd and MISE_ORIGINAL_CWD to the checkout, so a relative
  # path cannot be recovered from the caller's directory.
  if [[ -n "${SUM_BIN_DIR:-}" ]]; then
    optional_helper_require_absolute SUM_BIN_DIR "$SUM_BIN_DIR"
    dest="$SUM_BIN_DIR"
  elif [[ "$mode" == "install" ]]; then
    if [[ -z "${HOME:-}" ]]; then
      echo "HOME is unset and SUM_BIN_DIR is unset, so ${bin} has no install directory." >&2
      exit 1
    fi
    optional_helper_require_absolute HOME "$HOME"
    dest="$HOME/.local/bin"
  fi

  if [[ -n "${CARGO_TARGET_DIR:-}" ]]; then
    optional_helper_require_absolute CARGO_TARGET_DIR "$CARGO_TARGET_DIR"
    target_dir="$CARGO_TARGET_DIR"
  else
    target_dir="$OPTIONAL_HELPER_ROOT/$(dirname "$manifest")/target"
  fi

  cd "$OPTIONAL_HELPER_ROOT"

  if [[ -n "${MISE_RUST_VERSION:-}" ]]; then
    export RUSTUP_TOOLCHAIN="$MISE_RUST_VERSION"
  fi

  if ! command -v cargo >/dev/null 2>&1; then
    echo "cargo is not available. Ordinary native Sum does not need Cargo. Optional helper ${bin} was not built." >&2
    exit 127
  fi

  command cargo build --release --locked --manifest-path "$manifest" --target-dir "$target_dir"

  built="$target_dir/release/$bin"
  if [[ ! -f "$built" ]]; then
    echo "cargo did not produce ${built}" >&2
    exit 1
  fi

  if [[ "$mode" == "build" ]]; then
    printf '%s\n' "$built"
    return 0
  fi

  if [[ -e "$dest" && ! -d "$dest" ]]; then
    echo "install directory ${dest} exists and is not a directory" >&2
    exit 1
  fi
  mkdir -p "$dest"
  if [[ ! -w "$dest" ]]; then
    echo "install directory ${dest} is not writable" >&2
    exit 1
  fi

  OPTIONAL_HELPER_TMP="$(mktemp "${dest}/.${bin}.XXXXXX")"
  # mv consumes the temp path. Remove it only when the install stops first.
  trap optional_helper_cleanup EXIT
  cp -f "$built" "$OPTIONAL_HELPER_TMP"
  chmod 755 "$OPTIONAL_HELPER_TMP"
  mv -f "$OPTIONAL_HELPER_TMP" "${dest}/${bin}"
  OPTIONAL_HELPER_TMP=""
  trap - EXIT
  printf '%s\n' "${dest}/${bin}"
}
