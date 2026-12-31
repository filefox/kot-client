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
if [ -n "${KOT_VERSION:-}" ]; then
  KOT_LDFLAGS="$KOT_LDFLAGS -X main.version=${KOT_VERSION}"
fi
if [ -n "${CLIENT_VERSION:-}" ]; then
  CTL_LDFLAGS="$CTL_LDFLAGS -X main.version=${CLIENT_VERSION}"
fi

WINTUN_URL="https://www.wintun.net/builds/wintun-0.14.1.zip"
WINTUN_ZIP_SHA256="07c256185d6ee3652e09fa55c0b673e2624b565e02c4b9091c79ca7d2f24ef51"
WINTUN_AMD64_SHA256="e5da8447dc2c320edc0fc52fa01885c103de8c118481f683643cacc3220dafce"

sha256_file() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  else
    shasum -a 256 "$1" | awk '{print $1}'
  fi
}

ensure_wintun_amd64() {
  local dst="$BIN_DIR/wintun.dll"
  if [ -f "$dst" ] && [ "$(sha256_file "$dst")" = "$WINTUN_AMD64_SHA256" ]; then
    return 0
  fi
  if [ -n "${WINTUN_DLL:-}" ] && [ -f "$WINTUN_DLL" ] && [ "$(sha256_file "$WINTUN_DLL")" = "$WINTUN_AMD64_SHA256" ]; then
    cp "$WINTUN_DLL" "$dst"
    return 0
  fi
  local cache_zip="${WINTUN_CACHE_ZIP:-$ROOT_DIR/.cache/wintun-0.14.1.zip}"
  mkdir -p "$(dirname "$cache_zip")"
  if [ ! -f "$cache_zip" ] || [ "$(sha256_file "$cache_zip")" != "$WINTUN_ZIP_SHA256" ]; then
    echo "==> Downloading official Wintun 0.14.1..."
    curl -fSL "$WINTUN_URL" -o "$cache_zip"
    if [ "$(sha256_file "$cache_zip")" != "$WINTUN_ZIP_SHA256" ]; then
      echo "ERROR: wintun-0.14.1.zip SHA-256 mismatch" >&2
      rm -f "$cache_zip"
      exit 1
    fi
  fi
  if command -v unzip >/dev/null 2>&1; then
    unzip -p "$cache_zip" wintun/bin/amd64/wintun.dll > "$dst"
  elif command -v 7z >/dev/null 2>&1; then
    7z e -so "$cache_zip" wintun/bin/amd64/wintun.dll > "$dst"
  elif command -v python3 >/dev/null 2>&1; then
    python3 -c 'import sys,zipfile; sys.stdout.buffer.write(zipfile.ZipFile(sys.argv[1]).read("wintun/bin/amd64/wintun.dll"))' "$cache_zip" > "$dst"
  else
    tar -xOf "$cache_zip" wintun/bin/amd64/wintun.dll > "$dst"
  fi
  if [ "$(sha256_file "$dst")" != "$WINTUN_AMD64_SHA256" ]; then
    echo "ERROR: extracted wintun.dll SHA-256 mismatch" >&2
    rm -f "$dst"
    exit 1
  fi
}

build_windows() {
  mkdir -p "$BIN_DIR"
  echo "==> Building kot.exe (windows/amd64, commit=${KOT_COMMIT})"
  (cd "$KOT_DIR" && CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags="$KOT_LDFLAGS" -o "$BIN_DIR/kot.exe" ./cmd/kot)
  echo "==> Building kotctl.exe (windows/amd64, commit=${CLIENT_COMMIT})"
  (cd "$ROOT_DIR/core" && CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags="$CTL_LDFLAGS" -o "$BIN_DIR/kotctl.exe" .)
  ensure_wintun_amd64
  ls -lh "$BIN_DIR/kot.exe" "$BIN_DIR/kotctl.exe" "$BIN_DIR/wintun.dll"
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
