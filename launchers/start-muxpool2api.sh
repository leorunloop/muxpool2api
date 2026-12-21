#!/bin/bash
# ===========================================================
#  muxpool2api — macOS / Linux 启动脚本（Go 单二进制）
#
#  在源码仓库中运行且检测到 Go / 前端源码有改动（或二进制尚未构建）时，
#  自动增量编译（仅改 Go 时秒级重编，改前端时自动打包内嵌），然后直接启动。
#  在纯发布包中（无 backend/Makefile）直接运行同目录 muxpool2api 二进制。
#
#  用法：
#    ./launchers/start-muxpool2api.sh
#    ./launchers/start-muxpool2api.sh 9000
#    ./launchers/start-muxpool2api.sh --port 9000 --lan
#    ./launchers/start-muxpool2api.sh --build          # 强制全量重编前端+后端
#    ./launchers/start-muxpool2api.sh --no-build       # 跳过源码检查直接启动
#    PORT=9000 ./launchers/start-muxpool2api.sh
# ===========================================================

set -euo pipefail

PORT="${PORT:-8790}"
LAN=0
API_KEY=""
FORCE_BUILD=0
NO_BUILD=0
EXTRA_ARGS=()

usage() {
  cat <<'USAGE'
Usage: ./launchers/start-muxpool2api.sh [port] [options]

Options:
  -p, --port <port>     Port to listen on (default: 8790, or $PORT)
      --lan             Listen on all interfaces (0.0.0.0) for LAN / third-party access
  -k, --api-key <key>   Optional fixed API key (otherwise auto-generated & persisted)
  -b, --build           Force full rebuild (frontend + Go binary) before starting
      --no-build        Skip source change detection and run existing binary
  -h, --help            Show this help message
USAGE
}

while [ $# -gt 0 ]; do
  case "$1" in
    -p|--port)
      [ $# -ge 2 ] || { echo "[ERROR] $1 requires a port number" >&2; exit 1; }
      PORT="$2"; shift 2 ;;
    --lan) LAN=1; shift ;;
    -k|--api-key)
      [ $# -ge 2 ] || { echo "[ERROR] $1 requires a key value" >&2; exit 1; }
      API_KEY="$2"; shift 2 ;;
    -b|--build) FORCE_BUILD=1; shift ;;
    --no-build) NO_BUILD=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *)
      if [[ "$1" =~ ^[0-9]+$ ]]; then PORT="$1"; shift; else EXTRA_ARGS+=("$1"); shift; fi ;;
  esac
done

if ! [[ "$PORT" =~ ^[0-9]+$ ]] || [ "$PORT" -lt 1 ] || [ "$PORT" -gt 65535 ]; then
  echo "[ERROR] invalid port: $PORT (expected 1-65535)" >&2; exit 1
fi

SOURCE="${BASH_SOURCE[0]}"
while [ -L "$SOURCE" ]; do
  DIR="$(cd -P "$(dirname "$SOURCE")" && pwd)"
  SOURCE="$(readlink "$SOURCE")"
  case "$SOURCE" in /*) ;; *) SOURCE="$DIR/$SOURCE" ;; esac
done
HERE="$(cd -P "$(dirname "$SOURCE")" && pwd)"
ROOT="$(cd -P "$HERE/.." && pwd)"

# 端口占用快速失败（避免先编半天最后启动才发现端口被占）
if command -v lsof >/dev/null 2>&1; then
  if lsof -nP -iTCP:"$PORT" -sTCP:LISTEN >/dev/null 2>&1; then
    echo "[ERROR] port $PORT is already in use:" >&2
    lsof -nP -iTCP:"$PORT" -sTCP:LISTEN >&2
    echo "        Choose another port, e.g.: ./launchers/start-muxpool2api.sh --port 8791" >&2
    exit 1
  fi
fi

# 补充常见工具链路径（mise / Homebrew），兼容双击 .command 或精简 PATH
for p in "$HOME/.local/share/mise/shims" "/opt/homebrew/bin" "/usr/local/bin"; do
  case ":$PATH:" in
    *":$p:"*) ;;
    *) [ -d "$p" ] && PATH="$p:$PATH" ;;
  esac
done
export PATH

# 源码仓库自动增量编译（如果同目录没有放置独立发布版覆盖）
BIN_TARGET="$ROOT/backend/bin/muxpool2api"
if [ "$NO_BUILD" -eq 0 ] && [ -f "$ROOT/backend/Makefile" ] && [ ! -x "$HERE/muxpool2api" ]; then
  WEBUI_INDEX="$ROOT/backend/webui/dist/index.html"
  NEED_FULL=0
  NEED_GO=0

  if [ "$FORCE_BUILD" -eq 1 ] || [ ! -f "$WEBUI_INDEX" ]; then
    NEED_FULL=1
  elif [ -d "$ROOT/frontend/src" ]; then
    if [ -n "$(find "$ROOT/frontend/src" "$ROOT/frontend/package.json" "$ROOT/frontend/index.html" -newer "$WEBUI_INDEX" -print -quit 2>/dev/null)" ]; then
      NEED_FULL=1
    fi
  fi

  if [ "$NEED_FULL" -eq 1 ]; then
    echo "==> 检测到前端改动或首次构建，正在执行全量构建 (make -C backend build)..."
    make -C "$ROOT/backend" build
  else
    if [ ! -x "$BIN_TARGET" ]; then
      NEED_GO=1
    elif [ -n "$(find "$ROOT/backend/cmd" "$ROOT/backend/internal" "$ROOT/backend/go.mod" "$ROOT/backend/go.sum" -newer "$BIN_TARGET" -print -quit 2>/dev/null)" ]; then
      NEED_GO=1
    fi
    if [ "$NEED_GO" -eq 1 ]; then
      echo "==> 检测到 Go 源码改动，正在快速增量编译后端..."
      mkdir -p "$ROOT/backend/bin"
      VER="$(sed -n 's/^var Version = "\(.*\)"$/\1/p' "$ROOT/backend/internal/updater/version.go")"
      LDFLAGS="-s -w"
      [ -n "$VER" ] && LDFLAGS="$LDFLAGS -X muxpool2api/backend/internal/updater.Version=$VER"
      (cd "$ROOT/backend" && CGO_ENABLED=0 go build -trimpath -ldflags="$LDFLAGS" -o "$BIN_TARGET" ./cmd/muxpool2api)
    fi
  fi
fi

# 定位 muxpool2api 单二进制
BIN=""
for cand in "$HERE/muxpool2api" "$BIN_TARGET" "$ROOT/muxpool2api"; do
  if [ -f "$cand" ] && [ -x "$cand" ]; then BIN="$cand"; break; fi
done
if [ -z "$BIN" ] && command -v muxpool2api >/dev/null 2>&1; then BIN="$(command -v muxpool2api)"; fi
if [ -z "$BIN" ]; then
  echo "[ERROR] muxpool2api 可执行文件未找到。" >&2
  echo "        请先构建： (cd backend && make build)  然后重试，" >&2
  echo "        或把 muxpool2api 放到 $HERE/ 或 $ROOT/backend/bin/。" >&2
  exit 1
fi

MODE_LABEL="Local (127.0.0.1)"
[ "$LAN" -eq 1 ] && MODE_LABEL="LAN (0.0.0.0)"

echo "==========================================================="
echo "  muxpool2api gateway (Go single binary)"
echo
echo "  Mode     : $MODE_LABEL"
echo "  Dashboard: http://127.0.0.1:$PORT/"
echo "  API Base : http://127.0.0.1:$PORT/v1"
echo "  Binary   : $BIN"
echo
echo "  Press Ctrl+C to stop."
echo "==========================================================="
echo

CMD=("$BIN" --port "$PORT")
[ "$LAN" -eq 1 ] && CMD+=(--lan)
[ -n "$API_KEY" ] && CMD+=(--api-key "$API_KEY")
[ ${#EXTRA_ARGS[@]} -gt 0 ] && CMD+=("${EXTRA_ARGS[@]}")

cd "$ROOT"
exec "${CMD[@]}"
