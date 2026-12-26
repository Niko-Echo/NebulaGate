param(
    [switch]$BridgeOnly,
    [switch]$LauncherOnly,
    [string]$CacheSigningThumbprint,
    [string]$CacheTimestampServer
)

$ErrorActionPreference = 'Stop'
$original = Join-Path $PSScriptRoot 'runtime-src'
$assets = Join-Path $PSScriptRoot 'cmd\nebulagate\bridge'
New-Item -ItemType Directory -Force $assets | Out-Null
$utf8 = New-Object System.Text.UTF8Encoding($false)
$sources = @('launcher.py','game_watch.py','winjob.py','winprocess.py','winresources.py',
             'preview_cache.py','preview_bridge.py','vision_assets.py','wd_worker.py')
foreach ($file in Get-ChildItem -Force -LiteralPath $assets -Filter '*.py') {
    if ($file.Name -notin ($sources -replace '^preview_cache\.py$', 'wincache.py')) {
        throw "Unexpected embedded bridge file: $($file.Name)"
    }
}
$payloads = @{}
foreach ($name in $sources) {
    $dest = if ($name -eq 'preview_cache.py') { 'wincache.py' } else { $name }
    $payloads[$dest] = [IO.File]::ReadAllText((Join-Path $original $name)).Replace("`r`n","`n")
}
foreach ($marker in @('desktop_wake_enabled()', 'cache-cleaning', 'idle-grace-v1')) {
    if (!$payloads['launcher.py'].Contains($marker)) { throw "Missing supervisor feature: $marker" }
}
if (!$payloads['preview_bridge.py'].Contains('launcher.measured_cleanup(run)')) { throw 'Missing measured vision cleanup' }
foreach ($dest in $payloads.Keys) {
    $path = Join-Path $assets $dest
    if (!(Test-Path -LiteralPath $path) -or [IO.File]::ReadAllText($path) -cne $payloads[$dest]) {
        [IO.File]::WriteAllText($path, $payloads[$dest], $utf8)
    }
}
if ($BridgeOnly) { return }

$go = Join-Path (Split-Path $PSScriptRoot) 'toolchain\go\bin\go.exe'
if (!(Test-Path -LiteralPath $go)) { $go = (Get-Command go.exe -ErrorAction Stop).Source }
$out = Join-Path $PSScriptRoot 'dist'
New-Item -ItemType Directory -Force $out | Out-Null
$env:GOOS = 'windows'
$env:GOARCH = 'amd64'
$env:CGO_ENABLED = '0'
$goCache = Join-Path $PSScriptRoot '.native-go-cache'
$goModules = Join-Path $PSScriptRoot '.native-mod-cache'
$buildTemp = Join-Path $PSScriptRoot '.native-tmp'
New-Item -ItemType Directory -Force $goCache,$goModules,$buildTemp | Out-Null
$env:GOCACHE = $goCache
$env:GOMODCACHE = $goModules
$env:TEMP = $env:TMP = $env:GOTMPDIR = $buildTemp
$env:GOENV = $env:GOTELEMETRY = 'off'
if (!$env:GOPROXY) {
    $offlineProxy = Join-Path $PSScriptRoot '.build\astra3\mod\cache\download'
    $env:GOPROXY = if (Test-Path -LiteralPath $offlineProxy) { ([uri]$offlineProxy).AbsoluteUri } else { 'off' }
}
$env:GOTOOLCHAIN = 'local'
if (!(Test-Path -LiteralPath (Join-Path $PSScriptRoot 'cmd\nebulagate\nebula_windows_amd64.syso'))) {
    throw 'Missing NebulaGate resources. Run: python -B assets/generate_brand.py'
}
if ($CacheSigningThumbprint -and $CacheSigningThumbprint -notmatch '^[a-fA-F0-9]{40}$') {
    throw 'Supply the code-signing certificate thumbprint from CurrentUser\My.'
}
function Sign-CacheReleaseFile([string]$path) {
    if (!$CacheSigningThumbprint) { return }
    $signtool = (Get-Command signtool.exe -CommandType Application).Source
    $options = @('sign', '/sha1', $CacheSigningThumbprint, '/fd', 'SHA256')
    if ($CacheTimestampServer) { $options += @('/tr', $CacheTimestampServer, '/td', 'SHA256') }
    & $signtool @options $path
    if ($LASTEXITCODE) { throw "Cache release signing failed: $path" }
    & $signtool verify /pa $path
    if ($LASTEXITCODE) { throw "Cache release signature verification failed: $path" }
}
function Get-CacheSHA256([string]$path) {
    $sha256 = [Security.Cryptography.SHA256]::Create()
    try {
        $hash = $sha256.ComputeHash([IO.File]::ReadAllBytes($path))
        return [BitConverter]::ToString($hash).Replace('-', '').ToLowerInvariant()
    } finally { $sha256.Dispose() }
}
$launcherExe = Join-Path $out 'NebulaGate.exe'
$stage = Join-Path $out 'CacheStage.exe'
$installGuide = Join-Path $PSScriptRoot 'docs\CACHE-INSTALL.md'
Push-Location $PSScriptRoot
try {
    $manual = Join-Path $out 'CacheManual.exe'
    & $go build -trimpath -buildvcs=false -ldflags '-s -w -H windowsgui' -o $manual ./cmd/cache-manual
    if ($LASTEXITCODE) { throw 'One-time cache helper build failed.' }
    Sign-CacheReleaseFile $manual
    $helper = Join-Path $out 'CacheCleanup.exe'
    & $go build -trimpath -buildvcs=false -ldflags '-s -w -H windowsgui' -o $helper ./cmd/cache-cleanup
    if ($LASTEXITCODE) { throw 'Cache helper build failed.' }
    Sign-CacheReleaseFile $helper
    $embeddedHelper = Join-Path $PSScriptRoot 'cmd\cache-deploy\CacheCleanup.exe'
    if (Test-Path -LiteralPath $embeddedHelper) { throw 'Temporary embedded helper path already exists.' }
    Copy-Item -LiteralPath $helper -Destination $embeddedHelper
    try {
        $deployer = Join-Path $out 'CacheDeployV2.exe'
        & $go build -tags cache_payload -trimpath -buildvcs=false -ldflags '-s -w -H windowsgui' -o $deployer ./cmd/cache-deploy
        if ($LASTEXITCODE) { throw 'Cache administrator deployment build failed.' }
    } finally { Remove-Item -LiteralPath $embeddedHelper }
    Sign-CacheReleaseFile $deployer

    $provision = Join-Path $out 'CacheProvisionV1.exe'
    $provisionPayload = Join-Path $PSScriptRoot 'cmd\cache-provision\CacheDeployV2.exe'
    if (Test-Path -LiteralPath $provisionPayload) { throw 'Temporary embedded provision payload already exists.' }
    Copy-Item -LiteralPath $deployer -Destination $provisionPayload
    try {
        & $go build -tags cache_provision_payload -trimpath -buildvcs=false -ldflags '-s -w -H windowsgui' -o $provision ./cmd/cache-provision
        if ($LASTEXITCODE) { throw 'Cache provisioning entry build failed.' }
    } finally { Remove-Item -LiteralPath $provisionPayload }
    Sign-CacheReleaseFile $provision

    $stageSources = @($deployer, $manual, $provision)
    $stageDir = Join-Path $PSScriptRoot 'cmd\cache-stage'
    $stagePayloads = @($stageSources | ForEach-Object { Join-Path $stageDir (Split-Path $_ -Leaf) })
    foreach ($path in $stagePayloads) {
        if (Test-Path -LiteralPath $path) { throw "Temporary embedded administrator component already exists: $path" }
    }
    try {
        for ($i = 0; $i -lt $stageSources.Count; $i++) {
            Copy-Item -LiteralPath $stageSources[$i] -Destination $stagePayloads[$i]
        }
        & $go build -tags cache_stage_payload -trimpath -buildvcs=false -ldflags '-s -w -H windowsgui' -o $stage ./cmd/cache-stage
        if ($LASTEXITCODE) { throw 'Cache staging installer build failed.' }
    } finally {
        foreach ($path in $stagePayloads) {
            if (Test-Path -LiteralPath $path) { Remove-Item -LiteralPath $path }
        }
    }
    Sign-CacheReleaseFile $stage

    $provisionHash = Get-CacheSHA256 $provision
    $deployerHash = Get-CacheSHA256 $deployer
    $flags = "-s -w -H windowsgui -X native-launcher/internal/cacheauth.provisionerSHA256=$provisionHash -X native-launcher/internal/cacheauth.provisionedSHA256=$deployerHash"
    $flags += " -X native-launcher/internal/cacheauth.standbyHelperSHA256=$(Get-CacheSHA256 $helper)"
    & $go build -trimpath -buildvcs=false -ldflags $flags -o $launcherExe ./cmd/nebulagate
    if ($LASTEXITCODE) { throw 'NebulaGate build failed.' }
    Sign-CacheReleaseFile $launcherExe
    Compress-Archive -LiteralPath $stage,$installGuide -DestinationPath (Join-Path $out 'CacheComponent-Release.zip') -Force
} finally { Pop-Location }

function Pack-InstalledRelease([string[]]$files) {
    Compress-Archive -LiteralPath $files -DestinationPath (Join-Path $out 'NebulaGate-Installed.zip') -Force
}
if ($LauncherOnly) {
    Pack-InstalledRelease @($launcherExe,$stage,$installGuide)
    return
}

# Compile the existing helper with a preview-only private identity. Nothing
# under the original launcher or its existing share state is edited.
$share = Join-Path $original 'share'
$state = Join-Path $share 'state_windows.go'
$overlayDir = Join-Path $buildTemp ('share-overlay-' + [guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory $overlayDir | Out-Null
try {
    $replacement = Join-Path $overlayDir 'state_windows.go'
    $stateText = [IO.File]::ReadAllText($state)
    if (!$stateText.Contains('"LauncherShare"')) { throw 'Share identity patch anchor moved.' }
    [IO.File]::WriteAllText($replacement, $stateText.Replace('LauncherShare','NativeLauncherPreviewShare'), $utf8)
    $overlay = Join-Path $overlayDir 'overlay.json'
    $replace = @{}
    $replace[$state] = $replacement
    . (Join-Path $PSScriptRoot 'scripts\share-overlay.ps1')
    [IO.File]::WriteAllText($overlay, (@{Replace=$replace} | ConvertTo-Json -Depth 3), $utf8)
    Push-Location $share
    try {
        $shareExe = Join-Path $out 'preview-share.exe'
        & $go build -overlay $overlay -trimpath -buildvcs=false -ldflags '-s -w' -o $shareExe .
        if ($LASTEXITCODE) { throw 'Preview tsnet helper build failed (requires cached Go modules).' }
    } finally { Pop-Location }
} finally {
    Remove-Item -LiteralPath $overlayDir -Recurse
}
Sign-CacheReleaseFile $shareExe
Pack-InstalledRelease @($launcherExe,$stage,$installGuide,$shareExe)
