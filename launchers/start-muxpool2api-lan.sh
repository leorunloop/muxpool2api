#!/bin/sh
# LAN 模式启动：监听 0.0.0.0，方便手机/其他电脑访问面板
HERE=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
exec "$HERE/start-muxpool2api.sh" --lan "$@"
