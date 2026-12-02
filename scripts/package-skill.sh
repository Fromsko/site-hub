#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
VERSION="${VERSION:-v0.1.0}"
STAGE_DIR="$(mktemp -d)"
trap 'rm -rf "$STAGE_DIR"' EXIT

PKG_ROOT="$STAGE_DIR/sitehub-skill-$VERSION"
mkdir -p "$PKG_ROOT/bin/linux-amd64" "$PKG_ROOT/bin/darwin-arm64" "$PKG_ROOT/bin/windows-amd64"

cp -a "$ROOT_DIR/skill/." "$PKG_ROOT/"

cd "$ROOT_DIR"
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags="-s -w" -o "$PKG_ROOT/bin/linux-amd64/sitehub" ./cmd/sitehub
CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -ldflags="-s -w" -o "$PKG_ROOT/bin/darwin-arm64/sitehub" ./cmd/sitehub
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -ldflags="-s -w" -o "$PKG_ROOT/bin/windows-amd64/sitehub.exe" ./cmd/sitehub

(cd "$PKG_ROOT/bin" && sha256sum linux-amd64/sitehub darwin-arm64/sitehub windows-amd64/sitehub.exe > SHA256SUMS)

mkdir -p "$ROOT_DIR/internal/assets/dist"
rm -f "$ROOT_DIR/internal/assets/dist/skill.zip"
(cd "$STAGE_DIR" && zip -qr "$ROOT_DIR/internal/assets/dist/skill.zip" "sitehub-skill-$VERSION")

echo "Packaged $ROOT_DIR/internal/assets/dist/skill.zip"
