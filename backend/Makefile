# muxpool2api Go 后端构建入口。
# 所有目标统一通过根目录 mise.toml 锁定的工具链执行，例如：
#   mise exec -- make test
#
# 单二进制交付：后端通过 //go:embed 内嵌 Vue 3 前端产物，因此凡是「出二进制」
# 的目标（build / build-all / release-build）都会先跑 sync-webui 把
# frontend/dist 同步进 webui/dist，再执行 go build。运行期仍可用
# MUXPOOL2API_FRONTEND_DIST 指向外部目录覆盖内嵌资源。
GO ?= go
GOLANGCI_LINT ?= golangci-lint
BINARY := muxpool2api
BIN_DIR := bin
DIST_DIR := dist

# 版本号唯一真源：internal/updater/version.go 的 `var Version = "x.y.z"`。
# 发版时 `make release-build VERSION=x.y.z` 会把同一个值注入 -X，保证 /updates
# 上报版本与 tag 严格一致；不传时沿用源码里的版本（本地开发 / 测试）。
VERSION ?= $(shell sed -n 's/^var Version = "\(.*\)"$$/\1/p' internal/updater/version.go)

# 基础剥离参数；VERSION 非空时追加 -X 注入版本号。
LDFLAGS := -s -w
ifneq ($(strip $(VERSION)),)
LDFLAGS += -X muxpool2api/backend/internal/updater.Version=$(VERSION)
endif

# 前端构建：从仓库根的 frontend/ 生产构建，再同步进 webui/dist 供 //go:embed。
FRONTEND_DIR ?= ../frontend
FRONTEND_DIST := $(FRONTEND_DIR)/dist
WEBUI_DIST := webui/dist
PNPM ?= pnpm

# 联调默认端口 18080 与隔离数据目录；端口被占用时可用
# `make dev DEV_PORT=18091` 临时覆盖，避免动别人的实例。
DEV_HOST ?= 127.0.0.1
DEV_PORT ?= 18080
DEV_DATA_DIR ?= /tmp/muxpool2api-dev-data

# 交叉编译目标矩阵：常规服务器 + ARM OpenWrt + Windows 桌面。
PLATFORMS ?= darwin/arm64 darwin/amd64 linux/amd64 linux/arm64 windows/amd64

.PHONY: test lint build-webui sync-webui build build-all release-build dev smoke clean

## test: 单元测试（强制竞态检测；不依赖前端产物，内嵌占位 .gitkeep 即可编译）
test:
	$(GO) test -race -count=1 ./...

## lint: 静态检查（gofmt + go vet + golangci-lint v2）
lint:
	@out="$$(gofmt -l internal cmd)"; \
	 if [ -n "$$out" ]; then echo "gofmt 需要格式化: $$out"; exit 1; fi
	$(GO) vet ./...
	$(GOLANGCI_LINT) run ./...

## build-webui: 生产构建 frontend/dist（需要 node + pnpm，由 mise 保证）
build-webui:
	@if [ ! -d "$(FRONTEND_DIR)" ]; then \
		echo "找不到前端目录 $(FRONTEND_DIR)，请从仓库根或 backend/ 下运行"; exit 1; \
	fi
	cd $(FRONTEND_DIR) && $(PNPM) install --frozen-lockfile && $(PNPM) build

## sync-webui: 构建前端并把 frontend/dist/* 同步进 webui/dist（保留 .gitkeep）
sync-webui:
	@$(MAKE) --no-print-directory build-webui
	@if [ ! -f "$(FRONTEND_DIST)/index.html" ]; then \
		echo "前端构建产物缺失: $(FRONTEND_DIST)/index.html"; exit 1; \
	fi
	@mkdir -p $(WEBUI_DIST)
	@find $(WEBUI_DIST) -mindepth 1 ! -name '.gitkeep' -delete
	@cp -R $(FRONTEND_DIST)/. $(WEBUI_DIST)/
	@touch $(WEBUI_DIST)/.gitkeep
	@echo "已同步前端产物到 $(WEBUI_DIST)（内嵌版本 $(VERSION)）"

## build: 本机静态二进制（先内嵌前端）
build: sync-webui
	@mkdir -p $(BIN_DIR)
	@echo "==> 编译本机二进制（VERSION=$(VERSION)）"
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags="$(LDFLAGS)" -o $(BIN_DIR)/$(BINARY) ./cmd/muxpool2api

## build-all: 交叉编译全平台静态二进制到 dist/（先内嵌前端）
build-all: sync-webui
	@mkdir -p $(DIST_DIR)
	@set -e; for platform in $(PLATFORMS); do \
		os=$${platform%/*}; \
		arch=$${platform#*/}; \
		ext=""; \
		if [ "$$os" = "windows" ]; then ext=".exe"; fi; \
		echo "==> 编译 $$os/$$arch"; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch $(GO) build -trimpath -ldflags="$(LDFLAGS)" \
			-o $(DIST_DIR)/$(BINARY)-$$os-$$arch$$ext ./cmd/muxpool2api; \
	done
	@ls -lh $(DIST_DIR)

## release-build: 发版用（必须显式传 VERSION，例如 make release-build VERSION=1.0.0）
## 校验 VERSION 与源码 / OpenWrt PKG_VERSION 一致后，内嵌前端并交叉编译全平台。
release-build:
	@if [ -z "$(strip $(VERSION))" ]; then echo "release-build 需要显式 VERSION=x.y.z"; exit 1; fi
	@SRC=$$(sed -n 's/^var Version = "\(.*\)"$$/\1/p' internal/updater/version.go); \
	 PKGV=$$(sed -n 's/^PKG_VERSION:=//p' ../wrt/openwrt/muxpool2api/Makefile | head -n1); \
	 if [ "$$SRC" != "$(VERSION)" ]; then echo "VERSION=$(VERSION) 与 version.go($$SRC) 不一致"; exit 1; fi; \
	 if [ "$$PKGV" != "$(VERSION)" ]; then echo "VERSION=$(VERSION) 与 OpenWrt PKG_VERSION($$PKGV) 不一致"; exit 1; fi; \
	 echo "版本校验通过: $(VERSION)"
	@$(MAKE) --no-print-directory build-all VERSION=$(VERSION)

## dev: 隔离数据目录 + 隔离端口启动（绝不使用 8790 或仓库真实数据）
dev:
	@mkdir -p $(DEV_DATA_DIR)/accounts $(DEV_DATA_DIR)/usage
	$(GO) run ./cmd/muxpool2api \
		--host $(DEV_HOST) \
		--port $(DEV_PORT) \
		--accounts-dir $(DEV_DATA_DIR)/accounts \
		--usage-dir $(DEV_DATA_DIR)/usage

## smoke: 编译带内嵌前端单二进制，在 /tmp 隔离目录与 18234 端口做端到端冒烟
smoke: build
	@set -e; D=/tmp/muxpool2api-dev-data/m5-smoke; rm -rf "$$D"; mkdir -p "$$D/accounts" "$$D/usage"; \
	 ./$(BIN_DIR)/$(BINARY) --host 127.0.0.1 --port 18234 --accounts-dir "$$D/accounts" --usage-dir "$$D/usage" >"$$D/log" 2>&1 & \
	 PID=$$!; trap 'kill $$PID 2>/dev/null || true' EXIT; \
	 ok=0; for i in $$(seq 1 40); do if curl -fsS -o /dev/null http://127.0.0.1:18234/health 2>/dev/null; then ok=1; break; fi; sleep 0.5; done; \
	 if [ "$$ok" != 1 ]; then echo "启动失败"; cat "$$D/log"; exit 1; fi; \
	 BASE="http://127.0.0.1:18234"; \
	 for p in / /health /v1/models; do \
	   code=$$(curl -s -o /dev/null -w '%{http_code}' "$$BASE$$p"); echo "  $$code $$p"; \
	   if [ "$$code" != 200 ]; then echo "冒烟失败: $$p -> $$code"; cat "$$D/log"; exit 1; fi; \
	 done; \
	 TOKEN=$$(curl -fsS -X POST "$$BASE/panel/login" -H 'Content-Type: application/json' -d '{"password":"admin"}' | sed -n 's/.*"token":"\([^"]*\)".*/\1/p'); \
	 if [ -z "$$TOKEN" ]; then echo "冒烟失败: /panel/login 未返回 token"; cat "$$D/log"; exit 1; fi; \
	 echo "  200 POST /panel/login"; \
	 for p in /usage /tasks /agents/available /updates; do \
	   code=$$(curl -s -o /dev/null -w '%{http_code}' -H "X-Panel-Token: $$TOKEN" "$$BASE$$p"); echo "  $$code $$p"; \
	   if [ "$$code" != 200 ]; then echo "冒烟失败: $$p -> $$code"; cat "$$D/log"; exit 1; fi; \
	 done; \
	 code=$$(curl -s -o /dev/null -w '%{http_code}' -X POST -H "X-Panel-Token: $$TOKEN" "$$BASE/shutdown"); echo "  $$code POST /shutdown"; \
	 if [ "$$code" != 200 ]; then echo "冒烟失败: POST /shutdown -> $$code"; cat "$$D/log"; exit 1; fi; \
	 wait $$PID 2>/dev/null || true; echo "smoke ok"

## clean: 清理构建产物（含同步进 webui/dist 的前端产物，保留 .gitkeep）
clean:
	rm -rf $(BIN_DIR) $(DIST_DIR)
	@find $(WEBUI_DIST) -mindepth 1 ! -name '.gitkeep' -delete 2>/dev/null || true
