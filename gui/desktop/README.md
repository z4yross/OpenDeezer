# OpenDeezer desktop (Wails v2)

The web UI (`gui/web`) in a native window, with the engine in the same
process. One executable, no installer; it needs the WebView2 runtime, which
Windows 11 ships.

## Build

```powershell
./gui/desktop/build.ps1            # pnpm build in gui/web, then the app
./gui/desktop/build.ps1 -SkipWeb   # reuse the existing gui/web/dist
./gui/desktop/build.ps1 -DevTools  # allow the WebView2 dev tools (Ctrl+Shift+F12)
./gui/desktop/build.ps1 -Variant test  # build/OpenDeezer-test.exe, see below
```

Output: `gui/desktop/build/OpenDeezer.exe`. Close a running OpenDeezer first:
Windows locks the executable. `-Variant NAME` builds `OpenDeezer-NAME.exe`
instead, titled "OpenDeezer (NAME)" and with a single-instance id of its own,
so it runs next to the real app; give it another profile with
`$env:APPDATA = <some temp dir>` and another `--port`.

`-SkipWeb` refuses a `gui/web/dist` that is older than the web sources. The
file version of the executable comes from `internal/version`.

Needs Go, MinGW-w64 (`gcc` for cgo, `windres` for the icon and manifest) and,
without `-SkipWeb`, Node with pnpm. The Wails CLI is not needed: the script
runs `go build -tags webapp,desktop,production -ldflags "-s -w -H windowsgui"
./corelib` itself. Wails is an ordinary Go dependency (`go.mod`).

GNU ld prints `.rsrc merge failure: multiple non-default manifests` during the
link. It is harmless: MinGW adds a default manifest and ours replaces it. The
script checks that ours is in the executable.

## Run

```powershell
./gui/desktop/build/OpenDeezer.exe [--port N] [--lan-addr IP[:PORT]] [--no-auto-login]
```

- `--port` (default 7655): loopback port of the UI and its API. If it is
  taken, a free port is used for that run. The UI's local storage belongs to
  the origin, port included, so UI preferences do not follow to another port.
- `--lan-addr`, `--no-auto-login`: as for `--serve` (see `docs/web-api.md`).

There is no console. Logs go to `%APPDATA%\opendeezer\opendeezer.log`
(`OPENDEEZER_LOG=debug` for more); the webview profile is in
`%APPDATA%\opendeezer\webview`. A command line the app does not understand is
logged and shown in the window, with the options.

"Sign in with Deezer" opens Deezer's own sign-in page in a second window
(`internal/deezerlogin`, WebView2), takes the session cookie once you are
signed in and closes. That window has a throwaway profile under
`%APPDATA%\opendeezer\webview-login`, deleted when it closes, and can only
show pages of `deezer.com`; see "Sign-in window" in `docs/web-api.md`. The
Google, Apple and Facebook buttons of that page do not work there.

Launching the app again brings the running window to the front. Closing the
window quits: playback stops, the listeners close and the process exits.

## How it fits together

- The entry point is `corelib/desktop_main.go` (build tags `webapp` and
  `desktop`). The engine is package `main` in `corelib`, so the desktop entry
  lives next to the other two: no tag builds the shared library, `webapp`
  builds the headless server, `webapp,desktop` builds this app.
- The app starts the same loopback HTTP server as `--serve` and the window
  loads `http://127.0.0.1:<port>/` from it. The Wails asset server only serves
  a page that redirects there. Reason: the asset server cannot stream a
  response body on Windows, and the UI reads `/api/events` as a stream. As a
  result the UI runs exactly as in a browser, no allowlist entry is needed for
  a `wails` origin, and the phone remote and party mode use the same listeners.
- The UI has no access to the Wails IPC (it is bound to the asset server's
  origin) and no Go methods are bound.
- The web bundle is embedded by `webui/embed.go` from `webui/dist`, a copy of
  `gui/web/dist` the build script makes (go:embed cannot read outside its
  package). The copy is not checked in. Building without it fails with
  `pattern all:dist: no matching files found`.
- Icon: `icon/make-icon.ps1` renders `gui/web/public/logo.svg` to
  `icon/appicon.png` and `icon/icon.ico` (needs Microsoft Edge and
  ImageMagick). Both are checked in; rerun it when the logo changes.
  `windows/resources.rc` and `windows/app.manifest` are compiled into a `.syso`
  that exists in `corelib` only during the build, because a `.syso` is linked
  into every build of its package, the shared library included.

## Not done yet

- Media keys and the system media overlay (SMTC), tray icon, minimise to tray.
- Remembering the window size and position.
- Installer and code signing.
- The sign-in window on macOS and Linux: `internal/deezerlogin` has a window
  for Windows only (`Supported()` is false elsewhere and the UI then offers
  the ARL field alone). The counterparts are a `WKWebView` reading
  `WKHTTPCookieStore` and a WebKitGTK view reading its `WebKitCookieManager`,
  as `gui/macos` and `gui/gnome` already do.
- macOS and Linux: the Go code is portable, the build script is not. Needed:
  a build script per OS run on that OS (cgo and the webview do not cross
  compile), WebKit2GTK dev packages on Linux, an `.app` bundle with
  `Info.plist` and an `.icns` icon on macOS (from `icon/appicon.png`), and a
  check that the webview may load `http://127.0.0.1` there.
