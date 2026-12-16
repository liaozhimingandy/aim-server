#!/usr/bin/env bash
# Write build metadata and SHA256SUMS into an artifact directory.
set -euo pipefail

OUT_DIR="${1:?artifact directory required}"
PLATFORM="${2:?platform required}"
ARCH="${3:?architecture required}"

mkdir -p "$OUT_DIR"
GO_VERSION="$(go version | awk '{print $3}')"
BUILD_TIME="$(date -u +'%Y-%m-%dT%H:%M:%SZ')"
GIT_COMMIT="$(git rev-parse HEAD)"
GIT_BRANCH="${GITHUB_REF_NAME:-$(git rev-parse --abbrev-ref HEAD)}"
VERSION="${GITHUB_REF_NAME:-$(git describe --tags --always --dirty 2>/dev/null || echo dev)}"
RUN_ID="${GITHUB_RUN_ID:-local}"
PROJECT="aim-server"

cat > "$OUT_DIR/build-info.json" <<JSON
{
  "project": "$PROJECT",
  "version": "$VERSION",
  "git_commit": "$GIT_COMMIT",
  "branch": "$GIT_BRANCH",
  "go_version": "$GO_VERSION",
  "build_time": "$BUILD_TIME",
  "platform": "$PLATFORM",
  "architecture": "$ARCH",
  "workflow_run_id": "$RUN_ID"
}
JSON

(
  cd "$OUT_DIR"
  find . -type f ! -name SHA256SUMS -print0 | sort -z | xargs -0 sha256sum > SHA256SUMS
)
