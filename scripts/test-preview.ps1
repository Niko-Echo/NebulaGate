# Run only the SANDBOX build. No HKCU writes or real Start Menu shortcuts.
param([string]$PreviousPayload)
$ErrorActionPreference = 'Stop'
$root = Split-Path $PSScriptRoot
$env:TEMP = $env:TMP = Join-Path $root '.native-tmp'
$base = Join-Path $env:TEMP 'test-editions41'
$app = Join-Path $base 'app'
if (Test-Path $base) { throw 'Use a fresh fixture directory' }
function Install-Test([string]$edition, [int]$expected) {
    $p = Start-Process "$root\dist\test-$edition.exe" -ArgumentList '/S' -Wait -PassThru
    if ($p.ExitCode -ne $expected) { throw "Unexpected setup status: $($p.ExitCode)" }
}
function Remove-Test {
    $p = Start-Process "$app\Uninstall.exe" -ArgumentList '/S' -Wait -PassThru
    if ($p.ExitCode -or (Test-Path $app) -or (Test-Path "$base\Menu") -or
        [IO.File]::ReadAllText("$base\keep.txt") -ne 'sentinel') { throw 'Uninstall failed' }
}
function Test-Upgrade([string]$edition) {
    if (!$PreviousPayload) { return }
    $source = Join-Path $PreviousPayload $edition
    if (!(Test-Path "$source\NebulaGate.exe") -or (Test-Path $app)) { throw 'Invalid previous fixture' }
    Copy-Item -LiteralPath $source -Destination $app -Recurse
    [IO.File]::WriteAllText("$app\release.ini", "[NebulaGate]`r`nedition=$edition`r`nversion=0.1.0-preview.1`r`n")
    Install-Test $edition 0
    if ((Test-Path "$base\previous") -or ![IO.File]::ReadAllText("$app\release.ini").Contains('build=41')) {
        throw 'Previous release payload upgrade failed'
    }
    foreach ($file in 'NebulaGate.exe','preview-share.exe') {
        $sha = [Security.Cryptography.SHA256]::Create()
        try {
            $before = [BitConverter]::ToString($sha.ComputeHash([IO.File]::ReadAllBytes("$root\dist\$edition\$file")))
            $after = [BitConverter]::ToString($sha.ComputeHash([IO.File]::ReadAllBytes("$app\$file")))
            if ($before -ne $after) { throw 'Upgrade binary mismatch' }
        } finally { $sha.Dispose() }
    }
    Remove-Test
    Write-Output "$edition preview.1 payload upgrade passed."
}
Install-Test Lite 0
if ((Test-Path "$app\python") -or (Test-Path "$app\tools")) { throw 'Non-Lite payload' }
if (!(Test-Path "$base\Menu\NebulaGate.lnk")) { throw 'Missing shortcut' }
$python = (Get-Command python.exe).Source
& $python -B "$root\scripts\preview-smoke.py" $app Lite
if ($LASTEXITCODE) { throw 'Lite startup failed' }
$lock = [IO.File]::Open("$app\NebulaGate.exe", 'Open', 'Read', 'None')
try { Install-Test Lite 1 } finally { $lock.Dispose() }
$ini = "$app\release.ini"
$orig = [IO.File]::ReadAllText($ini)
[IO.File]::WriteAllText($ini, $orig.Replace('0.1.0','9.9.9'))
Install-Test Lite 1
if (!$orig.Contains('build=41')) { throw 'Missing build stamp' }
[IO.File]::WriteAllText($ini, $orig.Replace('build=41','build=42'))
Install-Test Lite 1
[IO.File]::WriteAllText($ini, $orig)
[IO.File]::WriteAllText("$base\keep.txt", 'sentinel')
Install-Test Lite 0
# Early preview.1 installations have no build stamp.
[IO.File]::WriteAllText($ini, $orig.Replace('preview.2','preview.1').Replace('build=41',''))
Install-Test Lite 0
if ([IO.File]::ReadAllText($ini) -ne $orig) { throw 'Lite upgrade failed' }
Remove-Test
Install-Test Lite 0
Install-Test Full 0
Install-Test Lite 1
$full = [IO.File]::ReadAllText($ini)
[IO.File]::WriteAllText($ini, $full.Replace('preview.2','preview.1').Replace('build=41','build=40'))
Install-Test Full 0
if ([IO.File]::ReadAllText($ini) -ne $full) { throw 'Full upgrade failed' }
Install-Test Full 0
if (Test-Path "$base\previous") { throw 'Incomplete repair' }
& $python -B "$root\scripts\preview-smoke.py" $app Full
if ($LASTEXITCODE) { throw 'Full startup failed' }
Remove-Test
Install-Test Full 0
Remove-Test
Test-Upgrade Lite
Test-Upgrade Full
Write-Output 'Lite and Full passed: install, UI, busy lock, downgrade, repair, transition and uninstall.'
