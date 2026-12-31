#!/usr/bin/env bash
# Native macOS build & packaging script for kot-client (.app.tar.gz + .dmg)
# Usage:
#   ARCH=arm64 ./scripts/build-macos.sh       # Apple Silicon (M1/M2/M3/M4)
#   ARCH=amd64 ./scripts/build-macos.sh       # Intel x86_64
#   ARCH=universal ./scripts/build-macos.sh   # Universal binary (arm64 + x86_64)
set -euo pipefail

if [ "$(uname -s)" != "Darwin" ]; then
  echo "ERROR: scripts/build-macos.sh must run on macOS (for WKWebView/Tauri bundling)." >&2
  echo "On Linux, use GitHub Actions workflow .github/workflows/release-client.yml or cross-compile core via:" >&2
  echo "  TARGETS='darwin-arm64 darwin-amd64' bash scripts/build-core.sh" >&2
  exit 1
fi

ROOT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
KOT_DIR="${KOT_DIR:-$ROOT_DIR/../proxy}"
BIN_DIR="$ROOT_DIR/src-tauri/binaries"
DIST_DIR="${DIST_DIR:-$ROOT_DIR/dist}"
VERSION="${VERSION:-v$(node -p "require('$ROOT_DIR/package.json').version")}"

HOST_ARCH="$(uname -m)"
DEFAULT_ARCH="arm64"
[ "$HOST_ARCH" = "x86_64" ] && DEFAULT_ARCH="amd64"
ARCH="${ARCH:-$DEFAULT_ARCH}"

mkdir -p "$BIN_DIR" "$DIST_DIR"

TMP_DIRS=()
cleanup() {
  for d in "${TMP_DIRS[@]:-}"; do
    [ -n "$d" ] && rm -rf "$d"
  done
}
trap cleanup EXIT

case "$ARCH" in
  arm64|aarch64)
    ARCH="arm64"
    RUST_TARGET="aarch64-apple-darwin"
    TARGETS="darwin-arm64" KOT_DIR="$KOT_DIR" CLIENT_VERSION="$VERSION" bash "$ROOT_DIR/scripts/build-core.sh"
    ;;
  amd64|x86_64)
    ARCH="amd64"
    RUST_TARGET="x86_64-apple-darwin"
    TARGETS="darwin-amd64" KOT_DIR="$KOT_DIR" CLIENT_VERSION="$VERSION" bash "$ROOT_DIR/scripts/build-core.sh"
    ;;
  universal)
    RUST_TARGET="universal-apple-darwin"
    TMP_BIN="$(mktemp -d)"
    TMP_DIRS+=("$TMP_BIN")
    TARGETS="darwin-arm64" KOT_DIR="$KOT_DIR" CLIENT_VERSION="$VERSION" bash "$ROOT_DIR/scripts/build-core.sh"
    cp "$BIN_DIR/kot" "$TMP_BIN/kot-arm64"
    cp "$BIN_DIR/kotctl" "$TMP_BIN/kotctl-arm64"
    TARGETS="darwin-amd64" KOT_DIR="$KOT_DIR" CLIENT_VERSION="$VERSION" bash "$ROOT_DIR/scripts/build-core.sh"
    cp "$BIN_DIR/kot" "$TMP_BIN/kot-amd64"
    cp "$BIN_DIR/kotctl" "$TMP_BIN/kotctl-amd64"
    echo "==> Creating universal macOS Go binaries via lipo"
    lipo -create "$TMP_BIN/kot-arm64" "$TMP_BIN/kot-amd64" -output "$BIN_DIR/kot"
    lipo -create "$TMP_BIN/kotctl-arm64" "$TMP_BIN/kotctl-amd64" -output "$BIN_DIR/kotctl"
    chmod 0755 "$BIN_DIR/kot" "$BIN_DIR/kotctl"
    ;;
  *)
    echo "ERROR: unsupported ARCH=$ARCH (use arm64, amd64, or universal)" >&2
    exit 1
    ;;
esac

cd "$ROOT_DIR"
echo "==> Building Tauri macOS .app bundle (target=$RUST_TARGET, version=$VERSION)"
npx tauri build \
  --target "$RUST_TARGET" \
  --config src-tauri/tauri.macos.conf.json \
  --bundles app

BUNDLE_DIR="$ROOT_DIR/src-tauri/target/$RUST_TARGET/release/bundle"
APP_PATH="$BUNDLE_DIR/macos/kot.app"
if [ ! -d "$APP_PATH" ]; then
  APP_PATH="$(find "$BUNDLE_DIR/macos" -maxdepth 1 -name '*.app' -print -quit)"
fi
if [ ! -d "$APP_PATH" ]; then
  echo "ERROR: built .app bundle not found in $BUNDLE_DIR/macos" >&2
  exit 1
fi

# Ensure bundled Go binaries inside Resources are executable and apply ad-hoc signature.
chmod 0755 "$APP_PATH/Contents/Resources/kot" "$APP_PATH/Contents/Resources/kotctl" 2>/dev/null || true
if [ -z "${APPLE_SIGNING_IDENTITY:-}" ]; then
  codesign --force --deep --sign - "$APP_PATH" 2>/dev/null || true
fi

OUT_TAR="$DIST_DIR/kot-client-${VERSION}-darwin-${ARCH}.tar.gz"
echo "==> Packaging $OUT_TAR"
COPYFILE_DISABLE=1 tar -C "$(dirname "$APP_PATH")" -czf "$OUT_TAR" "$(basename "$APP_PATH")"

OUT_DMG="$DIST_DIR/kot-client-${VERSION}-darwin-${ARCH}.dmg"
echo "==> Packaging $OUT_DMG via hdiutil"
DMG_STAGE="$(mktemp -d)"
TMP_DIRS+=("$DMG_STAGE")
cp -R "$APP_PATH" "$DMG_STAGE/"
ln -s /Applications "$DMG_STAGE/Applications"
rm -f "$OUT_DMG"
hdiutil create \
  -volname "kot ${VERSION}" \
  -srcfolder "$DMG_STAGE" \
  -ov \
  -format UDZO \
  "$OUT_DMG"

ls -lh "$DIST_DIR"/kot-client-"${VERSION}"-darwin-"${ARCH}".*
