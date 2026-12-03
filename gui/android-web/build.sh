#!/usr/bin/env bash
#
# Builds the OpenDeezer Android web app (the web UI in a WebView, the engine in
# the same process) into app/build/outputs/apk/. The same steps as build.ps1,
# for Linux and macOS (and CI); it also runs under Git Bash on Windows.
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
# The APK is also copied to a stable name next to Gradle's own:
#   release, signed:  OpenDeezer-web-android-<versionName>.apk
#   debug:            OpenDeezer-web-debug-android-<versionName>.apk
# An unsigned release keeps Gradle's name (app-release-unsigned.apk) only, so
# that it cannot be mistaken for something to publish.
#
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO="$(cd "$HERE/../.." && pwd)"
ABIS="${ABIS:-arm64-v8a x86_64}"
VARIANT="${VARIANT:-Debug}"
WEB_REVISION="${WEB_REVISION:-0}"
MIN_API=24 # minSdk in app/build.gradle.kts

case "$VARIANT" in
  Debug | Release) ;;
  *) echo "VARIANT must be Debug or Release, not '$VARIANT'" >&2; exit 1 ;;
esac
[[ "$WEB_REVISION" =~ ^[0-9]{1,2}$ ]] || { echo "WEB_REVISION must be a number from 0 to 99" >&2; exit 1; }

EXE="" # suffix of the NDK compiler wrappers
case "$(uname -s)" in
  Linux) HOST=linux-x86_64 ;;
  Darwin) HOST=darwin-x86_64 ;;
  MINGW* | MSYS*) HOST=windows-x86_64; EXE=".cmd" ;;
  *) echo "unsupported host $(uname -s)" >&2; exit 1 ;;
esac

SDK="${ANDROID_HOME:-${ANDROID_SDK_ROOT:-}}"
if [[ -z "$SDK" && -n "${LOCALAPPDATA:-}" ]]; then
  SDK="$LOCALAPPDATA/Android/Sdk" # where Android Studio puts it on Windows
fi
[[ -n "$SDK" && -d "$SDK" ]] || { echo "Android SDK not found: set ANDROID_HOME" >&2; exit 1; }
NDK="${ANDROID_NDK_HOME:-}"
if [[ -z "$NDK" || ! -d "$NDK" ]]; then
  NDK="$(find "$SDK/ndk" -mindepth 1 -maxdepth 1 -type d 2>/dev/null | sort -V | tail -1)"
fi
[[ -n "$NDK" ]] || { echo "no Android NDK under $SDK/ndk: set ANDROID_NDK_HOME" >&2; exit 1; }
TOOLCHAIN="$NDK/toolchains/llvm/prebuilt/$HOST/bin"
[[ -d "$TOOLCHAIN" ]] || { echo "NDK toolchain not found: $TOOLCHAIN" >&2; exit 1; }
if [[ -n "$EXE" ]]; then
  # Go and Gradle are Windows programs here: give them Windows paths.
  SDK="$(cygpath -m "$SDK")"
  TOOLCHAIN="$(cygpath -m "$TOOLCHAIN")"
fi
for tool in go java; do
  command -v "$tool" >/dev/null || { echo "$tool not found on PATH" >&2; exit 1; }
done

# 1. Web bundle. The embedded bundle must be the real app, not the demo.
if [[ -z "${SKIP_WEB:-}" ]]; then
  command -v pnpm >/dev/null || { echo "pnpm not found on PATH (or set SKIP_WEB=1)" >&2; exit 1; }
  # Settings > About names this build: the APK's version name (as Gradle
  # makes it from internal/version and WEB_REVISION) and the commit.
  upstream=$(sed -n 's/^[[:space:]]*const[[:space:]]\{1,\}Number[[:space:]]*=[[:space:]]*"\([0-9.]\{1,\}\)".*/\1/p' "$REPO/internal/version/version.go" | head -1)
  web_build="Android"
  [[ -n "$upstream" ]] && web_build="Android $upstream-web.$WEB_REVISION"
  [[ "$VARIANT" == Debug ]] && web_build="$web_build-debug"
  ( cd "$REPO/gui/web" && unset VITE_MOCK VITE_API_BASE VITE_API_PROXY NODE_ENV &&
      export OPENDEEZER_WEB_BUILD="$web_build" &&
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
    arm64-v8a) goarch=arm64; cc="aarch64-linux-android$MIN_API-clang$EXE" ;;
    armeabi-v7a) goarch=arm; goarm=7; cc="armv7a-linux-androideabi$MIN_API-clang$EXE" ;;
    x86_64) goarch=amd64; cc="x86_64-linux-android$MIN_API-clang$EXE" ;;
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

# 4. Stable name.
variant_dir="$(echo "$VARIANT" | tr '[:upper:]' '[:lower:]')"
APK_DIR="$HERE/app/build/outputs/apk/$variant_dir"
# Gradle records what it built; the version name is read from there, not guessed.
version_name="$(sed -n 's/.*"versionName": *"\([^"]*\)".*/\1/p' "$APK_DIR/output-metadata.json" | head -1)"
[[ -n "$version_name" ]] || { echo "no versionName in $APK_DIR/output-metadata.json" >&2; exit 1; }
rm -f "$APK_DIR"/OpenDeezer-web-*.apk
if [[ "$VARIANT" == Debug ]]; then
  cp "$APK_DIR/app-debug.apk" "$APK_DIR/OpenDeezer-web-debug-android-${version_name%-debug}.apk"
elif [[ -f "$APK_DIR/app-release.apk" ]]; then
  cp "$APK_DIR/app-release.apk" "$APK_DIR/OpenDeezer-web-android-$version_name.apk"
else
  echo "==> No signing key (ANDROID_KEYSTORE_FILE): the release APK is unsigned and cannot be installed."
fi

echo "==> Done:"
find "$APK_DIR" -maxdepth 1 -name '*.apk' | sort | sed 's/^/    /'
