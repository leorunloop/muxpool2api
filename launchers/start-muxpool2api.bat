@echo off
REM ===========================================================
REM  muxpool2api - Windows launcher (Go single binary)
REM
REM  Locates muxpool2api.exe (same folder / ..\backend\bin / repo root /
REM  PATH) and runs it. Frontend is embedded; no Python needed.
REM
REM  Usage:
REM    start-muxpool2api.bat
REM    start-muxpool2api.bat --port 9000 --lan
REM    start-muxpool2api.bat --lan --api-key sk-xxx
REM ===========================================================
setlocal EnableExtensions

set "BIN="
if exist "%~dp0muxpool2api.exe"            set "BIN=%~dp0muxpool2api.exe"
if not defined BIN if exist "%~dp0..\backend\bin\muxpool2api.exe" set "BIN=%~dp0..\backend\bin\muxpool2api.exe"
if not defined BIN if exist "%~dp0..\muxpool2api.exe"     set "BIN=%~dp0..\muxpool2api.exe"
if not defined BIN (
  for /f "delims=" %%i in ('where muxpool2api.exe 2^>nul') do if not defined BIN set "BIN=%%i"
)
if not defined BIN (
  echo [ERROR] muxpool2api.exe not found.
  echo         Build it first:  cd backend ^&^& make build
  echo         or place muxpool2api.exe in this folder or ..\backend\bin\.
  pause
  exit /b 1
)

REM 默认 8790；用户显式给了 --port 或环境变量 PORT 时不覆盖。
set "HAS_PORT="
for %%a in (%*) do if /i "%%a"=="--port" set "HAS_PORT=1"
if /i "%~1"=="-p" set "HAS_PORT=1"
set "PORTARG="
if not defined HAS_PORT if not defined PORT set "PORTARG=--port 8790"

set "MODE=Local (127.0.0.1)"
for %%a in (%*) do if /i "%%a"=="--lan" set "MODE=LAN (0.0.0.0)"

echo ===========================================================
echo   muxpool2api gateway (Go single binary)
echo.
echo   Mode     : %MODE%
echo   Binary   : %BIN%
echo   Press Ctrl+C to stop.
echo ===========================================================
echo.

pushd "%~dp0.."
"%BIN%" %PORTARG% %*
popd
set "STATUS=%ERRORLEVEL%"
echo.
if not "%STATUS%"=="0" echo [muxpool2api exited with code %STATUS%]
pause
exit /b %STATUS%
