@echo off
REM ===========================================================
REM  muxpool2api - restart (LAN mode) on Windows
REM ===========================================================
setlocal EnableExtensions
echo Stopping running muxpool2api.exe ...
taskkill /F /IM muxpool2api.exe >nul 2>&1
timeout /t 1 /nobreak >nul
echo Starting LAN mode ...
call "%~dp0start-muxpool2api.bat" --lan %*
