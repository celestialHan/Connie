@echo off
setlocal DisableDelayedExpansion
set "CONNIE_CODEPAGE="
for /f "tokens=2 delims=:" %%C in ('chcp') do set "CONNIE_CODEPAGE=%%C"
chcp 65001 >nul
wsl.exe --exec /bin/sh -l "@CONNIE_LINUX_ENTRY@" %*
set "CONNIE_EXIT=%errorlevel%"
if defined CONNIE_CODEPAGE chcp %CONNIE_CODEPAGE% >nul
exit /b %CONNIE_EXIT%
