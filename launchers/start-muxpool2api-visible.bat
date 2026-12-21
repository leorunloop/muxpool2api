@echo off
REM 兼容旧命名：Go 单二进制本身就在当前控制台运行，无隐藏/可见之分。
call "%~dp0start-muxpool2api.bat" %*
