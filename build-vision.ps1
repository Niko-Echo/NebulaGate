param([ValidateSet('advanced','monitor-game','monitor-game-toast','gateway-memory','ui-round1','ui-plots','ui-grid-click','ui-disabled','ui-red','ui-drag','ui-monitor-large','ui-drag2','ui-drag3','ui-drag4','ui-drag-final','ui-page-redraw','ui-force-unload','ui-round2')][string]$Stage='advanced')
$ErrorActionPreference='Stop'
$root=$PSScriptRoot
$work=Join-Path $root ".build\$Stage"
$src=Join-Path $work 'src'
$env:GOPATH="$work\gopath"
$env:GOMODCACHE="$root\.build\astra3\mod"
$env:GOCACHE="$root\.native-go-cache"
$env:TEMP=$env:TMP=$env:GOTMPDIR="$root\.native-tmp"
$env:GOPROXY=([uri](Join-Path $env:GOMODCACHE 'cache\download')).AbsoluteUri
$env:GOENV=$env:GOTELEMETRY='off'
$env:GOTOOLCHAIN='local'
$env:CGO_ENABLED='0'
$env:CACHE_LIVE_DIAGNOSE=''
$env:PYTHONDONTWRITEBYTECODE='1'
Push-Location $root
try {
    New-Item -ItemType Directory -Force $src | Out-Null
    Copy-Item test_*bridge.py -Destination $src -Force
    Copy-Item *.go,nebula_windows_amd64.syso,go.mod,go.sum,wai-v17.json,vision-opencode.json,wd_worker.py,vision_assets.py,preview_cache.py,preview_bridge.py,test_advanced.py,test_vision.py,CACHE-INSTALL.md,share-overlay.ps1,cmd,internal -Destination $src -Recurse -Force
    $script=[IO.File]::ReadAllText("$root\build.ps1").Replace('(Split-Path $PSScriptRoot)',("'"+(Split-Path $root)+"'"))
    [IO.File]::WriteAllText("$src\build.ps1",$script)
    & "$src\build.ps1"
    Copy-Item vision-opencode.json "$src\dist"
    $verify=[IO.File]::ReadAllText("$root\.build\coexist\verify.py")
    $old='    assert p.read_bytes() == (base.parents[1] / ''bridge'' / p.name).read_bytes(), p.name'
    if (!$verify.Contains($old)) { throw 'Bridge verification anchor moved.' }
    $verify=$verify.Replace($old,@'
    assert p.read_bytes() in files['NebulaGate.exe'], p.name
    source = base.parents[1] / {'wincache.py': 'preview_cache.py'}.get(p.name, p.name)
    if source.is_file():
        assert p.read_bytes() == source.read_bytes(), p.name
'@)
    [IO.File]::WriteAllText("$work\verify.py",$verify)
    & python -I -B "$work\verify.py"
    if ($LASTEXITCODE) { throw 'Preview verification failed.' }
} finally { Pop-Location }
