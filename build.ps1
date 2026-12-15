param(
    [switch]$BridgeOnly,
    [switch]$LauncherOnly,
    [string]$CacheSigningThumbprint,
    [string]$CacheTimestampServer
)

$ErrorActionPreference = 'Stop'
$go = Join-Path (Split-Path $PSScriptRoot) 'toolchain\go\bin\go.exe'
if (!(Test-Path -LiteralPath $go)) { $go = (Get-Command go.exe -ErrorAction Stop).Source }
$original = Join-Path $PSScriptRoot 'runtime-src'
$assets = Join-Path $PSScriptRoot 'bridge'
$out = Join-Path $PSScriptRoot 'dist'
New-Item -ItemType Directory -Force $assets,$out | Out-Null
foreach ($name in @('launcher.py','game_watch.py','winjob.py','winprocess.py','winresources.py')) {
    Copy-Item -LiteralPath (Join-Path $original $name) -Destination (Join-Path $assets $name)
}
$utf8 = New-Object System.Text.UTF8Encoding($false)
$launcher = Join-Path $assets 'launcher.py'
$text = [IO.File]::ReadAllText($launcher)
$text = $text.Replace('from game_watch import GameWatch, exe_path', "sys.path.insert(0, str(Path(__file__).resolve().parent))`nfrom game_watch import GameWatch, exe_path")
$line = '    command = [exe, "serve", "--config", str(run / "config.json")]'
if (!$text.Contains($line)) { throw 'Basalt launcher bridge patch anchor moved.' }
$text = $text.Replace($line, $line + "`n" + @'
    preview_python = os.getenv("NATIVE_PREVIEW_BASALT_PYTHON")
    if preview_python:
        command += ["--python", preview_python]
'@)
$line = 'AUTO_CACHE_PROMPTS = True'
if (!$text.Contains($line)) { throw 'Automatic cache cleanup bridge patch anchor moved.' }
$text = $text.Replace($line, 'AUTO_CACHE_PROMPTS = False')
foreach ($call in @(
    'cleanup(STATE, allow_elevation=True)',
    'cleanup(STATE, allow_elevation=not restoring and (AUTO_CACHE_PROMPTS or cache_consent))'
)) {
    if (!$text.Contains($call)) { throw 'Cache cleanup bridge patch anchor moved.' }
    $text = $text.Replace($call, 'cleanup()')
}
$guardPattern = '(?ms)^@contextmanager\r?\ndef model_cache_guard\(\):\r?\n.*?(?=^def model_list\()'
if ([regex]::Matches($text, $guardPattern).Count -ne 1) { throw 'Model cache guard bridge patch anchor moved.' }
$text = [regex]::Replace($text, $guardPattern, @'
@contextmanager
def model_cache_guard():
    from wincache import model_guard

    with model_guard() as locked:
        if not locked:
            raise LauncherError("Windows memory cleanup or another model is active; retry start.")
        yield


'@ + "`n")
$line = '                            record(run, "ready", port=port, **details)'
if (!$text.Contains($line)) { throw 'Ready snapshot bridge patch anchor moved.' }
$text = $text.Replace($line, @'
                            if worker.poll() is not None:
                                raise LauncherError("HTTP server exited during readiness checks.")
                            native = preset.get("_native_launch")
                            if native is not None:
                                from preview_bridge import remember_ready
                                remember_ready(run, native, config)
                            record(run, "ready", port=port, **details)
'@)
$line = '        config = restored_config if restored_config is not None else basalt_config(Path(preset["source"]))'
if (!$text.Contains($line)) { throw 'Basalt snapshot bridge patch anchor moved.' }
$text = $text.Replace($line, @'
        config = restored_config
        if config is None:
            config = preset.get("_native_basalt_config")
        if config is None:
            config = basalt_config(Path(preset["source"]))
'@)
$line = '        config = preset'
if (!$text.Contains($line + "`r`n") -and !$text.Contains($line + "`n")) { throw 'Strata snapshot bridge patch anchor moved.' }
$text = [regex]::Replace($text, '(?m)^        config = preset(?=\r?$)', '        config = {key: value for key, value in preset.items() if key != "_native_launch"}')
$text = $text.Replace('        done = read_json(STATE / "cache-after-done.json")', @'
        receipt = STATE / "cache-after-done.json"
        done = read_json(receipt)
        age = time.time() - receipt.stat().st_mtime
        receipt.unlink()
'@).Replace('and done.get("outcome") in ("completed", "partial")','and 0 <= age < 90 and done.get("outcome") == "completed"')
$line = '            automatic_cache_cleanup(run, restoring=restoring, cache_consent=cache_consent)'
if (!$text.Contains($line)) { throw 'Vision cleanup anchor moved.' }
$text = $text.Replace($line, @'
            if (run / "stop").exists():
                record(run, "stopped", forced=False)
                return 0
            if config.get("vision"):
                from preview_bridge import vision_cleanup
                vision_cleanup(run, config)
            else:
                automatic_cache_cleanup(run, restoring=restoring, cache_consent=cache_consent)
'@)
$line = '                check_models(bound_port, config["model_name"], key)'
if (!$text.Contains($line)) { throw 'Vision readiness anchor moved.' }
$text = $text.Replace($line, $line + "`n" + @'
                if config.get("vision"):
                    from preview_bridge import verify_vision
                    verify_vision(model_list(bound_port, key), config["model_name"])
'@)
$text = $text.Replace('details = {"model": config["model_name"]}', 'details = {"model": config["model_name"], "vision": bool(config.get("vision"))}')
$line = '        from serve import server'
if (!$text.Contains($line)) { throw 'Control metrics bridge patch anchor moved.' }
$text = $text.Replace($line, $line + "`n" + @'
        from preview_bridge import install_effective_metrics
        install_effective_metrics(server)
'@)
$text = $text.Replace('SCRIPT = Path(__file__).resolve()', "sys.modules.setdefault('launcher', sys.modules[__name__])`nSCRIPT = Path(__file__).resolve()")
$hooks = @{
    '                assigned = True' = @'
                assigned = True
                if (run / "stop").exists():
                    return False
'@
    '    run = STATE / secrets.token_hex(16)' = @'
    from preview_bridge import allocate_run
    run = allocate_run(preset)
'@
    '                record(run, "starting")' = @'
                from preview_bridge import claim_run
                claim_run(run)
                record(run, "starting")
'@
    '        with Job() as job:' = @'
        from preview_bridge import emergency_watch
        with Job() as job, emergency_watch(run, job):
'@
    '                forced = run_server(run, server_root, config, key, timeout, backend, restored_config)' = @'
                try:
                    forced = run_server(run, server_root, config, key, timeout, backend, restored_config)
                except (LauncherError, OSError):
                    if not (run / "force-accepted").exists():
                        raise
                    forced = True
'@
}
foreach ($line in $hooks.Keys) {
    if ([regex]::Matches($text, [regex]::Escape($line)).Count -ne 1) { throw "Model ownership anchor moved: $line" }
    $text = $text.Replace($line, $hooks[$line])
}
[IO.File]::WriteAllText($launcher, $text, $utf8)

Copy-Item -LiteralPath (Join-Path $PSScriptRoot 'preview_cache.py') -Destination (Join-Path $assets 'wincache.py')
Copy-Item -LiteralPath (Join-Path $PSScriptRoot 'preview_bridge.py') -Destination $assets
foreach ($name in @('vision_assets.py','wd_worker.py')) {
    Copy-Item -LiteralPath (Join-Path $PSScriptRoot $name) -Destination $assets
}
if ($BridgeOnly) { return }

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
if (!(Test-Path -LiteralPath (Join-Path $PSScriptRoot 'nebula_windows_amd64.syso'))) {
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
$installGuide = Join-Path $PSScriptRoot 'CACHE-INSTALL.md'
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
    & $go build -trimpath -buildvcs=false -ldflags $flags -o $launcherExe .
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
    . (Join-Path $PSScriptRoot 'share-overlay.ps1')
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
