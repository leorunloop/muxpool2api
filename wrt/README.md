# wrt/ — OpenWrt 打包配方

这里放 muxpool2api 的 OpenWrt 安装包配方。配方本身来自
#190 引用的
`aodianjun/muxpool2api/wrt/`，逐项审计后并入本仓库，**只保留打包与运行
需要的东西**（审计结论见文末）。

> **M5 起后端是 Go 1.27 单一静态二进制，前端已内嵌，OpenWrt 包不再携带任何
> Python 运行时或 `python3-*` 依赖。**

## 内容

```
wrt/
├── README.md                      # 本文件
└── openwrt/
    ├── build-ipk.sh               # 打包 .ipk（opkg 系，OpenWrt <= 24.10），不需要 SDK
    ├── build-apk.sh               # 打包 .apk（apk-tools 3，OpenWrt 25.x），需要 OpenWrt SDK
    └── muxpool2api/
        ├── Makefile               # 包定义（PKG_VERSION / PKG_RELEASE / 依赖 / postinst ...）
        └── files/                 # init.d、uci 配置、单二进制、面板缓存预热脚本
```

两种包的内容一致：`/usr/bin/muxpool2api`（Go 静态二进制，前端内嵌）+
`/etc/init.d/muxpool2api` + `/etc/config/muxpool2api` + `/usr/bin/muxpool2api-warm`（纯
POSIX shell / curl，不含 Python）。

| 产物 | 适用系统 | 安装方式 |
| --- | --- | --- |
| `muxpool2api_<版本>-<发布号>_<架构>.ipk` | opkg 系（OpenWrt 24.10 及更早） | `opkg install <文件>` |
| `muxpool2api-<版本>-r<发布号>.apk` | apk-tools 3（OpenWrt 25.x） | `apk add --allow-untrusted <文件>`（未签名时） |

依赖：两套系统都只需 `+ca-bundle`（TLS 根证书），**无 Python 依赖**。二进制按
目标架构静态编译（`CGO_ENABLED=0`），常见架构：`x86_64`/`amd64`、
`aarch64_cortex-a53`/`arm64`、`arm_cortex-a7`/`arm`，以及 `mips*`、`riscv64` 等。

## 与 release 工作流的关系

`.github/workflows/release.yml` 在 `v*` tag 上跑：先校验「`backend/internal/updater/version.go`
的 `var Version` == `wrt/openwrt/muxpool2api/Makefile` 的 `PKG_VERSION` == tag」三源一致、
且标签提交在 `main` 上，然后构建 5 平台单二进制（darwin/arm64、darwin/amd64、
linux/amd64、linux/arm64、windows/amd64）+ 多架构 `.ipk`，生成 `SHA256SUMS`，
最后创建/更新 **Draft Release**（永不自动 publish）。

本目录的 `build-ipk.sh` / `build-apk.sh` 就是其中的 OpenWrt 打包步骤，工作流
不重复实现打包逻辑。脚本不再从网络拉源码：`--app-src` 不给时默认用当前仓库检出。

## 本地构建

```sh
# .ipk：任意 POSIX sh + go（交叉编译，无需 SDK）
sh wrt/openwrt/build-ipk.sh --arch aarch64_cortex-a53 --goarch arm64   # 产物在 wrt/ipk/

# .apk：需要 OpenWrt 25.x 对应架构 SDK（glibc 宿主机）
sh wrt/openwrt/build-apk.sh <SDK 目录> "$PWD"                          # 产物在 wrt/apk/
```

两个脚本在打包前会自动确认内嵌前端产物存在（缺失时 `make -C backend sync-webui`）。

## 升级版本

先改 `backend/internal/updater/version.go` 的 `var Version`，再同步
`wrt/openwrt/muxpool2api/Makefile` 的 `PKG_VERSION`（需要时 `PKG_RELEASE`）。两个
打包脚本都会比对两者，`release.yml` 的 version job 还会把 tag 一起比对，三者
任一不一致就拒绝出包——宁可不发，也不发一个版本号对不上的包。

## 数据目录与持久化

- 程序文件是 `/usr/bin/muxpool2api`（单二进制），升级时整体替换；`muxpool2api-warm`
  也在 `/usr/bin/`；
- 账号凭据与用量在 `/etc/muxpool2api/`（`postinst` 会把它加进
  `/etc/sysupgrade.conf`，系统升级不丢）；
- 配置在 `/etc/config/muxpool2api`（`conffiles`，权限 600）；
- 首次安装不自动启用服务：`uci set muxpool2api.main.panel_password='...'`、
  `uci commit`，再 `enable` + `start`。

`postinst` 只装一条 cron：`muxpool2api-warm` 每 2 分钟预热面板的统计缓存
（`uci main.warm=0` 可关），服务每次启动后也会在后台先预热一轮。init.d 默认
注入 `GOMEMLIMIT=48MiB`，把 `MUXPOOL2API_STATS_TTL` 默认调到 900 秒，配合预热器让面板
点开即出数；这些默认值是配套的，改一个要一起看。

## 审计结论（相对 #190 的参考配方）

保留：`.ipk`/`.apk` 两个打包脚本、包 Makefile、init.d、uci 配置、缓存预热脚本，
以及 `.ipk` 的可复现构建约定（GNU tar + `SOURCE_DATE_EPOCH`，同一份源码逐字节相同）。

去掉：

- **全部 `python3-*` 依赖与 Python 运行时**：改为打包架构对应的 Go 静态二进制
  `/usr/bin/muxpool2api`；`muxpool2api-warm` 改为纯 POSIX shell + curl/uclient-fetch/wget。
- **`files/usr/bin/muxpool2api-update` 及其 cron / `auto_update` 选项**：那是
  fork 自带的 GitHub 自更新器，属于 #190 里的 fork 专属自动化，本 issue 明确
  不引入；OpenWrt 安装本来就走包管理器升级（#29 也把包管理器安装排除在自更新
  之外）。去掉后 `postrm` 只清 `/usr/bin/muxpool2api` 与 `muxpool2api-warm`。
- **`wrt/ci/activate-workflows.py` 与 `wrt-sync-upstream.yml`**：fork 用来把
  工作流塞进 `.github/workflows/` 和每天 merge 上游的机制，与本仓库无关。
- **`PIN_SHA` / `PIN_VER` 钉死上游 commit**：配方进入上游仓库后，"从 GitHub 拉
  另一个 commit 的上游源码"没有意义，版本改为直接取自当前检出的
  `backend/internal/updater/version.go`。
- `PKG_MAINTAINER` 由 `aodianjun` 改回仓库维护者。
