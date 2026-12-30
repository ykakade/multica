# electron-builder includes this file in the Windows installer and runs
# customInstall as the last install step, just before it reopens the app.
!macro customInstallMode
  # Keep the existing per-user default without adding an install-mode page.
  StrCpy $isForceCurrentInstall "1"
!macroend

!macro customInstall
  # Updates skip the assisted installer's finish page: update-on-quit must not
  # reopen the app the user just closed, while "Restart now" passes --force-run
  # and relaunches it directly.
  ${if} ${isUpdated}
    ${if} ${isForceRun}
      HideWindow
      Call StartApp
    ${endIf}
    !insertmacro quitSuccess
  ${endIf}
!macroend
