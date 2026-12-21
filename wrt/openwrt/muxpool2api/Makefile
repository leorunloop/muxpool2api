#
# muxpool2api · OpenWrt 版（Go 单二进制，内嵌 Vue 3 前端，零 Python 运行时）
#
# 与旧版（纯 Python + PKGARCH:=all）不同，本包打包的是**架构相关的 Go 静态
# 二进制** /usr/bin/muxpool2api，因此沿用 OpenWrt 默认的 PKGARCH（目标架构），
# 每个架构各打一份包。
#
# 在 OpenWrt SDK 里构建：
#   sh wrt/openwrt/build-apk.sh <SDK 目录> [应用源码目录]
# 或手动：
#   cp -R wrt/openwrt/muxpool2api <SDK>/package/
#   cd <SDK> && make package/muxpool2api/compile V=s
#
# 二进制不在这里编译：build-apk.sh / build-ipk.sh 会用 Go 交叉编译出目标架构
# 的静态二进制，连同 init.d / uci 配置 / 预热脚本一起放进 files/。Build/Prepare
# 只做拷贝。若 files/usr/bin/muxpool2api 不存在直接报错，避免打出一个空包。
#
# PKG_VERSION 与 backend/internal/updater/version.go 的 `var Version` 必须一致：
# build-apk.sh / build-ipk.sh 会在打包前比对，release 工作流的 version job 也会
# 比对，对不上就拒绝出包（宁可不发，也不发一个版本号不对的包）。
#
include $(TOPDIR)/rules.mk

PKG_NAME:=muxpool2api
PKG_VERSION:=1.0.0
PKG_RELEASE:=1

PKG_LICENSE:=MIT
PKG_MAINTAINER:=leorunloop

PKG_BUILD_DIR:=$(BUILD_DIR)/$(PKG_NAME)-$(PKG_VERSION)

include $(INCLUDE_DIR)/package.mk

define Package/muxpool2api
  SECTION:=net
  CATEGORY:=Network
  TITLE:=muxpool2api multi-account gateway (Go single binary)
  URL:=https://github.com/leorunloop/muxpool2api
  DEPENDS:=+ca-bundle
endef

define Package/muxpool2api/description
  把腾讯 WorkBuddy（国际版 workbuddy.ai / 国内版 codebuddy.cn）包装成
  OpenAI 兼容 API 的多账号网关：/v1/chat/completions 与 /v1/responses，
  自带看板（8790 端口）做账号管理、用量统计、定价估算与每日自动任务。

  Go 1.27 单二进制实现（内嵌 Vue 3 前端，CGO_ENABLED=0 静态编译），
  不再依赖任何 Python 运行时；仅依赖系统 CA 证书包（+ca-bundle）用于
  上游 HTTPS 校验。程序文件在 /usr/bin/muxpool2api 一个文件即可运行。

  安装后不会自动启动服务，启用方法：
    1) uci set muxpool2api.main.panel_password='你的面板密码'
       uci commit muxpool2api
    2) /etc/init.d/muxpool2api enable && /etc/init.d/muxpool2api start
    3) 浏览器打开 http://<路由器IP>:8790/ 登录，点「添加账号 (OAuth)」授权

  配置 /etc/config/muxpool2api（含面板密码与可选固定 API Key，权限 600）；
  账号凭据与用量 /etc/muxpool2api/（已加入 sysupgrade 保留列表）。
  升级只替换 /usr/bin/muxpool2api，配置与账号不受影响。

  升级走包管理器（opkg install / apk add），包内不含任何自更新逻辑。
endef

define Build/Prepare
	@test -f $(CURDIR)/files/usr/bin/muxpool2api || { \
		echo "错误: 缺少 files/usr/bin/muxpool2api，请先运行 wrt/openwrt/build-apk.sh / build-ipk.sh 生成目标架构二进制" >&2; \
		exit 1; }
	rm -rf $(PKG_BUILD_DIR)
	mkdir -p $(PKG_BUILD_DIR)
	$(CP) $(CURDIR)/files/. $(PKG_BUILD_DIR)/
endef

define Build/Compile
endef

define Package/muxpool2api/install
	$(INSTALL_DIR) $(1)/usr/bin
	$(INSTALL_BIN) $(PKG_BUILD_DIR)/usr/bin/muxpool2api $(1)/usr/bin/muxpool2api
	$(INSTALL_DIR) $(1)/etc/init.d
	$(INSTALL_BIN) $(PKG_BUILD_DIR)/etc/init.d/muxpool2api $(1)/etc/init.d/muxpool2api
	$(INSTALL_DIR) $(1)/etc/config
	$(INSTALL_CONF) $(PKG_BUILD_DIR)/etc/config/muxpool2api $(1)/etc/config/muxpool2api
	if [ -f $(PKG_BUILD_DIR)/usr/bin/muxpool2api-warm ]; then \
		$(INSTALL_BIN) $(PKG_BUILD_DIR)/usr/bin/muxpool2api-warm $(1)/usr/bin/muxpool2api-warm; \
	fi
endef

# 配置文件（升级时按 conffile 处理：写进 /lib/apk/packages/muxpool2api.conffiles）
define Package/muxpool2api/conffiles
/etc/config/muxpool2api
endef

# 安装后置脚本：准备数据目录、加入 sysupgrade 保留列表、收紧配置权限、
# 装面板缓存预热的 cron。首次安装不自动启用/启动服务（default_postinst 会先
# enable+start，这里显式撤销），升级时不动现状。
define Package/muxpool2api/postinst
#!/bin/sh
[ -n "$${IPKG_INSTROOT}" ] || {
	mkdir -p /etc/muxpool2api/accounts /etc/muxpool2api/usage
	chmod 700 /etc/muxpool2api /etc/muxpool2api/accounts
	[ -f /etc/config/muxpool2api ] && chmod 600 /etc/config/muxpool2api
	grep -q '^/etc/muxpool2api$$' /etc/sysupgrade.conf 2>/dev/null || \
		echo '/etc/muxpool2api' >> /etc/sysupgrade.conf
	# 缓存预热：每 2 分钟把面板的贵接口先跑一遍（命中不延长 TTL，所以预热间隔
	# 必须显著小于 TTL）。uci main.warm=0 可关。预热脚本为纯 shell + wget。
	mkdir -p /etc/crontabs
	sed -i '/muxpool2api-warm/d' /etc/crontabs/root 2>/dev/null
	echo '*/2 * * * * /usr/bin/muxpool2api-warm --quiet' >> /etc/crontabs/root
	/etc/init.d/cron restart >/dev/null 2>&1 || true
	[ "$${PKG_UPGRADE}" = "1" ] || {
		/etc/init.d/muxpool2api disable >/dev/null 2>&1
		/etc/init.d/muxpool2api stop >/dev/null 2>&1
	}
}
endef

# 卸载后置脚本：清程序与预热 cron。/etc/muxpool2api（账号/用量）与
# /etc/config/muxpool2api 是用户数据，保留。
define Package/muxpool2api/postrm
#!/bin/sh
[ -n "$${IPKG_INSTROOT}" ] || {
	rm -f /usr/bin/muxpool2api /usr/bin/muxpool2api-warm
	sed -i '/muxpool2api-warm/d' /etc/crontabs/root 2>/dev/null
	/etc/init.d/cron restart >/dev/null 2>&1 || true
}
endef

$(eval $(call BuildPackage,muxpool2api))
