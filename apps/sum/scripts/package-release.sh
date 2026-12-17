#!/bin/sh
# Build the four-platform optional Sum release matrix.
# Usage: apps/sum/scripts/package-release.sh OUT_DIR [VERSION]
set -eu
here=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
if [ "$#" -lt 1 ] || [ "$#" -gt 2 ]; then
  echo "usage: $0 OUT_DIR [VERSION]" >&2
  exit 2
fi
out=$1
version=${2:-dev}
unset GOROOT
cd "$here"
exec env -u GOOS -u GOARCH -u CGO_ENABLED go run -mod=readonly ./cmd/sum-release --out "$out" --version "$version" --source "$here"
