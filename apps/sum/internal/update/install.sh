#!/bin/sh
# Install or update the Sum app from its latest GitHub release.
#
# usage: install.sh [latest|install]
#   (no argument)  install or update, then open Sum
#   latest         print the latest released version
#   install        install or update without opening Sum
#
# SUM_INSTALL_PREFIX selects the installation prefix (default: $HOME/.local).
set -eu

# Everything runs from main, called on the last line, so a download cut short
# runs nothing.
main() {
  mode=${1:-open}

  releases=${SUM_RELEASES_URL:-https://api.github.com/repos/douglasjarquin/sum/releases?per_page=100}
  prefix=${SUM_INSTALL_PREFIX:-$HOME/.local}

  fail() {
    echo "sum install: $*" >&2
    exit 1
  }

  case $mode in
    open | latest | install) ;;
    *) fail "usage: install.sh [latest|install]" ;;
  esac
  case $(uname -s) in
    Darwin) os=darwin ;;
    Linux) os=linux ;;
    *) fail "unsupported operating system $(uname -s)" ;;
  esac
  case $(uname -m) in
    arm64 | aarch64) arch=arm64 ;;
    x86_64 | amd64) arch=amd64 ;;
    *) fail "unsupported architecture $(uname -m)" ;;
  esac

  # App releases are tagged sum-vX.Y.Z; other tags in the repository, and
  # prereleases, do not match. The highest version wins, whatever the order.
  listing=$(curl -fsSL --connect-timeout 10 --max-time 30 "$releases") || fail "cannot reach the release list at $releases"
  url=$(printf '%s\n' "$listing" | tr ',' '\n' |
    sed -n "s|.*\"browser_download_url\": *\"\(https\{0,1\}://[^\"]*/sum-v\([0-9][0-9]*\.[0-9][0-9]*\.[0-9][0-9]*\)/sum-\2-$os-$arch\.tar\.gz\)\".*|\2 \1|p" |
    sort -t. -k1,1n -k2,2n -k3,3n | tail -n 1 | cut -d' ' -f2)
  [ -n "$url" ] || fail "no Sum release is published for $os/$arch"
  archive=${url##*/}
  name=${archive%.tar.gz}
  version=${name#sum-}
  version=${version%-"$os"-"$arch"}

  if [ "$mode" = latest ]; then
    printf '%s\n' "$version"
    exit 0
  fi

  lib=$prefix/lib
  link=$prefix/bin/sum
  if [ -e "$link" ] || [ -L "$link" ]; then
    [ "$(readlink "$link" 2>/dev/null || true)" = "../lib/sum/sum" ] ||
      fail "$link exists and is not a Sum installation; refusing to replace it"
  fi
  mkdir -p "$lib" "$prefix/bin"
  if [ -e "$lib/sum" ] && [ ! -f "$lib/sum/manifest.json" ]; then
    fail "$lib/sum exists and is not a Sum installation; refusing to replace it"
  fi
  # Stage beside the destination so the final move is a rename.
  work=$(mktemp -d "$lib/.sum-install.XXXXXX")
  # Put the previous installation back if the replacement did not land.
  cleanup() {
    if [ -d "$work/previous" ] && [ ! -e "$lib/sum" ]; then
      mv "$work/previous" "$lib/sum" || true
    fi
    rm -rf "$work"
  }
  trap cleanup EXIT
  trap 'exit 1' INT TERM HUP

  curl -fsSL --connect-timeout 10 --max-time 900 -o "$work/$archive" "$url" || fail "cannot download $url"
  curl -fsSL --connect-timeout 10 --max-time 30 -o "$work/SHA256SUMS" "${url%/*}/SHA256SUMS" || fail "cannot download the release checksums"
  want=$(awk -v file="$archive" '$2 == file { print $1 }' "$work/SHA256SUMS")
  [ -n "$want" ] || fail "the release checksums do not list $archive"
  if command -v sha256sum >/dev/null 2>&1; then
    got=$(sha256sum "$work/$archive" | awk '{ print $1 }')
  else
    got=$(shasum -a 256 "$work/$archive" | awk '{ print $1 }')
  fi
  [ "$got" = "$want" ] || fail "checksum mismatch for $archive"

  tar -xzf "$work/$archive" -C "$work"
  src=$work/$name
  [ -x "$src/bin/sum" ] || fail "$archive does not contain bin/sum"
  mkdir "$work/sum"
  chmod 700 "$work/sum"
  cp -R "$src/bin/." "$work/sum/"
  cp "$src/manifest.json" "$src/manifest.sha256" "$src/uninstall.sh" "$work/sum/"

  if [ -e "$lib/sum" ]; then
    # A running host keeps using the files being replaced; stop it first.
    # The next launch starts the new one.
    "$link" host stop >/dev/null 2>&1 || true
    mv "$lib/sum" "$work/previous"
  fi
  mv "$work/sum" "$lib/sum" || fail "cannot place the installation at $lib/sum"
  [ -L "$link" ] || ln -s "../lib/sum/sum" "$link"
  # exec below would skip the exit trap.
  cleanup
  trap - EXIT INT TERM HUP
  printf 'sum %s installed at %s\n' "$version" "$link"

  [ "$mode" = open ] || exit 0

  # macOS ships an unrelated /usr/bin/sum, so the installation directory has to
  # come first on PATH for the bare command to open Sum.
  if [ "$(command -v sum 2>/dev/null || true)" != "$link" ]; then
    line="export PATH=\"$prefix/bin:\$PATH\""
    rc=
    case ${SHELL:-} in
      */zsh) rc=${ZDOTDIR:-$HOME}/.zshrc ;;
      */bash)
        rc=$HOME/.bashrc
        if [ "$os" = darwin ]; then
          # macOS terminals start bash as a login shell, which reads only the
          # first of these that exists; creating one would hide the others.
          rc=$HOME/.bash_profile
          for file in "$HOME/.bash_profile" "$HOME/.bash_login" "$HOME/.profile"; do
            if [ -e "$file" ]; then
              rc=$file
              break
            fi
          done
        fi
        ;;
    esac
    if [ -n "$rc" ] && grep -qsF "$line" "$rc"; then
      printf 'Open a new terminal to use the sum command.\n'
    elif [ -n "$rc" ] && { printf '\n# Sum\n%s\n' "$line" >>"$rc"; } 2>/dev/null; then
      printf 'Added %s to PATH in %s; open a new terminal to use the sum command.\n' "$prefix/bin" "$rc"
    else
      printf 'Put %s first on PATH to use the sum command:\n  %s\n' "$prefix/bin" "$line"
    fi
  fi

  # Piped from curl, stdin is the script; the terminal UI needs the terminal.
  if [ -t 1 ] && (: </dev/tty) 2>/dev/null; then
    exec "$link" </dev/tty
  fi
  printf 'Run %s to open Sum.\n' "$link"
}

main "$@"
