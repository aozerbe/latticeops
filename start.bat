@echo off
chcp 65001 >nul 2>&1
rem LatticeOps Windows supervisor. Arguments are forwarded unchanged.
rem Exit 0 stops; exit 75 applies an update and restarts immediately.
rem Other exits back off from 1 to 60 seconds.
rem The binary handles downloads, SHA-256 checks and atomic replacement.

setlocal enabledelayedexpansion
cd /d "%~dp0"

set "BIN=latticeops.exe"
if not exist "%BIN%" if exist "scopeweaver.exe" set "BIN=scopeweaver.exe"
if not exist "%BIN%" (
	echo [LatticeOps] Executable not found: !BIN! 1>&2
	exit /b 1
)

set "RESTART_CODE=75"
set "MAX_DELAY=60"
set /a delay=1

:loop
"%BIN%" %*
set "code=!ERRORLEVEL!"

if "!code!"=="0" (
	echo [LatticeOps] Exited normally
	exit /b 0
)

if "!code!"=="%RESTART_CODE%" (
	echo [LatticeOps] Restart requested; applying update...
	set /a delay=1
	goto loop
)

echo [LatticeOps] Exited with code !code!; restarting in !delay!s 1>&2
rem Use ping because timeout fails when console input is redirected.
set /a pings=!delay!+1
ping -n !pings! 127.0.0.1 >nul 2>&1
set /a delay=!delay!*2
if !delay! gtr %MAX_DELAY% set /a delay=%MAX_DELAY%
goto loop
