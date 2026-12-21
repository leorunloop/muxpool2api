@echo off
REM LAN 模式（监听 0.0.0.0）
call "%~dp0start-muxpool2api.bat" --lan %*
