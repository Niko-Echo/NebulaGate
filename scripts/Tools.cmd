@echo off
setlocal
set "GOROOT=%~dp0tools\go"
set "GOTOOLCHAIN=local"
set "GOENV=off"
set "PATH=%~dp0python;%~dp0tools\pwsh;%GOROOT%\bin;%PATH%"
set "POWERSHELL_TELEMETRY_OPTOUT=1"
set "POWERSHELL_UPDATECHECK=Off"
cd /d "%USERPROFILE%"
"%~dp0tools\pwsh\pwsh.exe" -NoLogo -NoProfile %*
