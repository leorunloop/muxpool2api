# muxpool2api

**Go 1.27 单二进制多渠道账号池与统一 AI API 网关（内嵌 Vue 3 管理控制台）**

`muxpool2api` 将多个 AI 平台账号聚合为统一的 **OpenAI / Anthropic 兼容 API 出口**，内置账号池调度、临期积分优先消耗、代理槽隔离、多 API Key 权限分发、用量统计与本地 AI 客户端一键配置，零运行时依赖。

> [!IMPORTANT]
> **默认登录凭据**
> - **Web 控制台**：`http://127.0.0.1:8790/`
> - **默认账号**：`admin`
> - **默认密码**：`admin`
> - **修改密码**：首次登录后请在 **「设置 → 安全」** 修改，或在启动时通过 `--panel-password <新密码>` 覆盖。局域网（`--lan`）或公网暴露前务必修改默认密码。

## 核心优势

- **单二进制零依赖**：Go 1.27（`CGO_ENABLED=0`）静态编译，Vue 3 + TypeScript 控制台经 `//go:embed` 内嵌，无需 Python、Node 或外部数据库，支持 macOS / Linux / Windows / Docker / NAS / OpenWrt（低内存可配 `GOMEMLIMIT`）。
- **6 大渠道 + 全局自动池（`auto`）**：原生接入 WorkBuddy（国际版 / 国内版）、CodeArts、QuWork、Trae 与豆包工作（DoubaoWork），支持跨渠道故障切换、**临期积分优先调度**、会话亲和与错误分级冷却。
- **双协议兼容**：统一提供 OpenAI `Chat Completions`、`Responses`、`Models`、`Images`、`Videos` 与可选 Anthropic `Messages` 接口，支持流式 SSE、思维链回填与请求指纹清洗。
- **AI 客户端一键配置**：本机部署时可在 **「智能体」** 页面一键写入 **Claude Code、Codex、OpenCode、DSH、Crush、ZCode** 配置，写入前自动备份并支持还原。
- **账号隔离与静态加密**：支持每账号绑定独立 HTTP/SOCKS5 代理槽、设备指纹隔离、分组管理与凭据本地加密（AES-256-GCM）。
- **细粒度 API Key 权限**：独立 **「密钥」** 页面支持多 Key 签发、出口绑定、模型通配符白名单、账号白名单与按 Key 维度的 Token / 积分统计。

## 支持的上游渠道

| 渠道 | 接入方式 | 支持协议 | 特色能力 |
|---|---|---|---|
| **WorkBuddy 国际版** | 浏览器 OAuth | OpenAI / Anthropic | 每日活跃打卡、额度与积分扫描、媒体生成 |
| **WorkBuddy 国内版** | 浏览器 OAuth | OpenAI / Anthropic | 成长任务、加油站签到、猫猫旅行、额度监控 |
| **CodeArts** | 浏览器 OAuth | OpenAI | 进程内直连华为云、精确模型 ID 匹配、自动签到 |
| **QuWork** | 扫码 / OAuth | OpenAI | 多账号池调度、额度查询 |
| **Trae** | 凭据接入 | OpenAI | 账号池轮转、每日签到 |
| **豆包工作（DoubaoWork）** | Cookie 粘贴 / 热更新 | OpenAI / Anthropic | 工作模式模型目录、思考块转换、每日签到与额度查询 |

## 一、快速启动

### 1. 本机直接运行

从 [GitHub Releases](https://github.com/leorunloop/muxpool2api/releases) 下载对应平台二进制直接运行：

```bash
# macOS / Linux
chmod +x muxpool2api-linux-amd64
./muxpool2api-linux-amd64 --host 127.0.0.1 --port 8790

# 指定面板密码并开放局域网（自动监听 0.0.0.0 并生成高强度 API Key）
./muxpool2api-linux-amd64 --lan --panel-password "你的强密码"
```

- **Windows**：双击 `launchers/start-muxpool2api.bat`（前台日志：`start-muxpool2api-visible.bat`；局域网：`start-muxpool2api-lan.bat`）。
- **macOS / Linux 脚本**：`./launchers/start-muxpool2api.sh [端口]`、`./launchers/start-muxpool2api-lan.sh`、`./launchers/restart-muxpool2api.sh`。
- 启动后访问控制台 `http://127.0.0.1:8790/`，API 基址为 `http://127.0.0.1:8790/v1`。

### 2. Docker 部署

**一键脚本**

```bash
# 直连 GitHub
curl -fsSL https://raw.githubusercontent.com/leorunloop/muxpool2api/main/deploy/quick-deploy.sh | bash

# 国内网络 / NAS 加速
curl -fsSL https://gh-proxy.com/https://raw.githubusercontent.com/leorunloop/muxpool2api/main/deploy/quick-deploy.sh | sudo bash
```

> 公网反代场景可在管道前指定 `MUXPOOL2API_DEPLOY_MODE=public bash`，并配合 Nginx / Caddy / Cloudflare Tunnel 启用 TLS。

**Docker Compose**

```yaml
services:
  muxpool2api:
    image: ghcr.io/leorunloop/muxpool2api:latest
    container_name: muxpool2api
    restart: unless-stopped
    ports:
      - "8790:8790"
    environment:
      - HOST=0.0.0.0
      - PORT=8790
      - TZ=Asia/Shanghai
    volumes:
      - ./accounts:/app/accounts
      - ./usage:/app/usage
```

- 更新镜像：`docker compose pull && docker compose up -d`
- 本地源码构建：`docker compose -f deploy/docker-compose.build.yml up -d --build`

### 3. 从源码构建

工具链版本由根目录 `mise.toml` 固定（Go 1.27 / Node / pnpm / golangci-lint）：

```bash
mise install

# 构建前端并编译单二进制至 backend/bin/muxpool2api
make -C backend build

# 交叉编译全平台二进制至 backend/bin/
make -C backend build-all
```

## 二、客户端接入

### 1. 一键配置（本机部署）

打开控制台 **「智能体」** 页面，直接为本机已安装的 **Claude Code、Codex、OpenCode、DSH、Crush、ZCode** 写入配置；写入前自动备份，支持一键还原。

### 2. 手动配置

- **Base URL**：`http://127.0.0.1:8790/v1`（局域网替换为 `http://<局域网IP>:8790/v1`）
- **API Key**：在控制台 **「密钥」** 页面创建
- **可用模型**：请求 `GET /v1/models` 获取当前号池可用模型 ID

```bash
# OpenAI / Codex CLI
export OPENAI_BASE_URL="http://127.0.0.1:8790/v1"
export OPENAI_API_KEY="你的 API Key"

# Anthropic / Claude Code（网关端需先设置 MUXPOOL2API_ENABLE_ANTHROPIC_MESSAGES=1）
export ANTHROPIC_BASE_URL="http://127.0.0.1:8790"
export ANTHROPIC_API_KEY="你的 API Key"
```

## 三、启动参数与环境变量

同名命令行参数优先级高于环境变量，完整参数见 `muxpool2api --help`。

| 参数 / 环境变量 | 默认值 | 说明 |
|---|---|---|
| `--host` / `HOST` | `127.0.0.1` | 监听地址（`--lan` 时自动绑定 `0.0.0.0`） |
| `--port` / `PORT` | `8790` | 监听端口 |
| `--panel-password` | `admin` | 启动时设置的控制台登录密码 |
| `--api-key` / `API_KEY` | 自动生成 | 初始数据面 API Key（兼容 `MUXPOOL2API_PROXY_KEY`、`MUXPOOL2API_PROXY_API_KEY`） |
| `--accounts-dir` / `ACCOUNTS_DIR` | `accounts` | 账号与配置持久化目录 |
| `--usage-dir` / `MUXPOOL2API_PROXY_USAGE_DIR` | `usage` | 用量日志与统计缓存目录 |
| `MUXPOOL2API_ENABLE_ANTHROPIC_MESSAGES` | `0` | 设为 `1` 开启 `/v1/messages` Anthropic 协议适配 |
| `MUXPOOL2API_MAX_PAYLOAD_BYTES` | `16777216` | 单请求体上限（字节，默认 16 MB） |
| `MUXPOOL2API_TRUSTED_PROXIES` | 留空 | 可信反向代理 IP/CIDR（逗号分隔） |
| `MUXPOOL2API_CA_BUNDLE` | 留空 | 自定义根证书路径 |
| `MUXPOOL2API_FRONTEND_DIST` | 留空 | 指定外部前端目录覆盖内嵌前端 |
| `GOMEMLIMIT` | 留空 | Go 运行时软内存上限（如 OpenWrt 建议 `48MiB`、Docker `64MiB`） |

## 四、主要 API 端点

| 能力 | 方法 | 端点 | 说明 |
|---|---|---|---|
| 聊天补全 | `POST` | `/v1/chat/completions` | OpenAI 聊天接口（流式 SSE / 思维链回填） |
| 交互式响应 | `POST` | `/v1/responses` | OpenAI Responses 接口 |
| Anthropic 消息 | `POST` | `/v1/messages` | Anthropic Messages 接口（需开启环境变量） |
| 模型目录 | `GET` | `/v1/models` | 当前可用模型列表（支持 `?realm=` 按渠道筛选） |
| 图像生成 | `POST` | `/v1/images/generations` | 文生图 / 图生图（需在设置中开启媒体模块） |
| 视频生成 | `POST` | `/v1/videos` | 异步生视频任务提交与排队调度 |
| 视频状态 / 下载 | `GET` | `/v1/videos/<id>` / `/content` | 查询进度与下载 MP4 产物 |
| 健康检查 | `GET` | `/health` | 网关运行状态与可用账号概况 |

## 五、开发与测试

```bash
# 后端
make -C backend lint
make -C backend test
make -C backend smoke

# 前端
cd frontend
pnpm install
pnpm dev         # 默认 5173，可通过 VITE_API_TARGET 指向后端（默认 127.0.0.1:18080）
pnpm typecheck
pnpm lint
pnpm test
pnpm build
```

## 六、相关文档与免责声明

- 变更记录：[`docs/CHANGELOG.md`](docs/CHANGELOG.md)
- 上游 `400 / 11-128` 排查：[`docs/TROUBLESHOOTING-11-128.md`](docs/TROUBLESHOOTING-11-128.md)
- 贡献指南：[`.github/CONTRIBUTING.md`](.github/CONTRIBUTING.md)

本项目仅用于协议学习、研究与个人开发测试，不提供任何商业服务或可用性担保。因使用非官方客户端产生的账号风控、限制或封禁由使用者自行承担，请勿使用主账号或进行商业转售。
