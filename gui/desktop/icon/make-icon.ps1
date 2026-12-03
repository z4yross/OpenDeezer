# Regenerates appicon.png (1024 px) and icon.ico (16-256 px) from the web UI's
# logo, gui/web/public/logo.svg. Both outputs are checked in; run this only
# when the logo changes.
#
# The logo uses SVG filters and blend modes that ImageMagick's SVG renderers
# get wrong, so the SVG is rendered by headless Microsoft Edge and ImageMagick
# only scales the result.
#
# Needs: Microsoft Edge (part of Windows 11) and ImageMagick 7 (`magick`).

$ErrorActionPreference = 'Stop'
$here = $PSScriptRoot
$svgPath = Join-Path $here '..\..\web\public\logo.svg'
if (-not (Test-Path $svgPath)) { throw "logo not found: $svgPath" }

$edge = @(
    "${env:ProgramFiles(x86)}\Microsoft\Edge\Application\msedge.exe",
    "$env:ProgramFiles\Microsoft\Edge\Application\msedge.exe"
) | Where-Object { Test-Path $_ } | Select-Object -First 1
if (-not $edge) { throw 'Microsoft Edge not found' }
if (-not (Get-Command magick -ErrorAction SilentlyContinue)) { throw 'ImageMagick (magick) not found on PATH' }

$work = Join-Path ([IO.Path]::GetTempPath()) ("od-icon-" + [guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Path $work | Out-Null
try {
    $size = 1024
    $svg = (Get-Content -Raw $svgPath) -replace '<svg ', "<svg width=`"$size`" height=`"$size`" "
    $page = Join-Path $work 'logo.html'
    Set-Content -Path $page -Encoding utf8 -Value "<!doctype html><html><body style='margin:0;background:transparent'>$svg</body></html>"

    $shot = Join-Path $work 'logo.png'
    $edgeArgs = @(
        '--headless=new', '--disable-gpu', '--hide-scrollbars', '--force-device-scale-factor=1',
        '--default-background-color=00000000', "--user-data-dir=`"$work\profile`"",
        "--window-size=$size,$size", "--screenshot=`"$shot`"",
        "`"file:///$($page -replace '\\', '/')`""
    )
    Start-Process -FilePath $edge -ArgumentList $edgeArgs -Wait
    if (-not (Test-Path $shot)) { throw 'Edge did not write the screenshot' }

    $png = Join-Path $here 'appicon.png'
    $ico = Join-Path $here 'icon.ico'
    magick $shot -strip $png
    if ($LASTEXITCODE -ne 0) { throw 'magick failed (png)' }
    magick $shot -strip -define icon:auto-resize=256,128,64,48,32,24,16 $ico
    if ($LASTEXITCODE -ne 0) { throw 'magick failed (ico)' }
    Write-Host "wrote $png and $ico"
}
finally {
    Remove-Item -Recurse -Force $work -ErrorAction SilentlyContinue
}
