# OpenDeezer for Android (web UI)

The React web UI (`gui/web`) as a standalone Android app: the Go engine runs
inside the app, serves the UI on `127.0.0.1` and plays through the phone's
audio output. No PC is needed.

This is a different app from `gui/android` (the upstream Kotlin/Compose
client). It has its own application id, `io.github.z4yross.opendeezer`, so it
installs next to the upstream app and is signed with its own key. Debug builds
use `io.github.z4yross.opendeezer.debug` and sit next to a release install.

## How it works

- **Engine**: `corelib` built for Android with `-tags webapp` as a JNI library
  (`libopendeezer.so`), the same web host as `--serve` and the desktop app.
  The web bundle is embedded in the library (`gui/android-web/webui`).
  gomobile is not involved: `corelib` is a `main` package, which gomobile
  cannot bind, and `go build -buildmode=c-shared` with the NDK compiler builds
  it as it is. The JNI entry points are in `corelib/webapp_android.go`, the
  logic behind them in `corelib/webapp_shell.go` and `internal/webshell`.
- **UI**: `MainActivity` is a full-screen WebView on `http://127.0.0.1:7655/`
  (a free port when that one is taken). It never leaves that origin: other
  links open in the browser. Back is the page's own back; at the first screen
  the app goes to the background and keeps playing.
- **Edge to edge**: the main window draws behind transparent status and
  navigation bars. WebView's `env(safe-area-inset-*)` does not report the
  system bars, so `MainActivity` passes the real insets (bars and cutout, in
  CSS pixels) to the page as `--shell-inset-top/right/bottom/left` on every
  inset change and page load; `gui/web/src/styles/tokens.css` folds them into
  `--safe-*`, which the layout rules use. The keyboard shrinks the web view
  instead. The sign-in screen keeps solid bars: it shows Deezer's page.
- **Icon**: the adaptive icon's foreground (`mipmap-*/ic_launcher_foreground.png`)
  is rasterised from `gui/web/public/icons/icon-maskable-512.png`, because the
  mark's blur and grain cannot be written as a vector drawable. The themed
  (monochrome) layer and the notification icon are vectors of the same outline.
- **Loopback guard**: on Android every app can reach `127.0.0.1`. The engine
  creates a random secret at each start and answers 403 to any request that
  does not carry it in a cookie; only this app's WebView has the cookie.
  Cleartext HTTP is allowed to `127.0.0.1` only (`network_security_config`).
  The LAN listener (phones joining with the link) stays off until it is turned on in
  the UI, as on desktop.
- **Playback in the background**: `PlaybackService` is a foreground
  `mediaPlayback` service with a media session and notification, audio focus,
  a pause when headphones are unplugged, and a wake lock and Wi-Fi lock while
  a track plays.
- **Sign-in**: "Sign in with Deezer" in the UI opens `LoginActivity`, a
  WebView on Deezer's own sign-in page. When Deezer sets the `arl` cookie it is
  handed to the engine and the web session is wiped. The value is never
  logged. Pasting an ARL in the UI works too.

## Build

Requirements: Go, JDK 17+, the Android SDK with an NDK and platform 35 /
build-tools 35.0.0, Node + pnpm.

Windows:

```powershell
./build.ps1                   # web bundle, engine library, debug APK
./build.ps1 -SkipWeb          # reuse gui/web/dist
./build.ps1 -Abis arm64-v8a   # default: arm64-v8a, x86_64 (emulator)
```

Linux / macOS:

```sh
./build.sh
ABIS="arm64-v8a armeabi-v7a" VARIANT=Release WEB_REVISION=2 ./build.sh
```

The APK is written to `app/build/outputs/apk/debug/app-debug.apk`. Install it
with `adb install -r app/build/outputs/apk/debug/app-debug.apk`.

Nothing generated is committed: the engine library (`app/src/main/jniLibs`),
the bundle copy (`webui/dist`) and the Gradle output are ignored.

## Versions

`versionName` is `<upstream version>-web.<revision>`, for example
`3.1.4-web.2`; the upstream version is read from `internal/version`.
`versionCode` is `major*1000000 + minor*10000 + patch*100 + revision`
(`3010402` for that example). The revision (0 to 99) is passed with
`-WebRevision` / `WEB_REVISION` and must go up with every release of the same
upstream version.

## Release signing

A release build is signed when these environment variables are set, and left
unsigned otherwise:

| Variable | Value |
| --- | --- |
| `ANDROID_KEYSTORE_FILE` | path of the PKCS12 keystore |
| `ANDROID_KEYSTORE_PASSWORD` | its password |
| `ANDROID_KEY_ALIAS` | the key's alias |
| `ANDROID_KEY_PASSWORD` | the same password (PKCS12 has one) |

The keystore is the app's identity: an update signed with another key does not
install over the existing app. Keep it out of the repository and keep backups.
See `docs/ANDROID_SIGNING.md` for how upstream handles its own key; this app
needs a key of its own.

## Known limits

- Sign-in and playback need a real Deezer account and have only been checked
  as far as the app start, the UI and the sign-in screen opening on an
  emulator.
- The UI texts are the desktop ones ("this computer").
- Letting phones join needs the device's network address; whether the
  engine can read it on Android has not been verified on a real device.
