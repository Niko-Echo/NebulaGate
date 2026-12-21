# Run only the SANDBOX build. No HKCU writes or real Start Menu shortcuts.
$ErrorActionPreference = 'Stop'
$root = Split-Path $PSScriptRoot
$env:TEMP = $env:TMP = Join-Path $root '.native-tmp'
$base = Join-Path $env:TEMP 'fixture'
$app = Join-Path $base 'app'
if (Test-Path $base) { throw 'Use a fresh fixture directory' }
function Install-Test([int]$expected) {
    $p = Start-Process "$root\dist\test-setup.exe" -ArgumentList '/S' -Wait -PassThru
    if ($p.ExitCode -ne $expected) { throw "Unexpected setup status: $($p.ExitCode)" }
}
Install-Test 0
foreach ($file in Get-ChildItem "$root\dist\payload" -File -Recurse) {
    $rel = [IO.Path]::GetRelativePath("$root\dist\payload", $file.FullName)
    if ((Get-FileHash $file.FullName).Hash -ne (Get-FileHash "$app\$rel").Hash) { throw $rel }
}
if (!(Test-Path "$base\Menu\NebulaGate.lnk")) { throw 'Missing shortcut' }
& "$app\python\python.exe" -E -s -X utf8 -B "$root\cmd\nebulagate\bridge\launcher.py" --help | Out-Null
if ($LASTEXITCODE) { throw 'Embedded Python failed' }
$lock = [IO.File]::Open("$app\NebulaGate.exe", 'Open', 'Read', 'None')
try { Install-Test 1 } finally { $lock.Dispose() }
$ini = "$app\release.ini"
$orig = [IO.File]::ReadAllText($ini)
[IO.File]::WriteAllText($ini, $orig.Replace('0.1.0','9.9.9'))
Install-Test 1
[IO.File]::WriteAllText($ini, $orig)
[IO.File]::WriteAllText("$base\keep.txt", 'sentinel')
Install-Test 0
if (Test-Path "$base\previous") { throw 'Incomplete repair' }
$p = Start-Process "$app\Uninstall.exe" -ArgumentList '/S' -Wait -PassThru
if ($p.ExitCode -or (Test-Path $app) -or (Test-Path "$base\Menu") -or
    [IO.File]::ReadAllText("$base\keep.txt") -ne 'sentinel') { throw 'Uninstall failed' }
Write-Output 'Install, payload, Python, busy lock, downgrade, repair and uninstall passed.'
