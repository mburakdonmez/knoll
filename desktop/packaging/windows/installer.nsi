; Knoll installer for Windows. Per-user install; one UAC prompt sets up the Knoll root helper.
; makensis /DVERSION=1.2.3-rc.1 /DVERSION_NUM=1.2.3.0 /DSRCDIR=<dir with knoll-desktop.exe, knoll.exe,
;   icon.ico, LICENSE, NOTICE, THIRD_PARTY_LICENSES, MicrosoftEdgeWebview2Setup.exe> /DOUTFILE=<path> installer.nsi
; The updater runs: setup.exe /S /RELAUNCH /D=<install folder>. It waits for the app to quit, then starts it again.

Unicode true
!include "MUI2.nsh"
!include "LogicLib.nsh"
!include "x64.nsh"
!include "FileFunc.nsh"

Var Relaunch

!ifndef VERSION
  !error "pass /DVERSION=x.y.z"
!endif
!ifndef VERSION_NUM
  !error "pass /DVERSION_NUM=x.y.z.w (numbers only)"
!endif
!ifndef SRCDIR
  !error "pass /DSRCDIR=<staging dir>"
!endif
!ifndef OUTFILE
  !define OUTFILE "Knoll-${VERSION}-windows-amd64-setup.exe"
!endif

!define APPNAME "Knoll"
!define APPID "com.mburakdonmez.knoll"
!define UNINSTKEY "Software\Microsoft\Windows\CurrentVersion\Uninstall\${APPID}"
!define WEBVIEW2_GUID "{F3017226-FE2A-4295-8BDF-00C3A9A7E4C5}"

Name "${APPNAME}"
OutFile "${OUTFILE}"
InstallDir "$LOCALAPPDATA\Programs\${APPNAME}"
InstallDirRegKey HKCU "Software\${APPID}" "InstallDir"
RequestExecutionLevel user
SetCompressor /SOLID lzma
ManifestDPIAware true

VIProductVersion "${VERSION_NUM}"
VIAddVersionKey "ProductName" "${APPNAME}"
VIAddVersionKey "FileDescription" "${APPNAME} installer"
VIAddVersionKey "ProductVersion" "${VERSION}"
VIAddVersionKey "FileVersion" "${VERSION}"
VIAddVersionKey "LegalCopyright" "${APPNAME}"

!define MUI_ICON "${SRCDIR}\icon.ico"
!define MUI_UNICON "${SRCDIR}\icon.ico"
!define MUI_FINISHPAGE_RUN "$INSTDIR\knoll-desktop.exe"
!define MUI_FINISHPAGE_RUN_TEXT "Start Knoll"

!insertmacro MUI_PAGE_DIRECTORY
!insertmacro MUI_PAGE_INSTFILES
!insertmacro MUI_PAGE_FINISH
!insertmacro MUI_UNPAGE_CONFIRM
!insertmacro MUI_UNPAGE_INSTFILES
!insertmacro MUI_LANGUAGE "English"

Function .onInit
  ${IfNot} ${RunningX64}
    MessageBox MB_ICONSTOP "Knoll needs 64-bit Windows."
    Abort
  ${EndIf}
  ${GetParameters} $0
  ClearErrors
  ${GetOptions} $0 "/RELAUNCH" $1
  ${IfNot} ${Errors}
    StrCpy $Relaunch 1
  ${EndIf}
FunctionEnd

; StopApp stops the app of this folder only, never a copy installed elsewhere. $0: seconds to wait for it to quit.
!macro StopApp
  nsExec::Exec `powershell -NoProfile -NonInteractive -Command "Get-Process knoll-desktop -ErrorAction SilentlyContinue | Where-Object { $$_.Path -eq '$INSTDIR\knoll-desktop.exe' } | ForEach-Object { if (-not $$_.WaitForExit($0 * 1000)) { $$_.Kill() } }"`
  Pop $1
!macroend
Function StopApp
  !insertmacro StopApp
FunctionEnd
Function un.StopApp
  !insertmacro StopApp
FunctionEnd

; WebView2 is part of Windows 11 and of most Windows 10 installs. Install it when missing.
Function EnsureWebView2
  ReadRegStr $0 HKLM "SOFTWARE\WOW6432Node\Microsoft\EdgeUpdate\Clients\${WEBVIEW2_GUID}" "pv"
  ${If} $0 != ""
  ${AndIf} $0 != "0.0.0.0"
    Return
  ${EndIf}
  ReadRegStr $0 HKCU "Software\Microsoft\EdgeUpdate\Clients\${WEBVIEW2_GUID}" "pv"
  ${If} $0 != ""
  ${AndIf} $0 != "0.0.0.0"
    Return
  ${EndIf}
  DetailPrint "Installing the Microsoft Edge WebView2 runtime"
  SetOutPath "$PLUGINSDIR"
  File "${SRCDIR}\MicrosoftEdgeWebview2Setup.exe"
  ExecWait '"$PLUGINSDIR\MicrosoftEdgeWebview2Setup.exe" /silent /install' $1
  ${If} $1 != 0
    MessageBox MB_ICONEXCLAMATION "The WebView2 runtime did not install (code $1). Install it from https://developer.microsoft.com/microsoft-edge/webview2/ and start Knoll again."
  ${EndIf}
FunctionEnd

Section "Knoll" SecMain
  InitPluginsDir
  Call EnsureWebView2

  ; Stop the running copy so its files can be replaced. An update waits for the app to quit by itself.
  StrCpy $0 0
  ${If} $Relaunch == 1
    StrCpy $0 30
  ${EndIf}
  Call StopApp
  Sleep 500

  SetOutPath "$INSTDIR"
  File "${SRCDIR}\knoll-desktop.exe"
  File "${SRCDIR}\knoll.exe"
  File "${SRCDIR}\icon.ico"
  File "${SRCDIR}\LICENSE"
  File "${SRCDIR}\NOTICE"
  File "${SRCDIR}\THIRD_PARTY_LICENSES"
  WriteUninstaller "$INSTDIR\uninstall.exe"

  CreateShortcut "$SMPROGRAMS\${APPNAME}.lnk" "$INSTDIR\knoll-desktop.exe" "" "$INSTDIR\icon.ico"
  CreateShortcut "$DESKTOP\${APPNAME}.lnk" "$INSTDIR\knoll-desktop.exe" "" "$INSTDIR\icon.ico"

  WriteRegStr HKCU "Software\${APPID}" "InstallDir" "$INSTDIR"
  WriteRegStr HKCU "${UNINSTKEY}" "DisplayName" "${APPNAME}"
  WriteRegStr HKCU "${UNINSTKEY}" "DisplayVersion" "${VERSION}"
  WriteRegStr HKCU "${UNINSTKEY}" "Publisher" "${APPNAME}"
  WriteRegStr HKCU "${UNINSTKEY}" "DisplayIcon" "$INSTDIR\icon.ico"
  WriteRegStr HKCU "${UNINSTKEY}" "InstallLocation" "$INSTDIR"
  WriteRegStr HKCU "${UNINSTKEY}" "UninstallString" '"$INSTDIR\uninstall.exe"'
  WriteRegDWORD HKCU "${UNINSTKEY}" "NoModify" 1
  WriteRegDWORD HKCU "${UNINSTKEY}" "NoRepair" 1

  ; The first install sets up the Knoll root helper (one UAC prompt). An update keeps the helper it has.
  ${IfNot} ${Silent}
    DetailPrint "Setting up the Knoll root helper (Windows asks once)"
    nsExec::Exec '"$INSTDIR\knoll.exe" root-helper setup'
    Pop $1
  ${EndIf}

  ${If} $Relaunch == 1
    Exec '"$INSTDIR\knoll-desktop.exe"'
  ${EndIf}
SectionEnd

; Uninstall keeps %USERPROFILE%\.knoll (den state, tokens, logs). It removes the knoll command
; the app copied to %LOCALAPPDATA%\Knoll\bin (and its PATH entry), never one it did not install.
Section "Uninstall"
  StrCpy $0 0
  Call un.StopApp
  Sleep 500
  ExecWait '"$INSTDIR\knoll-desktop.exe" --remove-cli'
  ; The login entry of this copy (start_at_login), never an entry of another program.
  ReadRegStr $1 HKCU "Software\Microsoft\Windows\CurrentVersion\Run" "Knoll"
  ${If} $1 == '"$INSTDIR\knoll-desktop.exe" --background'
    DeleteRegValue HKCU "Software\Microsoft\Windows\CurrentVersion\Run" "Knoll"
    DeleteRegValue HKCU "Software\Microsoft\Windows\CurrentVersion\Explorer\StartupApproved\Run" "Knoll"
  ${EndIf}
  Delete "$SMPROGRAMS\${APPNAME}.lnk"
  Delete "$DESKTOP\${APPNAME}.lnk"
  Delete "$INSTDIR\knoll-desktop.exe"
  Delete "$INSTDIR\knoll.exe"
  Delete "$INSTDIR\icon.ico"
  Delete "$INSTDIR\LICENSE"
  Delete "$INSTDIR\NOTICE"
  Delete "$INSTDIR\THIRD_PARTY_LICENSES"
  Delete "$INSTDIR\uninstall.exe"
  RMDir "$INSTDIR"
  DeleteRegKey HKCU "${UNINSTKEY}"
  DeleteRegKey HKCU "Software\${APPID}"
SectionEnd
