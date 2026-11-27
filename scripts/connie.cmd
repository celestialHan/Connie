@echo off
setlocal DisableDelayedExpansion
wsl.exe --exec /bin/sh -l "@CONNIE_LINUX_ENTRY@" %*
exit /b %errorlevel%
