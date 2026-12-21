#!/bin/sh
# ============================================================================
# 一条命令构建 muxpool2api 的 .apk 安装包（OpenWrt 25.12+ / apk）
#
# 用法：
#   sh wrt/openwrt/build-apk.sh <SDK 目录> [应用源码目录] [--goarch <GOARCH>]
#
#   <SDK 目录>      OpenWrt 25.12.x SDK（例：openwrt-sdk-25.12.2-x86-64_gcc-14.3.0_musl.Linux-x86_64）
#   [应用源码目录]  仓库根（含 backend/、frontend/），可选，默认本仓库检出。
#   --goarch        强制 GOARCH；默认从 SDK 的目标架构推导。
#
# 做的事（M5 起为 Go 单二进制包）：
#   1) 校验 backend/internal/updater/version.go 与 Makefile 的 PKG_VERSION 一致
#   2) 确保 frontend 已构建并同步进 backend/webui/dist（go:embed）
#   3) 交叉编译 Go 静态二进制（CGO_ENABLED=0），放到
#      wrt/openwrt/muxpool2api/files/usr/bin/muxpool2api（Makefile Build/Prepare 直接拷）
#   4) 把 wrt/openwrt/muxpool2api 拷进 SDK/package/
#   5) make package/muxpool2api/compile（-j1，低配机器/容器上更稳）
#   6) 产物拷到 wrt/apk/muxpool2api-<版本>-r<发布号>.apk 并打印 sha256
#
# 注意：构建机必须是 glibc 的 x86_64 Linux（SDK 自带宿主工具是 glibc 二进制），
# 且需 Go 1.27 工具链（CI 用 mise 提供）。CI 用 ubuntu-latest。
# ============================================================================
set -e

SDK=""
APP_SRC=""
GOARCH_OVERRIDE=""
while [ $# -gt 0 ]; do
	case "$1" in
		--goarch)  [ -n "${2:-}" ] || { echo "错误: --goarch 需要参数" >&2; exit 1; }; GOARCH_OVERRIDE="$2"; shift 2 ;;
		--goarch=*) GOARCH_OVERRIDE="${1#--goarch=}"; shift ;;
		-*) echo "错误: 未知参数 $1" >&2; exit 1 ;;
		*)
			if [ -z "$SDK" ]; then SDK="$1"; elif [ -z "$APP_SRC" ]; then APP_SRC="$1"; else
				echo "错误: 多余参数 $1" >&2; exit 1; fi
			shift ;;
	esac
done
[ -n "$SDK" ] || { echo "用法: $0 <OpenWrt SDK 目录> [应用源码目录] [--goarch <GOARCH>]"; exit 1; }
[ -f "$SDK/rules.mk" ] || { echo "错误: $SDK 不像 OpenWrt SDK 目录（找不到 rules.mk）"; exit 1; }

REPO="$(cd "$(dirname "$0")/.." && pwd)"
ROOT="$(cd "$REPO/.." && pwd)"
GO="${GO:-go}"
command -v "$GO" >/dev/null 2>&1 || { echo "错误: 找不到 Go 工具链（$GO）"; exit 1; }

mk_var() { sed -n "s/^[[:space:]]*$2:=[[:space:]]*//p" "$1" | sed -n 1p; }

arch_to_goarch() {
	case "$1" in
		x86_64|amd64)            echo amd64 ;;
		aarch64*|arm64*)         echo arm64 ;;
		arm_*|armv7*|armv6*|arm) echo arm ;;
		i386|i686|x86|386)       echo 386 ;;
		mipsel*|mips*el*)        echo mipsle ;;
		mips*)                   echo mips ;;
		riscv64*)                echo riscv64 ;;
		*)                       echo "" ;;
	esac
}

# ---- 1. 校验版本 ------------------------------------------------------------
echo "==> 1/6 校验版本"
if [ -z "$APP_SRC" ]; then APP_SRC="$ROOT"; echo "    未指定应用源码目录，按仓库检出取: $APP_SRC"; fi
[ -f "$APP_SRC/backend/cmd/muxpool2api/main.go" ] || {
	echo "错误: $APP_SRC 里没有 backend/cmd/muxpool2api/main.go" >&2; exit 1; }
DETECTED_VER="$(sed -n 's/^var Version = "\(.*\)"$/\1/p' "$APP_SRC/backend/internal/updater/version.go" | head -n1)"
MAKE_VER="$(mk_var "$REPO/openwrt/muxpool2api/Makefile" PKG_VERSION)"
PKG_REL="$(mk_var "$REPO/openwrt/muxpool2api/Makefile" PKG_RELEASE)"
echo "    源码版本: ${DETECTED_VER:-未知}    Makefile: $MAKE_VER-r${PKG_REL:-?}"
[ -n "$DETECTED_VER" ] || { echo "错误: 解析不出 var Version" >&2; exit 1; }
[ "$DETECTED_VER" = "$MAKE_VER" ] || {
	echo "错误: 源码版本（$DETECTED_VER）与 Makefile PKG_VERSION（${MAKE_VER:-未知}）不一致。" >&2
	echo "      请把 wrt/openwrt/muxpool2api/Makefile 的 PKG_VERSION 改成 $DETECTED_VER。" >&2
	exit 1
}

# ---- 2. 目标架构 -> GOARCH --------------------------------------------------
echo "==> 2/6 确定目标架构"
ARCH_PKGS=""
if [ -f "$SDK/.config" ]; then
	ARCH_PKGS="$(sed -n 's/^CONFIG_TARGET_ARCH_PACKAGES="\(.*\)"$/\1/p' "$SDK/.config" | head -n1)"
else
	# 未 defconfig 时先从 SDK 目录名猜一个（x86-64 / aarch64 / arm 等）
	case "$(basename "$SDK")" in
		*x86-64*|*x86_64*) ARCH_PKGS=x86_64 ;;
		*aarch64*|*arm64*) ARCH_PKGS=aarch64_generic ;;
		*arm*)             ARCH_PKGS=arm_cortex-a7 ;;
	esac
fi
GOARCH="${GOARCH_OVERRIDE:-$(arch_to_goarch "$ARCH_PKGS")}"
[ -n "$GOARCH" ] || { echo "错误: 无法推导 GOARCH（ARCH_PACKAGES='$ARCH_PKGS'），请用 --goarch 指定" >&2; exit 1; }
GOARM=""; case "$GOARCH" in arm) GOARM=7 ;; esac
echo "    ARCH_PACKAGES='${ARCH_PKGS:-?}' -> GOARCH=$GOARCH ${GOARM:+GOARM=$GOARM}"

# ---- 3. 确保内嵌前端产物 ----------------------------------------------------
echo "==> 3/6 准备内嵌前端产物"
WEBUI_DIST="$APP_SRC/backend/webui/dist"
if [ ! -f "$WEBUI_DIST/index.html" ]; then
	echo "    backend/webui/dist 缺少前端产物，尝试 make -C backend sync-webui 构建..."
	if command -v make >/dev/null 2>&1; then
		make -C "$APP_SRC/backend" sync-webui
	else
		echo "错误: 需要先构建前端（make -C backend sync-webui）" >&2; exit 1
	fi
fi
[ -f "$WEBUI_DIST/index.html" ] || { echo "错误: 前端产物未就绪: $WEBUI_DIST/index.html" >&2; exit 1; }

# ---- 4. 交叉编译到包目录 ----------------------------------------------------
echo "==> 4/6 交叉编译 Go 静态二进制"
STAGE="$REPO/openwrt/muxpool2api/files/usr/bin"
mkdir -p "$STAGE"
if [ -n "$GOARM" ]; then
	( cd "$APP_SRC/backend" && CGO_ENABLED=0 GOOS=linux GOARCH="$GOARCH" GOARM="$GOARM" \
		"$GO" build -trimpath -ldflags="-s -w -X muxpool2api/backend/internal/updater.Version=$DETECTED_VER" \
		-o "$STAGE/muxpool2api" ./cmd/muxpool2api )
else
	( cd "$APP_SRC/backend" && CGO_ENABLED=0 GOOS=linux GOARCH="$GOARCH" \
		"$GO" build -trimpath -ldflags="-s -w -X muxpool2api/backend/internal/updater.Version=$DETECTED_VER" \
		-o "$STAGE/muxpool2api" ./cmd/muxpool2api )
fi
chmod 0755 "$STAGE/muxpool2api"
echo "    $(du -h "$STAGE/muxpool2api" | cut -f1) 的 ELF -> files/usr/bin/muxpool2api"

# ---- 5. 拷进 SDK 并编译 -----------------------------------------------------
echo "==> 5/6 拷进 SDK 并编译"
rm -rf "$SDK/package/muxpool2api"
cp -R "$REPO/openwrt/muxpool2api" "$SDK/package/muxpool2api"
cd "$SDK"
[ -f .config ] || make defconfig
make -j1 package/muxpool2api/compile V=s

# ---- 6. 收集产物 ------------------------------------------------------------
echo "==> 6/6 收集产物到 $REPO/apk/"
mkdir -p "$REPO/apk"
OUT_APK="$(find "$SDK/bin" -name 'muxpool2api-*.apk' | head -n1)"
[ -n "$OUT_APK" ] || { echo "错误: 没找到 muxpool2api 的 .apk 产物"; exit 1; }
OUT_NAME="muxpool2api-${DETECTED_VER}-r${PKG_REL}.apk"
cp "$OUT_APK" "$REPO/apk/$OUT_NAME"
echo "    $OUT_APK"
echo "    -> apk/$OUT_NAME"

echo "==> 完成"
sha256sum "$REPO/apk/$OUT_NAME"
