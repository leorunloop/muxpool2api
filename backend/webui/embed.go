// Package webui 负责定位并托管前端静态资源。
//
// 默认使用构建期通过 //go:embed 打包进二进制的前端产物，因此单个二进制即可
// 独立部署；设置 MUXPOOL2API_FRONTEND_DIST 后可指向外部目录，便于前端热更新。
//
// 两条防线由本包统一保证：一是路径只能是相对路径（拒绝 ../、反斜杠、空字节），
// 二是任何以 "." 开头的隐藏文件（如占位的 .gitkeep）都不会对外暴露。
package webui

import (
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"strings"
)

// EnvFrontendDist 是外部前端产物目录的环境变量名（由 config 包读取后传入）。
const EnvFrontendDist = "MUXPOOL2API_FRONTEND_DIST"

// distDir 是内嵌产物在包内的相对目录。
const distDir = "dist"

//go:embed all:dist
var embedded embed.FS

// Resolve 返回前端资源文件系统。
//
// distDir 为 config.Config.FrontendDist：非空表示使用外部目录（需存在且是目录），
// 为空则回退到内嵌产物。两种来源都会被隐藏文件过滤包装。
func Resolve(distDir string) (fs.FS, error) {
	if trimmed := strings.TrimSpace(distDir); trimmed != "" {
		info, err := os.Stat(trimmed)
		if err != nil {
			return nil, fmt.Errorf("外部前端目录不可用 %s: %w", trimmed, err)
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("外部前端路径不是目录: %s", trimmed)
		}
		return hideHidden{fsys: os.DirFS(trimmed)}, nil
	}
	return Embedded()
}

// Embedded 返回内嵌的前端资源，用于诊断与测试。
func Embedded() (fs.FS, error) {
	sub, err := fs.Sub(embedded, distDir)
	if err != nil {
		return nil, fmt.Errorf("内嵌前端资源不可用: %w", err)
	}
	return hideHidden{fsys: sub}, nil
}

// ErrHiddenPath 表示访问了隐藏文件或非法路径。
var ErrHiddenPath = fs.ErrNotExist

// hideHidden 包装一个 fs.FS，禁止任何以 "." 开头的路径段。
type hideHidden struct {
	fsys fs.FS
}

// Open 只放行不含隐藏段、且不是绝对路径的访问。
func (h hideHidden) Open(name string) (fs.File, error) {
	if err := checkVisiblePath(name); err != nil {
		return nil, err
	}
	return h.fsys.Open(name)
}

// ReadDir 让 fs.ReadDir 走我们自己的 Open 语义，隐藏文件不会出现在列表里。
func (h hideHidden) ReadDir(name string) ([]fs.DirEntry, error) {
	if err := checkVisiblePath(name); err != nil {
		return nil, err
	}
	entries, err := fs.ReadDir(h.fsys, name)
	if err != nil {
		return nil, err
	}
	visible := entries[:0]
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		visible = append(visible, entry)
	}
	return visible, nil
}

// Stat 走同一套可见性检查。
func (h hideHidden) Stat(name string) (fs.FileInfo, error) {
	if err := checkVisiblePath(name); err != nil {
		return nil, err
	}
	return fs.Stat(h.fsys, name)
}

// checkVisiblePath 拒绝绝对路径、含 .. 的路径、反斜杠、空字节与隐藏段。
func checkVisiblePath(name string) error {
	cleaned := strings.TrimPrefix(strings.ReplaceAll(name, "\\", "/"), "/")
	if cleaned == "" || cleaned == "." {
		return nil
	}
	if strings.ContainsRune(name, '\x00') || strings.Contains(name, "\\") {
		return ErrHiddenPath
	}
	if path.Clean("/"+cleaned) != "/"+cleaned {
		return ErrHiddenPath
	}
	for _, segment := range strings.Split(cleaned, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return ErrHiddenPath
		}
		if strings.HasPrefix(segment, ".") {
			return ErrHiddenPath
		}
	}
	return nil
}

// ErrNotEmbedded 表示内嵌目录为空（构建时未放入任何文件）。
var ErrNotEmbedded = errors.New("内嵌前端目录为空")
