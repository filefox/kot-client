#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
export ANDROID_HOME="${ANDROID_HOME:-/opt/android-sdk}"
export NDK_HOME="${NDK_HOME:-$ANDROID_HOME/ndk/27.2.12479018}"

TARGETS="${TARGETS:-android-arm64}" bash "$ROOT_DIR/scripts/build-core.sh"

cd "$ROOT_DIR"
npx tauri android build --apk --debug --target aarch64
echo "==> APK outputs:"
find "$ROOT_DIR/src-tauri/gen/android/app/build/outputs/apk" -name "*.apk" -exec ls -lh {} \;
