# muxpool2api — Go 单二进制网关（内嵌 Vue 3 前端，零 Python 运行时）
#
# 三阶段构建：
#   1) node:20-alpine   构建 frontend/dist
#   2) golang:1.27-alpine 把 frontend/dist 拷到 backend/webui/dist，静态编译单二进制
#   3) alpine:3.21      精简运行层，只装 tzdata + ca-certificates
#
# 磁盘目录（accounts/usage）挂载路径与文件结构保持不变，老用户更新镜像即无缝升级。

# ---- 1. 前端构建 ----------------------------------------------------------
FROM node:20-alpine AS web
WORKDIR /src
# 先只拷依赖清单，命中缓存后只在依赖变化时重装。
COPY frontend/package.json frontend/pnpm-lock.yaml ./
RUN corepack enable && corepack prepare pnpm@10.34.5 --activate \
    && pnpm install --frozen-lockfile
COPY frontend/ ./
RUN pnpm build

# ---- 2. 后端静态编译 ------------------------------------------------------
FROM golang:1.27-alpine AS build
WORKDIR /src/backend
# 先拷 go.mod/go.sum 预热模块缓存。
COPY backend/go.mod backend/go.sum ./
RUN go mod download
COPY backend/ ./
# 用第 1 阶段的前端产物覆盖 //go:embed 的占位目录。
COPY --from=web /src/dist ./webui/dist
# 版本号由构建参数注入，保证 /updates 上报与 tag 一致；默认取源码版本。
ARG VERSION=
RUN set -eux; \
    if [ -z "$VERSION" ]; then \
      VERSION=$(sed -n 's/^var Version = "\(.*\)"$/\1/p' internal/updater/version.go); \
    fi; \
    CGO_ENABLED=0 go build -trimpath \
      -ldflags="-s -w -X muxpool2api/backend/internal/updater.Version=${VERSION}" \
      -o /out/muxpool2api ./cmd/muxpool2api

# ---- 3. 精简运行层 --------------------------------------------------------
FROM alpine:3.21
ENV HOST=0.0.0.0 \
    PORT=8790 \
    API_KEY= \
    TZ=Asia/Shanghai \
    GOMEMLIMIT=64MiB

RUN apk add --no-cache tzdata ca-certificates \
    && cp /usr/share/zoneinfo/${TZ} /etc/localtime \
    && echo "${TZ}" > /etc/timezone

WORKDIR /app
COPY --from=build /out/muxpool2api /app/muxpool2api
RUN mkdir -p /app/accounts /app/usage

# Volume persistence for credentials and usage logs
VOLUME ["/app/accounts", "/app/usage"]

EXPOSE 8790

# Alpine 自带 wget，无需 Python；URL 跟随 PORT，重映射容器端口也能正确探活。
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
  CMD wget -qO- "http://127.0.0.1:${PORT:-8790}/health" >/dev/null || exit 1

# --lan 监听 0.0.0.0 并强制 API Key；不传 --port，网关自己读 PORT 环境变量。
# exec 形式让 /app/muxpool2api 作为 PID 1，docker stop 的 SIGTERM 能触发优雅关闭。
CMD ["/app/muxpool2api", "--host", "0.0.0.0", "--lan"]
