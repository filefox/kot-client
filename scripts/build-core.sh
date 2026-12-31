#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
KOT_DIR="${KOT_DIR:-$ROOT_DIR/../proxy}"
BIN_DIR="$ROOT_DIR/src-tauri/binaries"
JNILIBS="$ROOT_DIR/src-tauri/gen/android/app/src/main/jniLibs"

if [ ! -d "$KOT_DIR/cmd/kot" ]; then
  echo "ERROR: kot v3.0.0 source not found at $KOT_DIR" >&2
  echo "Set KOT_DIR=/path/to/kot and retry." >&2
  exit 1
fi

TARGETS="${TARGETS:-android-arm64 windows-amd64}"
KOT_COMMIT="$(git -C "$KOT_DIR" rev-parse --short HEAD 2>/dev/null || echo "")"
CLIENT_COMMIT="$(git -C "$ROOT_DIR" rev-parse --short HEAD 2>/dev/null || echo "")"
BUILD_DATE="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
KOT_LDFLAGS="-s -w -X main.commit=${KOT_COMMIT} -X main.buildDate=${BUILD_DATE}"
CTL_LDFLAGS="-s -w -X main.commit=${CLIENT_COMMIT} -X main.buildDate=${BUILD_DATE}"

build_windows() {
  mkdir -p "$BIN_DIR"
  echo "==> Building kot.exe (windows/amd64, commit=${KOT_COMMIT})"
  (cd "$KOT_DIR" && CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags="$KOT_LDFLAGS" -o "$BIN_DIR/kot.exe" ./cmd/kot)
  echo "==> Building kotctl.exe (windows/amd64, commit=${CLIENT_COMMIT})"
  (cd "$ROOT_DIR/core" && CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags="$CTL_LDFLAGS" -o "$BIN_DIR/kotctl.exe" .)
  ls -lh "$BIN_DIR/kot.exe" "$BIN_DIR/kotctl.exe"
}

build_linux() {
  local arch="${1:-amd64}"
  mkdir -p "$BIN_DIR"
  echo "==> Building kot (linux/$arch, commit=${KOT_COMMIT})"
  (cd "$KOT_DIR" && CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath -ldflags="$KOT_LDFLAGS" -o "$BIN_DIR/kot" ./cmd/kot)
  echo "==> Building kotctl (linux/$arch, commit=${CLIENT_COMMIT})"
  (cd "$ROOT_DIR/core" && CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath -ldflags="$CTL_LDFLAGS" -o "$BIN_DIR/kotctl" .)
  ls -lh "$BIN_DIR/kot" "$BIN_DIR/kotctl"
}

build_macos() {
  local arch="${1:-arm64}"
  mkdir -p "$BIN_DIR"
  echo "==> Building kot (darwin/$arch, commit=${KOT_COMMIT})"
  (cd "$KOT_DIR" && CGO_ENABLED=0 GOOS=darwin GOARCH="$arch" go build -trimpath -ldflags="$KOT_LDFLAGS" -o "$BIN_DIR/kot" ./cmd/kot)
  echo "==> Building kotctl (darwin/$arch, commit=${CLIENT_COMMIT})"
  (cd "$ROOT_DIR/core" && CGO_ENABLED=0 GOOS=darwin GOARCH="$arch" go build -trimpath -ldflags="$CTL_LDFLAGS" -o "$BIN_DIR/kotctl" .)
  ls -lh "$BIN_DIR/kot" "$BIN_DIR/kotctl"
}

build_android() {
  local abi="$1"
  local goos="$2"
  local goarch="$3"
  local out_dir="$JNILIBS/$abi"
  mkdir -p "$out_dir"
  echo "==> Building libkot.so ($abi / $goos/$goarch, commit=${KOT_COMMIT})"
  (cd "$KOT_DIR" && CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" go build -trimpath -ldflags="$KOT_LDFLAGS" -o "$out_dir/libkot.so" ./cmd/kot)
  echo "==> Building libkotctl.so ($abi / $goos/$goarch, commit=${CLIENT_COMMIT})"
  (cd "$ROOT_DIR/core" && CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" go build -trimpath -ldflags="$CTL_LDFLAGS" -o "$out_dir/libkotctl.so" .)
  ls -lh "$out_dir/libkot.so" "$out_dir/libkotctl.so"
}

for t in $TARGETS; do
  case "$t" in
    windows-amd64)  build_windows ;;
    linux-amd64)    build_linux amd64 ;;
    linux-arm64)    build_linux arm64 ;;
    darwin-arm64)   build_macos arm64 ;;
    darwin-amd64)   build_macos amd64 ;;
    android-arm64)  build_android "arm64-v8a" "android" "arm64" ;;
    android-x86_64) build_android "x86_64" "linux" "amd64" ;;
    *) echo "Unknown target: $t" >&2; exit 1 ;;
  esac
done

echo "==> Done building core binaries."
