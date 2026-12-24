!include x64.nsh

Var CagePowerShell

; Select once for both the installer and the uninstaller. Only a 32-bit
; process on 64-bit Windows needs Sysnative to reach native PowerShell.
!macro SelectNativePowerShell
  StrCpy $CagePowerShell "$SYSDIR\WindowsPowerShell\v1.0\powershell.exe"
  !if ${NSIS_PTR_SIZE} <= 4
    ${If} ${RunningX64}
      StrCpy $CagePowerShell "$WINDIR\Sysnative\WindowsPowerShell\v1.0\powershell.exe"
    ${EndIf}
  !endif
!macroend
