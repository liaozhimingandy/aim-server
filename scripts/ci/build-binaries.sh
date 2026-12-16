#!/usr/bin/env bash
# Build every AIM Server cmd entrypoint and the startup helper tools.
set -euo pipefail

OUT_DIR="${1:?output directory required}"
TARGET_OS="${2:-linux}"
TARGET_ARCH="${3:-amd64}"
ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$ROOT_DIR"

VERSION="${VERSION:-$(git describe --tags --always --dirty 2>/dev/null || echo dev)}"
GIT_COMMIT="${GIT_COMMIT:-$(git rev-parse HEAD 2>/dev/null || echo unknown)}"
GIT_BRANCH="${GIT_BRANCH:-$(git rev-parse --abbrev-ref HEAD 2>/dev/null || echo unknown)}"
BUILD_DATE="${BUILD_DATE:-$(date -u +'%Y-%m-%dT%H:%M:%SZ')}"
VERSION_PACKAGE="github.com/aim-im/aim-tools/version"

export CGO_ENABLED=0
export GOOS="$TARGET_OS"
export GOARCH="$TARGET_ARCH"

LDFLAGS="-s -w"
LDFLAGS="$LDFLAGS -X ${VERSION_PACKAGE}.gitVersion=${VERSION}"
LDFLAGS="$LDFLAGS -X ${VERSION_PACKAGE}.gitCommit=${GIT_COMMIT}"
LDFLAGS="$LDFLAGS -X ${VERSION_PACKAGE}.gitTreeState=dirty"
LDFLAGS="$LDFLAGS -X ${VERSION_PACKAGE}.buildDate=${BUILD_DATE}"

mkdir -p "$OUT_DIR"
if [[ "$OUT_DIR" == */bin/platforms/* ]]; then
  BIN_ROOT="${OUT_DIR%%/platforms/*}"
else
  BIN_ROOT="$(dirname "$OUT_DIR")"
fi
TOOLS_OUT_DIR="$BIN_ROOT/tools/$TARGET_OS/$TARGET_ARCH"
mkdir -p "$TOOLS_OUT_DIR"

find cmd -type f -name main.go -print0 | sort -z | while IFS= read -r -d '' mainfile; do
  pkg_dir="$(dirname "$mainfile")"
  pkg_rel="${pkg_dir#./}"
  name="$(basename "$pkg_dir")"
  echo "building $name ($pkg_rel)"
  go build -trimpath -ldflags "$LDFLAGS" -o "$OUT_DIR/$name" "./$pkg_rel"
done

for tool in check-free-memory check-component; do
  if [ -f "tools/$tool/main.go" ]; then
    echo "building tool $tool"
    go build -trimpath -ldflags "$LDFLAGS" -o "$TOOLS_OUT_DIR/$tool" "./tools/$tool"
  fi
done

find "$OUT_DIR" "$TOOLS_OUT_DIR" -maxdepth 1 -type f | sort
