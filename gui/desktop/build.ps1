# Builds the OpenDeezer desktop app (web UI in a Wails v2 window, engine in the
# same process) into gui/desktop/build/OpenDeezer.exe.
#
#   ./build.ps1                 # web bundle, then the app
#   ./build.ps1 -SkipWeb        # reuse the existing gui/web/dist
#   ./build.ps1 -DevTools       # allow the WebView2 dev tools (Ctrl+Shift+F12)
#   ./build.ps1 -Variant test   # build/OpenDeezer-test.exe, titled "OpenDeezer
#                               # (test)", which runs next to the real app (own
#                               # single-instance id)
#
# Needs: Go, a C compiler for cgo (MinGW-w64 gcc, which also provides windres),
# and Node + pnpm unless -SkipWeb is given. The Wails CLI is not used.
# Runs on Windows PowerShell 5.1 and on PowerShell 7.

param(
    [switch]$SkipWeb,
    [switch]$DevTools,
    [ValidatePattern('^[A-Za-z0-9]*$')]
    [string]$Variant = ''
)

$ErrorActionPreference = 'Stop'
$here = $PSScriptRoot
$repo = (Resolve-Path (Join-Path $here '..\..')).Path
$web = Join-Path $repo 'gui\web'
$dist = Join-Path $web 'dist'
$embedDist = Join-Path $here 'webui\dist'
$outDir = Join-Path $here 'build'
$exeName = if ($Variant) { "OpenDeezer-$Variant.exe" } else { 'OpenDeezer.exe' }
$exe = Join-Path $outDir $exeName
$resDir = Join-Path $here 'windows'
# A .syso file is linked into every build of its package, so it only exists in
# corelib while this script runs; the library build must not carry it.
$syso = Join-Path $repo 'corelib\zz_desktop_windows_amd64.syso'

function Invoke-Checked([string]$what, [scriptblock]$cmd) {
    & $cmd
    if ($LASTEXITCODE -ne 0) { throw "$what failed (exit code $LASTEXITCODE)" }
}

foreach ($tool in 'go', 'gcc', 'windres') {
    if (-not (Get-Command $tool -ErrorAction SilentlyContinue)) { throw "$tool not found on PATH" }
}

# The release number has one home: internal/version. The file properties of the
# executable follow it.
$versionFile = Join-Path $repo 'internal\version\version.go'
$versionMatch = Select-String -Path $versionFile -Pattern '^\s*const\s+Number\s*=\s*"(\d+)\.(\d+)\.(\d+)"' | Select-Object -First 1
if (-not $versionMatch) { throw "no release number (const Number = `"x.y.z`") in $versionFile" }
$versionParts = $versionMatch.Matches[0].Groups[1..3] | ForEach-Object { $_.Value }
$version = $versionParts -join '.'
$versionCommas = ($versionParts -join ',') + ',0'

# 1. Web bundle.
if (-not $SkipWeb) {
    if (-not (Get-Command pnpm -ErrorAction SilentlyContinue)) { throw 'pnpm not found on PATH (or pass -SkipWeb)' }
    # The embedded bundle must be the real app: a shell that still has
    # VITE_MOCK set would bake the demo in, VITE_API_BASE another engine.
    $viteVars = 'VITE_MOCK', 'VITE_API_BASE', 'VITE_API_PROXY', 'NODE_ENV', 'OPENDEEZER_WEB_BUILD'
    $savedVite = @{}
    foreach ($name in $viteVars) {
        $savedVite[$name] = [Environment]::GetEnvironmentVariable($name, 'Process')
        [Environment]::SetEnvironmentVariable($name, $null, 'Process')
    }
    # Settings > About names this build (vite.config.ts adds the commit).
    $webBuild = "Desktop $version"
    if ($Variant) { $webBuild += " ($Variant)" }
    [Environment]::SetEnvironmentVariable('OPENDEEZER_WEB_BUILD', $webBuild, 'Process')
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
$distIndex = Join-Path $dist 'index.html'
if (-not (Test-Path $distIndex)) {
    throw "web bundle missing: $distIndex. Run this script without -SkipWeb, or 'pnpm build' in gui/web."
}
if ($SkipWeb) {
    # A bundle older than its sources is not the app that was asked for.
    $built = (Get-Item $distIndex).LastWriteTimeUtc
    $sources = @(Get-ChildItem -Recurse -File (Join-Path $web 'src'), (Join-Path $web 'public'))
    $sources += Get-Item (Join-Path $web 'index.html'), (Join-Path $web 'package.json'), (Join-Path $web 'vite.config.ts')
    $newest = $sources | Sort-Object LastWriteTimeUtc -Descending | Select-Object -First 1
    if ($newest.LastWriteTimeUtc -gt $built) {
        throw "web bundle is stale: $($newest.FullName) is newer than $distIndex. Run this script without -SkipWeb."
    }
}

# 2. Copy the bundle next to the package that embeds it.
if (Test-Path $embedDist) { Remove-Item -Recurse -Force $embedDist }
Copy-Item -Recurse -Path $dist -Destination $embedDist

# 3. Resources (icon, manifest, version info) and the app itself.
New-Item -ItemType Directory -Force -Path $outDir | Out-Null
if (Test-Path $exe) { Remove-Item -Force $exe } # a failed build must not leave the old one behind
$tags = 'webapp,desktop,production'
if ($DevTools) { $tags += ',devtools' }
$ldflags = '-s -w -H windowsgui'
if ($Variant) {
    # Its own single-instance lock, and a title that cannot be mistaken for the real app.
    $ldflags += " -X main.desktopInstanceID=opendeezer-desktop-variant-$($Variant.ToLowerInvariant())"
    $ldflags += " -X 'main.desktopTitle=OpenDeezer ($Variant)'"
}
$savedArch = $env:GOARCH
$savedCgo = $env:CGO_ENABLED
$env:GOARCH = 'amd64'
$env:CGO_ENABLED = '1'
# windres hands its include directory and file names to the C preprocessor
# without quoting, so a checkout under a path with spaces breaks it. It runs
# inside the resource directory, on relative names only.
$resOut = 'resources.syso.tmp'
try {
    Push-Location $resDir
    try {
        Invoke-Checked 'windres' {
            windres -O coff --target=pe-x86-64 "-DOD_FILEVERSION=$versionCommas" "-DOD_VERSION=$version" `
                -i resources.rc -o $resOut
        }
        Move-Item -Force $resOut $syso
    }
    finally {
        Remove-Item -Force $resOut -ErrorAction SilentlyContinue
        Pop-Location
    }
    Push-Location $repo
    try {
        Invoke-Checked 'go build' {
            go build -tags $tags -trimpath -ldflags $ldflags -o $exe ./corelib
        }
    }
    finally { Pop-Location }
}
finally {
    Remove-Item -Force $syso -ErrorAction SilentlyContinue
    $env:GOARCH = $savedArch
    $env:CGO_ENABLED = $savedCgo
}

# MinGW's gcc links a default manifest of its own, and GNU ld reports
# ".rsrc merge failure: multiple non-default manifests" without failing. Make
# sure the one that was kept is ours (DPI awareness, common controls v6).
# Code page 28591 is Latin-1, one char per byte ([Text.Encoding]::Latin1 does
# not exist on Windows PowerShell 5.1).
$exeText = [Text.Encoding]::GetEncoding(28591).GetString([IO.File]::ReadAllBytes($exe))
if (-not $exeText.Contains('io.github.cycl0o0.opendeezer.desktop')) {
    throw "the app manifest is missing from $exe"
}

$mb = [math]::Round((Get-Item $exe).Length / 1MB, 1)
Write-Host "built $exe ($mb MB, version $version)"
