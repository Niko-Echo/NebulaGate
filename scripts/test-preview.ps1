# Run only the SANDBOX build. No HKCU writes or real Start Menu shortcuts.
$ErrorActionPreference = 'Stop'
$root = Split-Path $PSScriptRoot
$env:TEMP = $env:TMP = Join-Path $root '.native-tmp'
$base = Join-Path $env:TEMP 'test-editions'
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
[IO.File]::WriteAllText($ini, $orig)
[IO.File]::WriteAllText("$base\keep.txt", 'sentinel')
Install-Test Lite 0
Remove-Test
Install-Test Lite 0
Install-Test Full 0
Install-Test Lite 1
Install-Test Full 0
if (Test-Path "$base\previous") { throw 'Incomplete repair' }
& $python -B "$root\scripts\preview-smoke.py" $app Full
if ($LASTEXITCODE) { throw 'Full startup failed' }
Remove-Test
Install-Test Full 0
Remove-Test
Write-Output 'Lite and Full passed: install, UI, busy lock, downgrade, repair, transition and uninstall.'
