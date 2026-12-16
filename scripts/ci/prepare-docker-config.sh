#!/usr/bin/env bash
# Create a CI-only config copy for the Docker startup check.
# The committed production config is not modified.
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
OUT_DIR="${1:?config output directory required}"

rm -rf "$OUT_DIR"
mkdir -p "$OUT_DIR"
cp -a "$ROOT_DIR/config/." "$OUT_DIR/"

# GitHub Actions service containers expose Redis without AUTH.
sed -i.bak 's/^password: .*/password: ""/' "$OUT_DIR/redis.yml"
# The smoke test does not configure an offline push provider; leaving geTui
# selected would trip the fail-fast credential validation at startup.
sed -i.bak 's/^enable: geTui$/enable: none/' "$OUT_DIR/aim-push.yml"
# Static service discovery cannot use auto-assigned API ports.
sed -i.bak 's/autoSetPorts: true/autoSetPorts: false/' "$OUT_DIR/aim-api.yml"
# Avoid a second listener in the single-service smoke test.
sed -i.bak '0,/^  enable: true/s//  enable: false/' "$OUT_DIR/aim-api.yml"
rm -f "$OUT_DIR"/*.bak

grep -q 'autoSetPorts: false' "$OUT_DIR/aim-api.yml"
echo "CI config prepared at $OUT_DIR"
