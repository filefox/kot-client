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

build_windows() {
  mkdir -p "$BIN_DIR"
  echo "==> Building kot.exe (windows/amd64)"
  (cd "$KOT_DIR" && CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o "$BIN_DIR/kot.exe" ./cmd/kot)
  echo "==> Building kotctl.exe (windows/amd64)"
  (cd "$ROOT_DIR/core" && CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o "$BIN_DIR/kotctl.exe" .)
  ls -lh "$BIN_DIR/kot.exe" "$BIN_DIR/kotctl.exe"
}

build_linux() {
  mkdir -p "$BIN_DIR"
  echo "==> Building kot (linux/amd64)"
  (cd "$KOT_DIR" && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o "$BIN_DIR/kot" ./cmd/kot)
  echo "==> Building kotctl (linux/amd64)"
  (cd "$ROOT_DIR/core" && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o "$BIN_DIR/kotctl" .)
  ls -lh "$BIN_DIR/kot" "$BIN_DIR/kotctl"
}

build_macos() {
  local arch="${1:-arm64}"
  mkdir -p "$BIN_DIR"
  echo "==> Building kot (darwin/$arch)"
  (cd "$KOT_DIR" && CGO_ENABLED=0 GOOS=darwin GOARCH="$arch" go build -trimpath -ldflags="-s -w" -o "$BIN_DIR/kot" ./cmd/kot)
  echo "==> Building kotctl (darwin/$arch)"
  (cd "$ROOT_DIR/core" && CGO_ENABLED=0 GOOS=darwin GOARCH="$arch" go build -trimpath -ldflags="-s -w" -o "$BIN_DIR/kotctl" .)
  ls -lh "$BIN_DIR/kot" "$BIN_DIR/kotctl"
}

build_android() {
  local abi="$1"
  local goos="$2"
  local goarch="$3"
  local out_dir="$JNILIBS/$abi"
  mkdir -p "$out_dir"
  echo "==> Building libkot.so ($abi / $goos/$goarch)"
  (cd "$KOT_DIR" && CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" go build -trimpath -ldflags="-s -w" -o "$out_dir/libkot.so" ./cmd/kot)
  echo "==> Building libkotctl.so ($abi / $goos/$goarch)"
  (cd "$ROOT_DIR/core" && CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" go build -trimpath -ldflags="-s -w" -o "$out_dir/libkotctl.so" .)
  ls -lh "$out_dir/libkot.so" "$out_dir/libkotctl.so"
}

for t in $TARGETS; do
  case "$t" in
    windows-amd64) build_windows ;;
    linux-amd64)   build_linux ;;
    darwin-arm64)  build_macos arm64 ;;
    darwin-amd64)  build_macos amd64 ;;
    android-arm64) build_android "arm64-v8a" "android" "arm64" ;;
    android-x86_64) build_android "x86_64" "linux" "amd64" ;;
    *) echo "Unknown target: $t" >&2; exit 1 ;;
  esac
done

echo "==> Done building core binaries."
