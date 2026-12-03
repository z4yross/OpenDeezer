# Builds the OpenDeezer Android web app (the web UI in a WebView, the engine in
# the same process) into app/build/outputs/apk/.
#
#   ./build.ps1                     # web bundle, engine library, debug APK
#   ./build.ps1 -SkipWeb            # reuse the existing gui/web/dist
#   ./build.ps1 -Abis arm64-v8a     # only these ABIs (default: arm64-v8a, x86_64)
#   ./build.ps1 -Release            # release APK; signed only when the
#                                   # ANDROID_KEYSTORE_* variables are set (README.md)
#   ./build.ps1 -WebRevision 2      # the N of version x.y.z-web.N (0..99)
#
# Needs: Go, JDK 17+, the Android SDK with an NDK (ANDROID_HOME, or the default
# %LOCALAPPDATA%\Android\Sdk; ANDROID_NDK_HOME picks a specific NDK), and
# Node + pnpm unless -SkipWeb is given. gomobile is not used.
# Runs on Windows PowerShell 5.1 and on PowerShell 7.

param(
    [switch]$SkipWeb,
    [switch]$Release,
    [ValidateSet('arm64-v8a', 'armeabi-v7a', 'x86_64')]
    [string[]]$Abis = @('arm64-v8a', 'x86_64'),
    [ValidateRange(0, 99)]
    [int]$WebRevision = 0
)

$ErrorActionPreference = 'Stop'
$here = $PSScriptRoot
$repo = (Resolve-Path (Join-Path $here '..\..')).Path
$web = Join-Path $repo 'gui\web'
$dist = Join-Path $web 'dist'
$embedDist = Join-Path $here 'webui\dist'
$jniLibs = Join-Path $here 'app\src\main\jniLibs'
$minApi = 24 # minSdk in app/build.gradle.kts

function Invoke-Checked([string]$what, [scriptblock]$cmd) {
    & $cmd
    if ($LASTEXITCODE -ne 0) { throw "$what failed (exit code $LASTEXITCODE)" }
}

foreach ($tool in 'go', 'java') {
    if (-not (Get-Command $tool -ErrorAction SilentlyContinue)) { throw "$tool not found on PATH" }
}

# Android SDK and NDK.
$sdk = @($env:ANDROID_HOME, $env:ANDROID_SDK_ROOT, (Join-Path $env:LOCALAPPDATA 'Android\Sdk')) |
    Where-Object { $_ -and (Test-Path $_) } | Select-Object -First 1
if (-not $sdk) { throw 'Android SDK not found: set ANDROID_HOME' }
$ndk = $env:ANDROID_NDK_HOME
if (-not $ndk -or -not (Test-Path $ndk)) {
    $ndk = Get-ChildItem (Join-Path $sdk 'ndk') -Directory -ErrorAction SilentlyContinue |
        Sort-Object { [version]$_.Name } -Descending | Select-Object -First 1 -ExpandProperty FullName
}
if (-not $ndk) { throw "no Android NDK under $sdk\ndk: install one with the SDK manager or set ANDROID_NDK_HOME" }
$toolchain = Join-Path $ndk 'toolchains\llvm\prebuilt\windows-x86_64\bin'
if (-not (Test-Path $toolchain)) { throw "NDK toolchain not found: $toolchain" }

# 1. Web bundle.
if (-not $SkipWeb) {
    if (-not (Get-Command pnpm -ErrorAction SilentlyContinue)) { throw 'pnpm not found on PATH (or pass -SkipWeb)' }
    # The embedded bundle must be the real app: a shell that still has
    # VITE_MOCK set would bake the demo in, VITE_API_BASE another engine.
    $viteVars = 'VITE_MOCK', 'VITE_API_BASE', 'VITE_API_PROXY', 'NODE_ENV'
    $savedVite = @{}
    foreach ($name in $viteVars) {
        $savedVite[$name] = [Environment]::GetEnvironmentVariable($name, 'Process')
        [Environment]::SetEnvironmentVariable($name, $null, 'Process')
    }
    Push-Location $web
    try {
        Invoke-Checked 'pnpm install' { pnpm install --frozen-lockfile }
        Invoke-Checked 'pnpm build' { pnpm build }
    }
    finally {
        Pop-Location
        foreach ($name in $viteVars) { [Environment]::SetEnvironmentVariable($name, $savedVite[$name], 'Process') }
    }
}
if (-not (Test-Path (Join-Path $dist 'index.html'))) {
    throw "web bundle missing: $dist\index.html. Run this script without -SkipWeb, or 'pnpm build' in gui/web."
}
# go:embed cannot reach outside its package directory: the engine library
# embeds this copy (gui/android-web/webui).
if (Test-Path $embedDist) { Remove-Item $embedDist -Recurse -Force }
Copy-Item $dist $embedDist -Recurse

# 2. Engine library: corelib with the web host, one per ABI.
$targets = @{
    'arm64-v8a'   = @{ GOARCH = 'arm64'; GOARM = ''; CC = "aarch64-linux-android$minApi-clang.cmd" }
    'armeabi-v7a' = @{ GOARCH = 'arm'; GOARM = '7'; CC = "armv7a-linux-androideabi$minApi-clang.cmd" }
    'x86_64'      = @{ GOARCH = 'amd64'; GOARM = ''; CC = "x86_64-linux-android$minApi-clang.cmd" }
}
$goVars = 'CGO_ENABLED', 'GOOS', 'GOARCH', 'GOARM', 'CC'
$savedGo = @{}
foreach ($name in $goVars) { $savedGo[$name] = [Environment]::GetEnvironmentVariable($name, 'Process') }
if (Test-Path $jniLibs) { Remove-Item $jniLibs -Recurse -Force }
Push-Location $repo
try {
    foreach ($abi in $Abis) {
        $t = $targets[$abi]
        $outDir = Join-Path $jniLibs $abi
        New-Item -ItemType Directory -Force $outDir | Out-Null
        $lib = Join-Path $outDir 'libopendeezer.so'
        Write-Host "==> Engine library for $abi"
        $env:CGO_ENABLED = '1'
        $env:GOOS = 'android'
        $env:GOARCH = $t.GOARCH
        $env:GOARM = $t.GOARM
        $env:CC = Join-Path $toolchain $t.CC
        Invoke-Checked "go build ($abi)" {
            go build -buildmode=c-shared -trimpath -tags webapp '-ldflags=-s -w' -o $lib ./corelib
        }
        # c-shared also writes a C header; the app binds through JNI names.
        Remove-Item (Join-Path $outDir 'libopendeezer.h') -ErrorAction SilentlyContinue
    }
}
finally {
    Pop-Location
    foreach ($name in $goVars) { [Environment]::SetEnvironmentVariable($name, $savedGo[$name], 'Process') }
}

# 3. APK.
$variant = if ($Release) { 'Release' } else { 'Debug' }
$savedHome = $env:ANDROID_HOME
$env:ANDROID_HOME = $sdk
Push-Location $here
try {
    Invoke-Checked 'gradle' { & (Join-Path $here 'gradlew.bat') --no-daemon "assemble$variant" "-PwebRevision=$WebRevision" }
}
finally {
    Pop-Location
    $env:ANDROID_HOME = $savedHome
}

$apkDir = Join-Path $here ("app\build\outputs\apk\" + $variant.ToLower())

# 4. Stable name, next to Gradle's own:
#   release, signed:  OpenDeezer-web-android-<versionName>.apk
#   debug:            OpenDeezer-web-debug-android-<versionName>.apk
# An unsigned release keeps Gradle's name (app-release-unsigned.apk) only, so
# that it cannot be mistaken for something to publish.
# Gradle records what it built; the version name is read from there, not guessed.
$metadata = Get-Content (Join-Path $apkDir 'output-metadata.json') -Raw | ConvertFrom-Json
$versionName = $metadata.elements[0].versionName
if (-not $versionName) { throw "no versionName in $apkDir\output-metadata.json" }
Get-ChildItem $apkDir -Filter 'OpenDeezer-web-*.apk' | Remove-Item -Force
if (-not $Release) {
    $plain = $versionName -replace '-debug$', ''
    Copy-Item (Join-Path $apkDir 'app-debug.apk') (Join-Path $apkDir "OpenDeezer-web-debug-android-$plain.apk")
}
elseif (Test-Path (Join-Path $apkDir 'app-release.apk')) {
    Copy-Item (Join-Path $apkDir 'app-release.apk') (Join-Path $apkDir "OpenDeezer-web-android-$versionName.apk")
}
else {
    Write-Host '==> No signing key (ANDROID_KEYSTORE_FILE): the release APK is unsigned and cannot be installed.'
}

Write-Host '==> Done:'
Get-ChildItem $apkDir -Filter *.apk | ForEach-Object { Write-Host "    $($_.FullName)" }
