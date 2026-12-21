#!/bin/sh
# ===========================================================
#  muxpool2api — 重启（LAN 模式）
#
#  先结束正在运行的 muxpool2api 进程（任意目录启动的），再以 LAN 模式启动。
#  用法： ./restart-muxpool2api.sh [port] [api-key]
# ===========================================================
set -u
HERE=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)

echo "Stopping running muxpool2api instances ..."
# 匹配本仓库的 muxpool2api 二进制（避免误杀系统里同名的其它程序）
pkill -f "muxpool2api( |$)" 2>/dev/null || true
pkill -f "muxpool2api$" 2>/dev/null || true
sleep 1
if pgrep -f "muxpool2api( |$)" >/dev/null 2>&1; then
  echo "  [WARN] some muxpool2api processes are still alive; they may still hold the port."
else
  echo "  all muxpool2api instances stopped."
fi

echo "Starting LAN mode ..."
exec "$HERE/start-muxpool2api-lan.sh" "$@"
