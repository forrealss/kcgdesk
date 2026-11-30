; Installer kcgdesk untuk Windows. Dibuat dari Linux dengan windows/build.sh
; (NSIS: sudo apt install nsis). Path sumber memakai "/" karena dikompilasi di Linux.

Unicode true
SetCompressor /SOLID lzma
RequestExecutionLevel admin
ManifestDPIAware true

!ifndef VERSION
  !define VERSION "0.0.0"
!endif
!ifndef VERSION_QUAD
  !define VERSION_QUAD "0.0.0.0"
!endif
!ifndef SRCDIR
  !define SRCDIR "../dist/windows"
!endif
!ifndef OUTFILE
  !define OUTFILE "../dist/kcgdesk-setup-${VERSION}.exe"
!endif

!define UNINSTKEY "Software\Microsoft\Windows\CurrentVersion\Uninstall\kcgdesk"

Name "kcgdesk"
OutFile "${OUTFILE}"
InstallDir "$PROGRAMFILES64\kcgdesk"
InstallDirRegKey HKLM "Software\kcgdesk" "InstallDir"
BrandingText "kcgdesk ${VERSION}"

VIProductVersion "${VERSION_QUAD}"
VIAddVersionKey /LANG=0 "ProductName" "kcgdesk"
VIAddVersionKey /LANG=0 "FileDescription" "Installer kcgdesk"
VIAddVersionKey /LANG=0 "FileVersion" "${VERSION}"
VIAddVersionKey /LANG=0 "ProductVersion" "${VERSION}"
VIAddVersionKey /LANG=0 "LegalCopyright" "kcgdesk"

!include "MUI2.nsh"
!include "x64.nsh"
!include "LogicLib.nsh"
!include "FileFunc.nsh"

!define MUI_ICON "kcgdesk.ico"
!define MUI_UNICON "kcgdesk.ico"
!define MUI_ABORTWARNING

!define MUI_WELCOMEPAGE_TITLE "Pasang kcgdesk ${VERSION}"
!define MUI_WELCOMEPAGE_TEXT "kcgdesk membuat PC ini bisa di-remote dari HP lewat browser, hanya lewat jaringan Tailscale milikmu.$\r$\n$\r$\nSetelah terpasang:$\r$\n  1. Pasang dan login aplikasi Tailscale (akun yang sama dengan HP).$\r$\n  2. Atur password kcgdesk di panel yang terbuka.$\r$\n  3. Scan QR di panel dengan HP, lalu masukkan password.$\r$\n$\r$\nKlik Berikutnya untuk melanjutkan."
!insertmacro MUI_PAGE_WELCOME
!insertmacro MUI_PAGE_DIRECTORY
!insertmacro MUI_PAGE_INSTFILES
!define MUI_FINISHPAGE_TITLE "kcgdesk sudah terpasang"
!define MUI_FINISHPAGE_TEXT "Ikon kcgdesk ada di system tray (pojok kanan bawah). Klik ikon itu untuk membuka pengaturan: password, alamat, dan QR untuk HP.$\r$\n$\r$\nkcgdesk juga menyala sendiri setiap kamu login ke Windows (bisa dimatikan di pengaturan)."
!define MUI_FINISHPAGE_RUN
!define MUI_FINISHPAGE_RUN_TEXT "Jalankan kcgdesk sekarang"
!define MUI_FINISHPAGE_RUN_FUNCTION RunAsUser
!insertmacro MUI_PAGE_FINISH

!insertmacro MUI_UNPAGE_CONFIRM
!insertmacro MUI_UNPAGE_INSTFILES

!insertmacro MUI_LANGUAGE "Indonesian"

Function .onInit
  ${IfNot} ${RunningX64}
    MessageBox MB_ICONSTOP "kcgdesk butuh Windows 10/11 64-bit."
    Abort
  ${EndIf}
  SetRegView 64
FunctionEnd

Function un.onInit
  SetRegView 64
FunctionEnd

; Installer berjalan sebagai admin; kcgdesk harus jalan sebagai pengguna biasa
; (supaya sama dengan saat menyala otomatis), jadi dibuka lewat Explorer.
Function RunAsUser
  Exec '"$WINDIR\explorer.exe" "$INSTDIR\kcgdesk.exe"'
FunctionEnd

Section "kcgdesk" SecMain
  SectionIn RO

  ; Hentikan kcgdesk yang sedang jalan (update) supaya filenya bisa diganti.
  nsExec::Exec 'taskkill /F /T /IM kcgdesk.exe'
  Pop $0
  Sleep 800

  SetOutPath "$INSTDIR"
  File "${SRCDIR}/kcgdesk.exe"
  File "kcgdesk.ico"
  File "${SRCDIR}/README.txt"
  SetOutPath "$INSTDIR\ffmpeg"
  File "${SRCDIR}/ffmpeg/ffmpeg.exe"
  File "${SRCDIR}/ffmpeg/LICENSE.txt"
  SetOutPath "$INSTDIR"

  WriteUninstaller "$INSTDIR\uninstall.exe"

  SetShellVarContext all
  CreateShortCut "$SMPROGRAMS\kcgdesk.lnk" "$INSTDIR\kcgdesk.exe" "" "$INSTDIR\kcgdesk.ico" 0

  ; Windows Firewall: kcgdesk hanya menerima koneksi dari jaringan Tailscale
  ; (100.64.0.0/10). kcgdesk sendiri juga hanya membuka port di alamat Tailscale.
  nsExec::Exec 'netsh advfirewall firewall delete rule name="kcgdesk"'
  Pop $0
  nsExec::Exec 'netsh advfirewall firewall add rule name="kcgdesk" dir=in action=allow program="$INSTDIR\kcgdesk.exe" enable=yes profile=any remoteip=100.64.0.0/10 description="kcgdesk remote desktop, hanya dari Tailscale"'
  Pop $0

  ; Terdaftar di Settings > Apps supaya bisa dihapus seperti aplikasi lain.
  WriteRegStr HKLM "Software\kcgdesk" "InstallDir" "$INSTDIR"
  WriteRegStr HKLM "${UNINSTKEY}" "DisplayName" "kcgdesk"
  WriteRegStr HKLM "${UNINSTKEY}" "DisplayVersion" "${VERSION}"
  WriteRegStr HKLM "${UNINSTKEY}" "Publisher" "kcgdesk"
  WriteRegStr HKLM "${UNINSTKEY}" "DisplayIcon" "$INSTDIR\kcgdesk.ico"
  WriteRegStr HKLM "${UNINSTKEY}" "InstallLocation" "$INSTDIR"
  WriteRegStr HKLM "${UNINSTKEY}" "UninstallString" '"$INSTDIR\uninstall.exe"'
  WriteRegStr HKLM "${UNINSTKEY}" "QuietUninstallString" '"$INSTDIR\uninstall.exe" /S'
  WriteRegDWORD HKLM "${UNINSTKEY}" "NoModify" 1
  WriteRegDWORD HKLM "${UNINSTKEY}" "NoRepair" 1
  ${GetSize} "$INSTDIR" "/S=0K" $0 $1 $2
  IntFmt $0 "0x%08X" $0
  WriteRegDWORD HKLM "${UNINSTKEY}" "EstimatedSize" "$0"
SectionEnd

Section "Uninstall"
  nsExec::Exec 'taskkill /F /T /IM kcgdesk.exe'
  Pop $0
  Sleep 800
  nsExec::Exec 'netsh advfirewall firewall delete rule name="kcgdesk"'
  Pop $0

  SetShellVarContext all
  Delete "$SMPROGRAMS\kcgdesk.lnk"
  Delete "$INSTDIR\ffmpeg\ffmpeg.exe"
  Delete "$INSTDIR\ffmpeg\LICENSE.txt"
  RMDir "$INSTDIR\ffmpeg"
  Delete "$INSTDIR\kcgdesk.exe"
  Delete "$INSTDIR\kcgdesk.ico"
  Delete "$INSTDIR\README.txt"
  Delete "$INSTDIR\uninstall.exe"
  RMDir "$INSTDIR"

  ; Nyala otomatis milik pengguna yang menghapus. Password (hash) di
  ; %AppData%\kcgdesk sengaja dibiarkan, supaya pasang ulang tidak perlu atur lagi.
  DeleteRegValue HKCU "Software\Microsoft\Windows\CurrentVersion\Run" "kcgdesk"
  DeleteRegKey HKLM "${UNINSTKEY}"
  DeleteRegKey HKLM "Software\kcgdesk"
SectionEnd
