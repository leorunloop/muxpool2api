@echo off
REM ===========================================================
REM  muxpool2api - Windows firewall helper (LAN mode)
REM  Adds an inbound allow rule for muxpool2api.exe on the given port.
REM  Usage: allow-firewall.bat [port]   (default 8790)
REM  Needs Administrator (the script self-elevates).
REM ===========================================================
setlocal EnableExtensions
set "PORT=%~1"
if "%PORT%"=="" set "PORT=8790"

net session >nul 2>&1
if errorlevel 1 (
  echo Requesting administrator privileges ...
  powershell -NoProfile -Command "Start-Process -Verb RunAs -FilePath '%~f0' -ArgumentList '%PORT%'"
  exit /b
)

set "BIN="
if exist "%~dp0muxpool2api.exe" set "BIN=%~dp0muxpool2api.exe"
if not defined BIN if exist "%~dp0..\backend\bin\muxpool2api.exe" set "BIN=%~dp0..\backend\bin\muxpool2api.exe"
if not defined BIN if exist "%~dp0..\muxpool2api.exe" set "BIN=%~dp0..\muxpool2api.exe"

if defined BIN (
  netsh advfirewall firewall add rule name="muxpool2api (%PORT%)" dir=in action=allow program="%BIN%" enable=yes >nul
  echo Added rule for %BIN%
) else (
  netsh advfirewall firewall add rule name="muxpool2api TCP %PORT%" dir=in action=allow protocol=TCP localport=%PORT% >nul
  echo Added TCP port rule for %PORT% (binary not found yet)
)
echo Done. Other devices on the LAN can now reach http://^<this-host-ip^>:%PORT%/
pause
