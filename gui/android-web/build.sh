#!/usr/bin/env bash
#
# Builds the OpenDeezer Android web app (the web UI in a WebView, the engine in
# the same process) into app/build/outputs/apk/. The same steps as build.ps1,
# for Linux and macOS (and CI).
#
#   ./build.sh                                # web bundle, engine library, debug APK
#   SKIP_WEB=1 ./build.sh                     # reuse the existing gui/web/dist
#   ABIS="arm64-v8a armeabi-v7a" ./build.sh   # ABIs (default: arm64-v8a x86_64)
#   VARIANT=Release WEB_REVISION=2 ./build.sh # release APK of version x.y.z-web.2;
#                                             # signed only when the ANDROID_KEYSTORE_*
#                                             # variables are set (README.md)
#
# Requirements: Go, JDK 17+, the Android SDK (ANDROID_HOME) with an NDK
# (ANDROID_NDK_HOME, or the newest one under $ANDROID_HOME/ndk), and Node +
# pnpm unless SKIP_WEB is set. gomobile is not used.
#
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO="$(cd "$HERE/../.." && pwd)"
ABIS="${ABIS:-arm64-v8a x86_64}"
VARIANT="${VARIANT:-Debug}"
WEB_REVISION="${WEB_REVISION:-0}"
MIN_API=24 # minSdk in app/build.gradle.kts

SDK="${ANDROID_HOME:-${ANDROID_SDK_ROOT:-}}"
[[ -n "$SDK" && -d "$SDK" ]] || { echo "Android SDK not found: set ANDROID_HOME" >&2; exit 1; }
NDK="${ANDROID_NDK_HOME:-}"
if [[ -z "$NDK" || ! -d "$NDK" ]]; then
  NDK="$(ls -d "$SDK"/ndk/*/ 2>/dev/null | sort -V | tail -1)"
  NDK="${NDK%/}"
fi
[[ -n "$NDK" ]] || { echo "no Android NDK under $SDK/ndk: set ANDROID_NDK_HOME" >&2; exit 1; }
case "$(uname -s)" in
  Linux) HOST=linux-x86_64 ;;
  Darwin) HOST=darwin-x86_64 ;;
  *) echo "unsupported host $(uname -s): use build.ps1 on Windows" >&2; exit 1 ;;
esac
TOOLCHAIN="$NDK/toolchains/llvm/prebuilt/$HOST/bin"
[[ -d "$TOOLCHAIN" ]] || { echo "NDK toolchain not found: $TOOLCHAIN" >&2; exit 1; }

# 1. Web bundle. The embedded bundle must be the real app, not the demo.
if [[ -z "${SKIP_WEB:-}" ]]; then
  ( cd "$REPO/gui/web" && unset VITE_MOCK VITE_API_BASE VITE_API_PROXY NODE_ENV &&
      pnpm install --frozen-lockfile && pnpm build )
fi
[[ -f "$REPO/gui/web/dist/index.html" ]] || { echo "web bundle missing: run without SKIP_WEB" >&2; exit 1; }
# go:embed cannot reach outside its package directory.
rm -rf "$HERE/webui/dist"
cp -R "$REPO/gui/web/dist" "$HERE/webui/dist"

# 2. Engine library: corelib with the web host, one per ABI.
JNI_LIBS="$HERE/app/src/main/jniLibs"
rm -rf "$JNI_LIBS"
for abi in $ABIS; do
  goarm=""
  case "$abi" in
    arm64-v8a) goarch=arm64; cc="aarch64-linux-android$MIN_API-clang" ;;
    armeabi-v7a) goarch=arm; goarm=7; cc="armv7a-linux-androideabi$MIN_API-clang" ;;
    x86_64) goarch=amd64; cc="x86_64-linux-android$MIN_API-clang" ;;
    *) echo "unsupported ABI $abi" >&2; exit 1 ;;
  esac
  echo "==> Engine library for $abi"
  mkdir -p "$JNI_LIBS/$abi"
  ( cd "$REPO" && CGO_ENABLED=1 GOOS=android GOARCH="$goarch" GOARM="$goarm" CC="$TOOLCHAIN/$cc" \
      go build -buildmode=c-shared -trimpath -tags webapp -ldflags="-s -w" \
      -o "$JNI_LIBS/$abi/libopendeezer.so" ./corelib )
  # c-shared also writes a C header; the app binds through JNI names.
  rm -f "$JNI_LIBS/$abi/libopendeezer.h"
done

# 3. APK.
( cd "$HERE" && ANDROID_HOME="$SDK" ./gradlew --no-daemon "assemble$VARIANT" "-PwebRevision=$WEB_REVISION" )

echo "==> Done:"
ls "$HERE/app/build/outputs/apk/$(echo "$VARIANT" | tr '[:upper:]' '[:lower:]')"/*.apk | sed 's/^/    /'
