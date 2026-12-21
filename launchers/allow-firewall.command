#!/bin/bash
# macOS 防火墙助手（LAN 模式）。macOS 首次监听端口会弹窗询问，选【允许】即可。
set -u
PORT="${1:-8790}"
HERE="$(cd -P "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd -P "$HERE/.." && pwd)"
SOCKETFILTERFW="/usr/libexec/ApplicationFirewall/socketfilterfw"

echo "==========================================================="
echo "  muxpool2api - macOS firewall helper (port $PORT)"
echo "==========================================================="
echo
echo "On macOS you normally do NOT need a firewall rule: the system asks"
echo "'Do you want the application muxpool2api to accept incoming network"
echo "connections?' the first time it listens. Choose [Allow] and other"
echo "devices can reach the proxy."
echo

if [ ! -x "$SOCKETFILTERFW" ]; then
  echo "(socketfilterfw not available - nothing to do.)"; exit 0
fi
STATE="$("$SOCKETFILTERFW" --getglobalstate 2>/dev/null || true)"
echo "Application firewall: ${STATE:-unknown}"; echo
if echo "$STATE" | grep -qi "disabled"; then
  echo "The firewall is disabled, so no rule is needed at all."; exit 0
fi

BIN=""
for cand in "$HERE/muxpool2api" "$ROOT/backend/bin/muxpool2api" "$ROOT/muxpool2api"; do
  if [ -f "$cand" ] && [ -x "$cand" ]; then BIN="$cand"; break; fi
done
if [ -z "$BIN" ]; then
  echo "No muxpool2api binary found yet. Build it first: (cd backend && make build)"; exit 1
fi
echo "Binary to allow: $BIN"; echo
echo "  1. Allow this binary (recommended, one sudo prompt)"
echo "  2. Do nothing and answer [Allow] in the macOS popup instead"
read -r -p "Add it to the allowed list now? [y/N] " ANSWER
case "$ANSWER" in y|Y|yes|YES) ;; *) echo "Nothing changed."; exit 0 ;; esac
sudo "$SOCKETFILTERFW" --add "$BIN" || exit 1
sudo "$SOCKETFILTERFW" --unblockapp "$BIN" || exit 1
echo "Done. Other devices should now reach http://<this-host-ip>:$PORT/"
if [ -t 0 ]; then read -n 1 -s -r -p "Press any key to close..."; echo; fi
