package webui

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestResolveExternalDir 覆盖外部目录优先与隐藏文件过滤。
func TestResolveExternalDir(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<html>ok</html>"), 0o600); err != nil {
		t.Fatalf("写入 index.html 失败: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".gitkeep"), nil, 0o600); err != nil {
		t.Fatalf("写入 .gitkeep 失败: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "assets"), 0o750); err != nil {
		t.Fatalf("创建 assets 失败: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "assets", "app.js"), []byte("console.log(1)"), 0o600); err != nil {
		t.Fatalf("写入 app.js 失败: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "assets", ".hidden"), []byte("secret"), 0o600); err != nil {
		t.Fatalf("写入隐藏文件失败: %v", err)
	}

	fsys, err := Resolve(dir)
	if err != nil {
		t.Fatalf("Resolve 应成功: %v", err)
	}

	body, err := fs.ReadFile(fsys, "index.html")
	if err != nil {
		t.Fatalf("应读到 index.html: %v", err)
	}
	if !strings.Contains(string(body), "ok") {
		t.Fatalf("index.html 内容不正确: %s", body)
	}

	if _, err := fs.ReadFile(fsys, "assets/app.js"); err != nil {
		t.Fatalf("应读到 assets/app.js: %v", err)
	}

	// 隐藏文件必须打不开。
	for _, name := range []string{".gitkeep", "assets/.hidden"} {
		if _, err := fs.ReadFile(fsys, name); err == nil {
			t.Fatalf("%s 不应被暴露", name)
		}
	}

	// 目录列表里也不应出现隐藏文件。
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		t.Fatalf("读取根目录失败: %v", err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	for _, name := range names {
		if strings.HasPrefix(name, ".") {
			t.Fatalf("目录列表泄漏隐藏文件 %q: %v", name, names)
		}
	}
	if len(names) != 2 {
		t.Fatalf("根目录应只有 index.html 与 assets，实际 %v", names)
	}
}

// TestResolveRejectsTraversal 覆盖越界与反斜杠路径。
func TestResolveRejectsTraversal(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("ok"), 0o600); err != nil {
		t.Fatalf("写入失败: %v", err)
	}
	fsys, err := Resolve(dir)
	if err != nil {
		t.Fatalf("Resolve 应成功: %v", err)
	}

	for _, name := range []string{"../index.html", "assets/../../index.html", `assets\..\index.html`} {
		if _, err := fs.ReadFile(fsys, name); err == nil {
			t.Fatalf("%q 不应被允许", name)
		}
	}
}

// TestResolveMissingDir 覆盖外部目录不存在。
func TestResolveMissingDir(t *testing.T) {
	if _, err := Resolve(filepath.Join(t.TempDir(), "nope")); err == nil {
		t.Fatal("不存在的目录应返回错误")
	}
}

// TestResolveNotDir 覆盖外部路径不是目录。
func TestResolveNotDir(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file.txt")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatalf("写入失败: %v", err)
	}
	if _, err := Resolve(file); err == nil {
		t.Fatal("普通文件应返回错误")
	}
}

// TestResolveEmbeddedFallback 覆盖未设置外部目录时回退到内嵌产物。
func TestResolveEmbeddedFallback(t *testing.T) {
	fsys, err := Resolve("")
	if err != nil {
		t.Fatalf("内嵌回退应成功: %v", err)
	}
	if fsys == nil {
		t.Fatal("应返回非 nil 文件系统")
	}
	// 内嵌目录里目前只有占位 .gitkeep，隐藏过滤后应读取不到。
	if _, err := fs.ReadFile(fsys, ".gitkeep"); err == nil {
		t.Fatal("内嵌占位文件也不应暴露")
	}
	if _, err := fs.Stat(fsys, "."); err != nil {
		t.Fatalf("内嵌根目录应可访问: %v", err)
	}
}

// TestCheckVisiblePath 直接覆盖可见性判定函数。
func TestCheckVisiblePath(t *testing.T) {
	ok := []string{"", ".", "index.html", "assets/app.js"}
	for _, name := range ok {
		if err := checkVisiblePath(name); err != nil {
			t.Fatalf("%q 应放行: %v", name, err)
		}
	}
	bad := []string{"..", "assets/../x", ".gitkeep", "assets/.hidden", `a\b`, "\x00"}
	for _, name := range bad {
		if err := checkVisiblePath(name); !errors.Is(err, ErrHiddenPath) {
			t.Fatalf("%q 应被拒绝，实际 err=%v", name, err)
		}
	}
}
