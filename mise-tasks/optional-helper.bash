# Sourced by the optional sum-judge and sum-route file tasks.
# This file is not executable, so mise does not list it as a task.
# shellcheck shell=bash

# Build one optional helper with a locked release, and optionally install it.
# SUM_BIN_DIR is the directory that receives the binary, defaulting to
# $HOME/.local/bin. Relative SUM_BIN_DIR and CARGO_TARGET_DIR values are
# resolved from MISE_ORIGINAL_CWD when set, otherwise from the process
# working directory, and canonicalized when that directory exists.
# Absolute paths are kept as given. Without CARGO_TARGET_DIR, the build
# uses tools/<helper>/target inside this checkout.
OPTIONAL_HELPER_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)"
OPTIONAL_HELPER_TMP=""

optional_helper_cleanup() {
  if [[ -n "${OPTIONAL_HELPER_TMP}" && -e "${OPTIONAL_HELPER_TMP}" ]]; then
    rm -f "${OPTIONAL_HELPER_TMP}"
  fi
}

optional_helper_main() {
  local bin="${1:?usage: optional_helper_main <sum-judge|sum-route> <manifest> <build|install>}"
  local manifest="${2:?usage: optional_helper_main <sum-judge|sum-route> <manifest> <build|install>}"
  local mode="${3:?usage: optional_helper_main <sum-judge|sum-route> <manifest> <build|install>}"
  local caller_pwd target_dir built dest

  case "$bin:$manifest:$mode" in
    sum-judge:tools/judge/Cargo.toml:build|sum-judge:tools/judge/Cargo.toml:install) ;;
    sum-route:tools/route/Cargo.toml:build|sum-route:tools/route/Cargo.toml:install) ;;
    *)
      echo "refusing unexpected optional helper invocation: $bin $manifest $mode" >&2
      exit 2
      ;;
  esac

  # mise file tasks cd to the checkout before this script starts.
  caller_pwd="${MISE_ORIGINAL_CWD:-$(pwd -P)}"
  if [[ -d "$caller_pwd" ]]; then
    caller_pwd="$(cd "$caller_pwd" && pwd -P)"
  fi
  cd "$OPTIONAL_HELPER_ROOT"

  if ! command -v cargo >/dev/null 2>&1; then
    echo "cargo is not available. Ordinary native Sum does not need Cargo. Optional helper ${bin} was not built." >&2
    exit 127
  fi

  if [[ -n "${CARGO_TARGET_DIR:-}" ]]; then
    target_dir="$CARGO_TARGET_DIR"
    case "$target_dir" in
      /*) ;;
      *) target_dir="$caller_pwd/$target_dir" ;;
    esac
  else
    target_dir="$OPTIONAL_HELPER_ROOT/$(dirname "$manifest")/target"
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

  if [[ -n "${SUM_BIN_DIR:-}" ]]; then
    dest="$SUM_BIN_DIR"
    case "$dest" in
      /*) ;;
      *) dest="$caller_pwd/$dest" ;;
    esac
  elif [[ -n "${HOME:-}" ]]; then
    dest="$HOME/.local/bin"
  else
    echo "HOME is unset and SUM_BIN_DIR is unset, so ${bin} has no install directory." >&2
    exit 1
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
