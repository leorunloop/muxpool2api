#!/bin/bash
set -u
HERE="$(cd -P "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
bash "$HERE/restart-muxpool2api.sh" "$@"; STATUS=$?
[ -t 0 ] && { echo; read -n 1 -s -r -p "Press any key to close..."; echo; }
exit $STATUS
