#!/bin/bash
# 双击运行的 macOS 包装：转调 start-muxpool2api.sh
set -u
HERE="$(cd -P "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
if [ ! -f "$HERE/start-muxpool2api.sh" ]; then
  echo "[ERROR] start-muxpool2api.sh not found next to this file."; [ -t 0 ] && read -n 1 -s -r -p "Press any key..."; exit 1
fi
bash "$HERE/start-muxpool2api.sh" "$@"; STATUS=$?
[ -t 0 ] && { echo; read -n 1 -s -r -p "Press any key to close..."; echo; }
exit $STATUS
