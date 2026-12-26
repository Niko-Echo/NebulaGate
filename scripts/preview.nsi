Unicode true
!include "LogicLib.nsh"
!include "x64.nsh"
!include "WinVer.nsh"
Name "NebulaGate ${EDITION} 0.1.0-preview.2"
RequestExecutionLevel user
SetCompressor zlib
!define KEY "Software\Microsoft\Windows\CurrentVersion\Uninstall\NebulaGatePreview"
!ifdef SANDBOX
OutFile "..\dist\test-${EDITION}.exe"
!define BASE "${SANDBOX}"
!define MENU "${SANDBOX}\Menu"
!else
OutFile "..\dist\NebulaGate-${EDITION}-Setup-x64.exe"
!define BASE "$LOCALAPPDATA\Programs\NebulaGate"
!define MENU "$SMPROGRAMS\NebulaGate"
!endif
Page instfiles
UninstPage instfiles
LoadLanguageFile "${NSISDIR}\Contrib\Language files\SimpChinese.nlf"

!macro check
  ${IfNot} ${IsNativeAMD64}
  ${OrIfNot} ${AtLeastWin10}
    MessageBox MB_OK "需要 Windows 10 x64 或更新版本。" /SD IDOK
    Abort
  ${EndIf}
  StrCpy $INSTDIR "${BASE}"
  SetShellVarContext current
  System::Call 'kernel32::CreateMutexW(p0,i0,w "Local\NebulaGatePreviewSetup")p.r0 ?e'
  Pop $1
  ${If} $0 == 0
  ${OrIf} $1 != 0
    Abort
  ${EndIf}
!macroend

!macro checkIdle file
  IfFileExists "$INSTDIR\app\${file}" 0 +5
  System::Call 'kernel32::CreateFileW(w "$INSTDIR\app\${file}",i 0x80000000,i 0,p0,i 3,i 0,p0)p.r4'
  IntCmp $4 -1 busy
  System::Call 'kernel32::CloseHandle(p r4)'
  Nop
!macroend

!macro idle
  !insertmacro checkIdle "NebulaGate.exe"
  !insertmacro checkIdle "preview-share.exe"
  !insertmacro checkIdle "python\python.exe"
  !insertmacro checkIdle "tools\pwsh\pwsh.exe"
  !insertmacro checkIdle "tools\go\bin\go.exe"
  Goto ready
busy:
  MessageBox MB_OK "请先退出 NebulaGate、共享助手和 Python 工作进程。" /SD IDOK
  SetErrorLevel 1
  Abort
ready:
!macroend

Function .onInit
  !insertmacro check
  MessageBox MB_OKCANCEL "安装或修复 NebulaGate ${EDITION} 到 $INSTDIR。请先退出程序、共享助手和工具终端。保留用户数据。" /SD IDOK IDOK +2
  Abort
FunctionEnd

Function un.onInit
  !insertmacro check
  MessageBox MB_OKCANCEL "卸载 NebulaGate？模型、设置和共享数据将保留。" /SD IDOK IDOK +2
  Abort
FunctionEnd

Section
  !insertmacro idle
  IfFileExists "$INSTDIR\stage" fail
  IfFileExists "$INSTDIR\previous" fail
  IfFileExists "$INSTDIR\app" 0 stage
  ReadINIStr $2 "$INSTDIR\app\release.ini" "NebulaGate" "version"
  ReadINIStr $4 "$INSTDIR\app\release.ini" "NebulaGate" "build"
  ${If} $2 == "0.1.0-preview.1"
    StrCmp $4 "" +2
    StrCmp $4 "40" 0 fail
  ${Else}
    StrCmp $2 "0.1.0-preview.2" 0 fail
    StrCmp $4 "41" 0 fail
  ${EndIf}
  !if "${EDITION}" == "Lite"
    IfFileExists "$INSTDIR\app\python\python.exe" fail
    IfFileExists "$INSTDIR\app\tools" fail
  !endif
stage:
  ClearErrors
  SetOutPath "$INSTDIR\stage"
  File /r "..\dist\${EDITION}\*"
  SetOutPath "$INSTDIR\stage"
  WriteINIStr "$OUTDIR\release.ini" "NebulaGate" "edition" "${EDITION}"
  WriteINIStr "$OUTDIR\release.ini" "NebulaGate" "build" "41"
  WriteINIStr "$OUTDIR\release.ini" "NebulaGate" "version" "0.1.0-preview.2"
  WriteUninstaller "$OUTDIR\Uninstall.exe"
  SetOutPath "$INSTDIR"
  IfErrors fail
  IfFileExists "$INSTDIR\app" 0 switch
  Rename "$INSTDIR\app" "$INSTDIR\previous"
  IfErrors fail
switch:
  Rename "$INSTDIR\stage" "$INSTDIR\app"
  IfErrors rollback
  CreateDirectory "${MENU}"
  CreateShortcut "${MENU}\NebulaGate.lnk" "$INSTDIR\app\NebulaGate.exe"
  CreateShortcut "${MENU}\卸载.lnk" "$INSTDIR\app\Uninstall.exe"
  !if "${EDITION}" == "Full"
    CreateShortcut "${MENU}\NebulaGate Tools.lnk" "$INSTDIR\app\Tools.cmd"
  !endif
  !ifndef SANDBOX
    WriteRegStr HKCU "${KEY}" "DisplayName" "NebulaGate ${EDITION} Preview"
    WriteRegStr HKCU "${KEY}" "DisplayVersion" "0.1.0-preview.2"
    WriteRegStr HKCU "${KEY}" "UninstallString" '"$INSTDIR\app\Uninstall.exe"'
  !endif
  IfErrors undo
  StrCpy $3 "$INSTDIR\previous"
  !include "..\dist\remove-${EDITION}.nsh"
  MessageBox MB_OK "安装完成。请从开始菜单启动 NebulaGate。" /SD IDOK
  Goto done
undo:
  Rename "$INSTDIR\app" "$INSTDIR\stage"
rollback:
  Rename "$INSTDIR\previous" "$INSTDIR\app"
fail:
  MessageBox MB_OK "安装未完成。请退出程序，检查版本和 stage、previous 目录。请勿覆盖未知版本。" /SD IDOK
  SetErrorLevel 1
  Abort
done:
SectionEnd

Section "Uninstall"
  !insertmacro idle
  StrCpy $3 "$INSTDIR\app"
  ReadINIStr $2 "$3\release.ini" "NebulaGate" "version"
  StrCmp $2 "0.1.0-preview.2" 0 blocked
  ReadINIStr $2 "$3\release.ini" "NebulaGate" "edition"
  StrCmp $2 "${EDITION}" 0 blocked
  ReadINIStr $2 "$3\release.ini" "NebulaGate" "build"
  StrCmp $2 "41" 0 blocked
  SetOutPath "$TEMP"
  ClearErrors
  Delete "$3\NebulaGate.exe"
  IfErrors blocked
  !include "..\dist\remove-${EDITION}.nsh"
  !if "${EDITION}" == "Full"
    Delete "${MENU}\NebulaGate Tools.lnk"
  !endif
  Delete "${MENU}\NebulaGate.lnk"
  Delete "${MENU}\卸载.lnk"
  RMDir "${MENU}"
  !ifndef SANDBOX
    DeleteRegKey HKCU "${KEY}"
  !endif
  RMDir "$INSTDIR"
  Goto end
blocked:
  SetErrorLevel 1
  Abort
end:
SectionEnd
