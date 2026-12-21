#!/bin/sh
# ============================================================================
# muxpool2api · OpenWrt 版 —— .ipk 打包脚本（opkg 系，OpenWrt <= 24.10）
#
# 用法：
#   sh wrt/openwrt/build-ipk.sh [--arch <目标架构>] [--goarch <GOARCH>] [--app-src <目录>]
#
# 产物（写到 wrt/ipk/ 目录）：
#   wrt/ipk/muxpool2api_<版本>-<发布号>_<架构>.ipk
#
# 与旧版（纯 Python + Architecture: all）不同，M5 起本包内是**架构相关的 Go
# 静态二进制**（内嵌 Vue 3 前端，CGO_ENABLED=0），因此：
#   * 必须为每个目标架构各交叉编译、各打一份包；Architecture 字段取 --arch
#     （默认 x86_64），GOARCH 由它推导（aarch64*→arm64、x86_64→amd64、
#     armv7*→arm 等，可用 --goarch 强制覆盖）。
#   * 包内不再有 /usr/lib/muxpool2api 下的 py 源码与前端目录：只有一个
#     /usr/bin/muxpool2api。运行期零 Python 依赖，仅 Depends: ca-bundle。
#
# 依赖（构建主机，不是路由器）：
#   POSIX sh + Go 1.27 工具链 +（可选）make/pnpm（自动构建前端）。
#   python3 仅用于 ipk 的 tar/gzip 封装（标准库），不是运行期依赖。
#
# 版本号唯一真源：backend/internal/updater/version.go 的 `var Version`，
# 必须与 wrt/openwrt/muxpool2api/Makefile 的 PKG_VERSION 一致，否则拒绝打包。
#
# 包格式（与 OpenWrt 官方 scripts/ipkg-build 的输出一致，别自创）：
#   gzip( tar( ./debian-binary  ./data.tar.gz  ./control.tar.gz ) )
#   * uid/gid=0、uname/gname 为空、按文件名排序、mtime 取 SOURCE_DATE_EPOCH。
#   * control.tar.gz 放 ./control ./conffiles ./postinst ./prerm ./postrm。
#
# 幂等：同一份源码 + 同一个 SOURCE_DATE_EPOCH 得到逐字节相同的包。
# ============================================================================
set -e

usage() {
	cat <<'EOF'
用法: sh wrt/openwrt/build-ipk.sh [--arch <架构>] [--goarch <GOARCH>] [--app-src <目录>]

  --arch <arch>    OpenWrt 目标架构，写进 control 与产物文件名（默认 x86_64）。
                   例如 aarch64_cortex-a53 / aarch64_generic / arm_cortex-a7 /
                   x86_64 / mipsel_24kc。GOARCH 由它自动推导。
  --goarch <GOARCH> 强制指定 Go 的 GOARCH（amd64/arm64/arm/386/mipsle/mips/riscv64）。
  --app-src <目录>  仓库根（含 backend/、frontend/），默认本仓库检出。
  -h, --help        显示本帮助

产物: wrt/ipk/muxpool2api_<版本>-<发布号>_<架构>.ipk
EOF
}

ARCH=x86_64
GOARCH_OVERRIDE=""
APP_SRC=""
while [ $# -gt 0 ]; do
	case "$1" in
		--arch)    [ -n "${2:-}" ] || { echo "错误: --arch 需要一个参数" >&2; exit 1; }; ARCH="$2"; shift 2 ;;
		--arch=*)  ARCH="${1#--arch=}"; shift ;;
		--goarch)  [ -n "${2:-}" ] || { echo "错误: --goarch 需要一个参数" >&2; exit 1; }; GOARCH_OVERRIDE="$2"; shift 2 ;;
		--goarch=*) GOARCH_OVERRIDE="${1#--goarch=}"; shift ;;
		--app-src) [ -n "${2:-}" ] || { echo "错误: --app-src 需要一个参数" >&2; exit 1; }; APP_SRC="$2"; shift 2 ;;
		--app-src=*) APP_SRC="${1#--app-src=}"; shift ;;
		-h|--help) usage; exit 0 ;;
		*) echo "错误: 未知参数 '$1'" >&2; usage >&2; exit 1 ;;
	esac
done

case "$ARCH" in
	''|*[!A-Za-z0-9_.+-]*)
		echo "错误: 非法的架构名 '$ARCH'（只允许字母、数字与 _ . + -）" >&2; exit 1 ;;
esac

# --arch -> GOARCH 推导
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
GOARCH="${GOARCH_OVERRIDE:-$(arch_to_goarch "$ARCH")}"
[ -n "$GOARCH" ] || { echo "错误: 无法从架构 '$ARCH' 推导 GOARCH，请用 --goarch 指定" >&2; exit 1; }
GOARM=""
case "$GOARCH" in arm) GOARM=7 ;; esac

# REPO 是 wrt/ 目录（本脚本住在 wrt/openwrt/ 下）：产物落 wrt/ipk。
SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
REPO=$(CDPATH= cd -- "$SCRIPT_DIR/.." && pwd)

GO="${GO:-go}"
command -v "$GO" >/dev/null 2>&1 || {
	echo "错误: 找不到 Go 工具链（$GO）。请先设置 GO 或把 go 放进 PATH。" >&2; exit 1; }

PY=
for _c in python3 python; do
	if command -v "$_c" >/dev/null 2>&1; then PY="$_c"; break; fi
done
[ -n "$PY" ] || { echo "错误: 找不到 python3（仅用于 ipk 的 tar/gzip 封装）" >&2; exit 1; }

EPOCH="${SOURCE_DATE_EPOCH:-1700000000}"
case "$EPOCH" in
	''|*[!0-9]*) echo "错误: SOURCE_DATE_EPOCH 必须是整数秒" >&2; exit 1 ;;
esac

# ---- 从 Makefile 解析元数据（单一事实来源） --------------------------------
mk_var() { sed -n "s/^[[:space:]]*$2:=[[:space:]]*//p" "$1" | sed -n 1p; }
mk_depends() {
	_deps=
	for _d in $(sed -n 's/^[[:space:]]*DEPENDS:=[[:space:]]*//p' "$1" | sed -n 1p); do
		_d=${_d#+}; [ -n "$_d" ] || continue
		_deps="${_deps}${_deps:+, }${_d}"
	done
	printf '%s' "$_deps"
}
mk_description() {
	sed -n "/^define Package\/$2\/description/,/^endef/p" "$1" | sed -e '1d' -e '$d'
}
write_control() {
	_wc_mk="$1"; _wc_name="$2"; _wc_section="$3"; _wc_source="$4"; _wc_provides="$5"; _wc_out="$6"
	_wc_ver=$(mk_var "$_wc_mk" PKG_VERSION)
	_wc_rel=$(mk_var "$_wc_mk" PKG_RELEASE)
	_wc_license=$(mk_var "$_wc_mk" PKG_LICENSE)
	_wc_maint=$(mk_var "$_wc_mk" PKG_MAINTAINER)
	_wc_url=$(mk_var "$_wc_mk" URL)
	_wc_depends=$(mk_depends "$_wc_mk")
	[ -n "$_wc_ver" ] || { echo "错误: 从 $_wc_mk 解析不出 PKG_VERSION" >&2; exit 1; }
	[ -n "$_wc_rel" ] || { echo "错误: 从 $_wc_mk 解析不出 PKG_RELEASE" >&2; exit 1; }
	[ -n "$_wc_depends" ] || { echo "错误: 从 $_wc_mk 解析不出 DEPENDS" >&2; exit 1; }
	[ -n "$(mk_description "$_wc_mk" "$_wc_name")" ] || {
		echo "错误: 从 $_wc_mk 解析不出 Package/$_wc_name/description" >&2; exit 1; }
	{
		printf 'Package: %s\n' "$_wc_name"
		printf 'Version: %s-%s\n' "$_wc_ver" "$_wc_rel"
		printf 'Depends: %s\n' "$_wc_depends"
		if [ -n "$_wc_provides" ]; then printf 'Provides: %s\n' "$_wc_provides"; fi
		printf 'Source: %s\n' "$_wc_source"
		printf 'SourceName: %s\n' "$_wc_name"
		if [ -n "$_wc_license" ]; then printf 'License: %s\n' "$_wc_license"; fi
		printf 'Section: %s\n' "$_wc_section"
		printf 'SourceDateEpoch: %s\n' "$EPOCH"
		if [ -n "$_wc_url" ]; then printf 'URL: %s\n' "$_wc_url"; fi
		if [ -n "$_wc_maint" ]; then printf 'Maintainer: %s\n' "$_wc_maint"; fi
		printf 'Architecture: %s\n' "$ARCH"
		printf 'Installed-Size: 0\n'
		printf 'Description: '
		mk_description "$_wc_mk" "$_wc_name" | sed -e 's/^[[:space:]]*/ /'
	} > "$_wc_out"
}

# ---- 版本双源校验 ----------------------------------------------------------
echo "==> 1/5 校验版本与源码"
if [ -z "$APP_SRC" ]; then
	APP_SRC=$(CDPATH= cd -- "$REPO/.." && pwd)
	echo "    未指定 --app-src，按仓库检出取: $APP_SRC"
fi
[ -f "$APP_SRC/backend/cmd/muxpool2api/main.go" ] || {
	echo "错误: $APP_SRC 里没有 backend/cmd/muxpool2api/main.go（--app-src 应指向仓库根）" >&2; exit 1; }
DETECTED_VER="$(sed -n 's/^var Version = "\(.*\)"$/\1/p' "$APP_SRC/backend/internal/updater/version.go" | head -n1)"
MAKE_VER="$(mk_var "$REPO/openwrt/muxpool2api/Makefile" PKG_VERSION)"
[ -n "$DETECTED_VER" ] || {
	echo "错误: 从 $APP_SRC/backend/internal/updater/version.go 解析不出 var Version" >&2; exit 1; }
[ "$DETECTED_VER" = "$MAKE_VER" ] || {
	echo "错误: 源码版本（$DETECTED_VER）与 Makefile PKG_VERSION（${MAKE_VER:-未知}）不一致。" >&2
	echo "      请把 wrt/openwrt/muxpool2api/Makefile 的 PKG_VERSION 改成 $DETECTED_VER。" >&2
	exit 1
}

# ---- 确保内嵌前端产物存在 --------------------------------------------------
WEBUI_DIST="$APP_SRC/backend/webui/dist"
if [ ! -f "$WEBUI_DIST/index.html" ]; then
	echo "    backend/webui/dist 缺少前端产物，尝试 make -C backend sync-webui 构建..."
	if command -v make >/dev/null 2>&1; then
		make -C "$APP_SRC/backend" sync-webui
	else
		echo "错误: 需要先构建前端并同步到 backend/webui/dist（make -C backend sync-webui）" >&2
		exit 1
	fi
fi
[ -f "$WEBUI_DIST/index.html" ] || { echo "错误: 前端产物仍未就绪: $WEBUI_DIST/index.html" >&2; exit 1; }
echo "    版本 $DETECTED_VER，目标 $ARCH -> GOOS=linux GOARCH=$GOARCH ${GOARM:+GOARM=$GOARM}"

# ---- 暂存目录 ---------------------------------------------------------------
WORK=$(mktemp -d "${TMPDIR:-/tmp}/build-ipk.XXXXXX")
trap 'rm -rf "$WORK"' EXIT INT TERM
DATA="$WORK/data-muxpool2api"
CTRL="$WORK/control-muxpool2api"
mkdir -p "$DATA/usr/bin" "$CTRL"

# ---- 交叉编译 Go 单二进制 --------------------------------------------------
echo "==> 2/5 交叉编译 Go 静态二进制"
if [ -n "$GOARM" ]; then
	( cd "$APP_SRC/backend" && CGO_ENABLED=0 GOOS=linux GOARCH="$GOARCH" GOARM="$GOARM" \
		"$GO" build -trimpath -ldflags="-s -w -X muxpool2api/backend/internal/updater.Version=$DETECTED_VER" \
		-o "$DATA/usr/bin/muxpool2api" ./cmd/muxpool2api )
else
	( cd "$APP_SRC/backend" && CGO_ENABLED=0 GOOS=linux GOARCH="$GOARCH" \
		"$GO" build -trimpath -ldflags="-s -w -X muxpool2api/backend/internal/updater.Version=$DETECTED_VER" \
		-o "$DATA/usr/bin/muxpool2api" ./cmd/muxpool2api )
fi
chmod 0755 "$DATA/usr/bin/muxpool2api"
echo "    生成 $(du -h "$DATA/usr/bin/muxpool2api" | cut -f1) 的 ELF"

# ---- 暂存包内其它文件 -------------------------------------------------------
echo "==> 3/5 暂存包内文件"
PKG="$REPO/openwrt/muxpool2api"
install_file() {
	[ -f "$1" ] || { echo "错误: 找不到源文件 $1" >&2; exit 1; }
	mkdir -p "$(dirname "$2/$3")"
	cp "$1" "$2/$3"
	chmod "$4" "$2/$3"
}
install_file "$PKG/files/etc/init.d/muxpool2api"       "$DATA" etc/init.d/muxpool2api       0755
install_file "$PKG/files/etc/config/muxpool2api"       "$DATA" etc/config/muxpool2api       0600
install_file "$PKG/files/usr/bin/muxpool2api-warm"     "$DATA" usr/bin/muxpool2api-warm     0755

write_control "$PKG/Makefile" muxpool2api net feeds/base/muxpool2api "" "$CTRL/control"
printf '/etc/config/muxpool2api\n' > "$CTRL/conffiles"
chmod 0644 "$CTRL/control" "$CTRL/conffiles"

cat > "$CTRL/postinst" <<'EOF'
#!/bin/sh
[ "${IPKG_NO_SCRIPT}" = "1" ] && exit 0
[ -s ${IPKG_INSTROOT}/lib/functions.sh ] || exit 0
. ${IPKG_INSTROOT}/lib/functions.sh
default_postinst $0 $@
[ -n "${IPKG_INSTROOT}" ] || {
	mkdir -p /etc/muxpool2api/accounts /etc/muxpool2api/usage
	chmod 700 /etc/muxpool2api /etc/muxpool2api/accounts
	[ -f /etc/config/muxpool2api ] && chmod 600 /etc/config/muxpool2api
	grep -q '^/etc/muxpool2api$' /etc/sysupgrade.conf 2>/dev/null || \
		echo '/etc/muxpool2api' >> /etc/sysupgrade.conf
	mkdir -p /etc/crontabs
	sed -i '/muxpool2api-warm/d' /etc/crontabs/root 2>/dev/null
	echo '*/2 * * * * /usr/bin/muxpool2api-warm --quiet' >> /etc/crontabs/root
	/etc/init.d/cron restart >/dev/null 2>&1 || true
	[ "${PKG_UPGRADE}" = "1" ] || {
		/etc/init.d/muxpool2api disable >/dev/null 2>&1
		/etc/init.d/muxpool2api stop >/dev/null 2>&1
	}
}
exit 0
EOF

cat > "$CTRL/prerm" <<'EOF'
#!/bin/sh
[ -s ${IPKG_INSTROOT}/lib/functions.sh ] || exit 0
. ${IPKG_INSTROOT}/lib/functions.sh
default_prerm $0 $@
EOF

cat > "$CTRL/postrm" <<'EOF'
#!/bin/sh
[ -n "${IPKG_INSTROOT}" ] || {
	rm -f /usr/bin/muxpool2api /usr/bin/muxpool2api-warm
	sed -i '/muxpool2api-warm/d' /etc/crontabs/root 2>/dev/null
	/etc/init.d/cron restart >/dev/null 2>&1 || true
}
EOF
chmod 0755 "$CTRL/postinst" "$CTRL/prerm" "$CTRL/postrm"

# ---- 打包 -------------------------------------------------------------------
# 内嵌的 python 打包器（只用标准库）：写临时文件跑，保证脚本自包含。
PY_HELPER="$WORK/ipkpack.py"
cat > "$PY_HELPER" <<'PYEOF'
#!/usr/bin/env python3
"""OpenWrt .ipk 打包/自检（与官方 scripts/ipkg-build 的输出结构一致）。"""
import gzip, hashlib, io, os, re, stat, sys, tarfile

GZ_LEVEL = 6


def gz(data):
    out = gzip.compress(data, compresslevel=GZ_LEVEL, mtime=0)
    return out[:9] + b"\x03" + out[10:]


def tar_members(root):
    names = []
    for dirpath, dirnames, filenames in os.walk(root):
        rel = os.path.relpath(dirpath, root)
        names.append("." if rel == "." else "./" + rel.replace(os.sep, "/"))
        for fn in filenames:
            p = os.path.relpath(os.path.join(dirpath, fn), root)
            names.append("./" + p.replace(os.sep, "/"))
    names.sort()
    return names


def make_tar_gz(root, epoch):
    buf = io.BytesIO()
    with tarfile.open(fileobj=buf, mode="w", format=tarfile.GNU_FORMAT) as tf:
        for name in tar_members(root):
            full = root if name == "." else os.path.join(root, name[2:])
            st = os.lstat(full)
            ti = tarfile.TarInfo(name)
            ti.mode = stat.S_IMODE(st.st_mode)
            ti.uid = 0
            ti.gid = 0
            ti.uname = ""
            ti.gname = ""
            ti.mtime = epoch
            if stat.S_ISDIR(st.st_mode):
                ti.type = tarfile.DIRTYPE
                tf.addfile(ti)
            else:
                ti.type = tarfile.REGTYPE
                ti.size = st.st_size
                with open(full, "rb") as f:
                    tf.addfile(ti, f)
    return buf.getvalue()


def make_outer(epoch, members):
    buf = io.BytesIO()
    with tarfile.open(fileobj=buf, mode="w", format=tarfile.GNU_FORMAT) as tf:
        for name, blob in members:
            ti = tarfile.TarInfo(name)
            ti.mode = 0o644
            ti.uid = 0
            ti.gid = 0
            ti.uname = ""
            ti.gname = ""
            ti.mtime = epoch
            ti.size = len(blob)
            tf.addfile(ti, io.BytesIO(blob))
    return buf.getvalue()


def pack(data_dir, control_dir, out_path, epoch):
    data_tar = make_tar_gz(data_dir, epoch)
    ctrl_path = os.path.join(control_dir, "control")
    with open(ctrl_path, encoding="utf-8") as f:
        txt = f.read()
    txt = re.sub(r"(?m)^Installed-Size: .*$", "Installed-Size: %d" % len(data_tar), txt)
    with open(ctrl_path, "w", encoding="utf-8", newline="\n") as f:
        f.write(txt)
    control_tar = make_tar_gz(control_dir, epoch)
    outer = make_outer(epoch, (
        ("./debian-binary", b"2.0\n"),
        ("./data.tar.gz", gz(data_tar)),
        ("./control.tar.gz", gz(control_tar)),
    ))
    with open(out_path, "wb") as f:
        f.write(gz(outer))
    return out_path


def _tar_entries(blob):
    with tarfile.open(fileobj=io.BytesIO(blob), mode="r:") as tf:
        return [(m.name, stat.S_IMODE(m.mode), m.size, m.isdir()) for m in tf.getmembers()]


def verify(path):
    raw = open(path, "rb").read()
    print("file      : %s (%d bytes)" % (os.path.basename(path), len(raw)))
    print("sha256    : %s" % hashlib.sha256(raw).hexdigest())
    if raw[:2] != b"\x1f\x8b":
        print("!! 外层不是 gzip: %r" % raw[:8]); return 1
    outer = gzip.decompress(raw)
    with tarfile.open(fileobj=io.BytesIO(outer), mode="r:") as tf:
        members = tf.getmembers()
        names = [m.name for m in members]
        want = ["./debian-binary", "./data.tar.gz", "./control.tar.gz"]
        print("outer tar : %s" % names)
        if names != want:
            print("!! 外层成员/顺序不对，期望 %s" % want); return 1
        deb = tf.extractfile(members[0]).read()
        if deb != b"2.0\n":
            print("!! debian-binary 内容不对: %r" % deb); return 1
        data_gz = tf.extractfile(members[1]).read()
        ctrl_gz = tf.extractfile(members[2]).read()
    data_tar = gzip.decompress(data_gz)
    ctrl_tar = gzip.decompress(ctrl_gz)
    ctrl_names = []
    with tarfile.open(fileobj=io.BytesIO(ctrl_tar), mode="r:") as tf:
        for m in tf.getmembers():
            ctrl_names.append(m.name)
            if m.name == "./control":
                for line in tf.extractfile(m).read().decode("utf-8").splitlines():
                    print("            %s" % line)
    print("control   : 成员 %s" % ctrl_names)
    for req in ("./control", "./postinst", "./prerm"):
        if req not in ctrl_names:
            print("!! control.tar.gz 缺 %s" % req); return 1
    print("data      :")
    for name, mode, size, isdir in _tar_entries(data_tar):
        print("            %s %-8s %8d  %s" % ("d" if isdir else "-", oct(mode), size, name))
    return 0


def main():
    if len(sys.argv) < 2:
        print(__doc__); return 2
    cmd = sys.argv[1]
    if cmd == "pack":
        data_dir, control_dir, out_path, epoch = sys.argv[2:6]
        pack(data_dir, control_dir, out_path, int(epoch))
        raw = open(out_path, "rb").read()
        print("    %s (%d 字节, sha256 %s)" % (out_path, len(raw), hashlib.sha256(raw).hexdigest()))
        return 0
    if cmd == "verify":
        return verify(sys.argv[2])
    print(__doc__); return 2


if __name__ == "__main__":
    sys.exit(main())
PYEOF

echo "==> 4/5 打包"
mkdir -p "$REPO/ipk"
P_VER=$(mk_var "$PKG/Makefile" PKG_VERSION)
P_REL=$(mk_var "$PKG/Makefile" PKG_RELEASE)
P_OUT="$REPO/ipk/muxpool2api_${P_VER}-${P_REL}_${ARCH}.ipk"
$PY "$PY_HELPER" pack "$DATA" "$CTRL" "$P_OUT" "$EPOCH"

echo "==> 5/5 自检"
$PY "$PY_HELPER" verify "$P_OUT"

echo "==> 完成（架构: $ARCH / GOARCH: $GOARCH）"
