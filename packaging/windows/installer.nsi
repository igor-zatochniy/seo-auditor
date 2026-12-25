; Інсталятор SEO Auditor: для поточного користувача, без прав адміністратора. Збирає build.sh.
Unicode true
ManifestDPIAware true
SetCompressor /SOLID lzma
SetCompressorDictSize 64
RequestExecutionLevel user
Name "SEO Auditor"
OutFile "${OUTPUT}"
InstallDir "$LOCALAPPDATA\Programs\SEO Auditor"
InstallDirRegKey HKCU "Software\SEO Auditor" "InstallDir"
BrandingText "SEO Auditor ${VERSION}"
SetFont "Segoe UI" 9
VIProductVersion "${VERSION}.0"
VIAddVersionKey "ProductName" "SEO Auditor"
VIAddVersionKey "FileDescription" "SEO Auditor"
VIAddVersionKey "CompanyName" "Igor Zatochniy"
VIAddVersionKey "LegalCopyright" "Copyright (c) 2026 Igor Zatochniy. MIT License"
VIAddVersionKey "FileVersion" "${VERSION}"
VIAddVersionKey "ProductVersion" "${VERSION}"

!include "MUI2.nsh"
!include "x64.nsh"
!include "WinVer.nsh"

!define UNINSTALL_KEY "Software\Microsoft\Windows\CurrentVersion\Uninstall\SEO Auditor"
!define MUI_ICON "icon.ico"
!define MUI_UNICON "icon.ico"
!define MUI_WELCOMEFINISHPAGE_BITMAP "welcome.bmp"
!define MUI_UNWELCOMEFINISHPAGE_BITMAP "welcome.bmp"
!define MUI_HEADERIMAGE
!define MUI_HEADERIMAGE_RIGHT
!define MUI_HEADERIMAGE_BITMAP "header.bmp"
!define MUI_HEADERIMAGE_UNBITMAP "header.bmp"

!define MUI_WELCOMEPAGE_TITLE "$(WelcomeTitle)"
!define MUI_WELCOMEPAGE_TEXT "$(WelcomeText)"
!insertmacro MUI_PAGE_WELCOME
!insertmacro MUI_PAGE_INSTFILES
!define MUI_FINISHPAGE_TITLE "$(FinishTitle)"
!define MUI_FINISHPAGE_TEXT "$(FinishText)"
!define MUI_FINISHPAGE_RUN "$INSTDIR\SEO Auditor.exe"
!define MUI_FINISHPAGE_RUN_TEXT "$(FinishRun)"
!insertmacro MUI_PAGE_FINISH
!insertmacro MUI_UNPAGE_CONFIRM
!insertmacro MUI_UNPAGE_INSTFILES

; Перша мова запасна: її побачать усі, чиєї мови тут немає.
!insertmacro MUI_LANGUAGE "English"
!insertmacro MUI_LANGUAGE "Ukrainian"

LangString WelcomeTitle ${LANG_UKRAINIAN} "SEO Auditor"
LangString WelcomeTitle ${LANG_ENGLISH} "SEO Auditor"
LangString WelcomeText ${LANG_UKRAINIAN} "Перевіряє сайт і показує, що виправити.$\r$\n$\r$\nУсе потрібне вже всередині: Docker, база даних чи реєстрація не потрібні. Аудити зберігаються лише на цьому комп'ютері.$\r$\n$\r$\nНатисніть «Встановити»."
LangString WelcomeText ${LANG_ENGLISH} "Checks a website and shows what to fix.$\r$\n$\r$\nEverything is included: no Docker, database or account needed. Audits stay on this computer.$\r$\n$\r$\nClick Install to continue."
LangString FinishTitle ${LANG_UKRAINIAN} "Готово"
LangString FinishTitle ${LANG_ENGLISH} "All set"
LangString FinishText ${LANG_UKRAINIAN} "SEO Auditor встановлено. Ярлики є на робочому столі та в меню «Пуск»."
LangString FinishText ${LANG_ENGLISH} "SEO Auditor is installed. You will find it on the desktop and in the Start menu."
LangString FinishRun ${LANG_UKRAINIAN} "Відкрити SEO Auditor"
LangString FinishRun ${LANG_ENGLISH} "Open SEO Auditor"
LangString StillRunning ${LANG_UKRAINIAN} "SEO Auditor ще працює. Закрийте програму й натисніть «Повторити»."
LangString StillRunning ${LANG_ENGLISH} "SEO Auditor is still running. Close it and click Retry."
LangString NeedWindows10 ${LANG_UKRAINIAN} "SEO Auditor працює на 64-розрядній Windows 10 або новішій."
LangString NeedWindows10 ${LANG_ENGLISH} "SEO Auditor needs 64-bit Windows 10 or newer."
LangString DeleteData ${LANG_UKRAINIAN} "Видалити також ваші аудити, звіти й налаштування? Відновити їх буде неможливо."
LangString DeleteData ${LANG_ENGLISH} "Also delete your audits, reports and settings? This cannot be undone."

; Перед заміною або видаленням файлів програма закривається сама й зупиняє свою базу даних.
!macro CloseProgram
  IfFileExists "$INSTDIR\SEO Auditor.exe" 0 closed
  again:
    ExecWait '"$INSTDIR\SEO Auditor.exe" quit' $0
    StrCmp $0 0 closed
    MessageBox MB_RETRYCANCEL|MB_ICONEXCLAMATION "$(StillRunning)" /SD IDCANCEL IDRETRY again
    Abort
  closed:
!macroend

Function .onInit
  ; Програма поки лише українською, тож російськомовній Windows вона ближча за англійську.
  ; У $LANGUAGE тут уже запасна мова, тому мову Windows питаємо окремо.
  System::Call 'kernel32::GetUserDefaultUILanguage() i .r0'
  IntOp $0 $0 & 0x3FF
  ${If} $0 = 0x19
    StrCpy $LANGUAGE ${LANG_UKRAINIAN}
  ${EndIf}
  ${IfNot} ${RunningX64}
  ${OrIfNot} ${AtLeastWin10}
    MessageBox MB_OK|MB_ICONSTOP "$(NeedWindows10)" /SD IDOK
    Abort
  ${EndIf}
FunctionEnd

Section
  !insertmacro CloseProgram
  SetOutPath "$INSTDIR"
  ; Файли попередньої версії, яких уже немає в новій, не мають лишатися.
  RMDir /r "$INSTDIR\pgsql"
  RMDir /r "$INSTDIR\licenses"
  File /r "${PROGRAM}\*"
  WriteUninstaller "$INSTDIR\uninstall.exe"
  CreateShortcut "$SMPROGRAMS\SEO Auditor.lnk" "$INSTDIR\SEO Auditor.exe"
  CreateShortcut "$DESKTOP\SEO Auditor.lnk" "$INSTDIR\SEO Auditor.exe"
  WriteRegStr HKCU "Software\SEO Auditor" "InstallDir" "$INSTDIR"
  WriteRegStr HKCU "${UNINSTALL_KEY}" "DisplayName" "SEO Auditor"
  WriteRegStr HKCU "${UNINSTALL_KEY}" "DisplayVersion" "${VERSION}"
  WriteRegStr HKCU "${UNINSTALL_KEY}" "DisplayIcon" "$INSTDIR\SEO Auditor.exe"
  WriteRegStr HKCU "${UNINSTALL_KEY}" "Publisher" "Igor Zatochniy"
  WriteRegStr HKCU "${UNINSTALL_KEY}" "URLInfoAbout" "https://github.com/igor-zatochniy/seo-auditor"
  WriteRegStr HKCU "${UNINSTALL_KEY}" "InstallLocation" "$INSTDIR"
  WriteRegStr HKCU "${UNINSTALL_KEY}" "UninstallString" '"$INSTDIR\uninstall.exe"'
  WriteRegStr HKCU "${UNINSTALL_KEY}" "QuietUninstallString" '"$INSTDIR\uninstall.exe" /S'
  WriteRegDWORD HKCU "${UNINSTALL_KEY}" "EstimatedSize" ${SIZE}
  WriteRegDWORD HKCU "${UNINSTALL_KEY}" "NoModify" 1
  WriteRegDWORD HKCU "${UNINSTALL_KEY}" "NoRepair" 1
SectionEnd

Section "Uninstall"
  !insertmacro CloseProgram
  RMDir /r "$INSTDIR\pgsql"
  RMDir /r "$INSTDIR\licenses"
  Delete "$INSTDIR\SEO Auditor.exe"
  Delete "$INSTDIR\uninstall.exe"
  RMDir "$INSTDIR"
  Delete "$SMPROGRAMS\SEO Auditor.lnk"
  Delete "$DESKTOP\SEO Auditor.lnk"
  DeleteRegKey HKCU "${UNINSTALL_KEY}"
  DeleteRegKey HKCU "Software\SEO Auditor"
  MessageBox MB_YESNO|MB_ICONQUESTION|MB_DEFBUTTON2 "$(DeleteData)" /SD IDNO IDNO keep
    RMDir /r "$LOCALAPPDATA\SEO Auditor"
  keep:
SectionEnd
