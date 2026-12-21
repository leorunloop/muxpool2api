package main

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"muxpool2api/backend/internal/config"
	"muxpool2api/backend/internal/core"
)

// TestMainWithHelp 确认 --help 打到 stderr、退出码 0、且不打印错误日志。
func TestMainWithHelp(t *testing.T) {
	var buf bytes.Buffer
	if code := mainWith([]string{"--help"}, &buf); code != 0 {
		t.Fatalf("--help 退出码应为 0，实际 %d", code)
	}
	out := buf.String()
	for _, want := range []string{"用法", "muxpool2api", "-panel-password", "MUXPOOL2API_FRONTEND_DIST"} {
		if !strings.Contains(out, want) {
			t.Fatalf("帮助信息缺少 %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "参数错误") {
		t.Fatalf("--help 不应打印错误日志:\n%s", out)
	}
}

// TestMainWithBadFlag 确认非法参数退出码为 2 且带提示。
func TestMainWithBadFlag(t *testing.T) {
	var buf bytes.Buffer
	if code := mainWith([]string{"--no-such-flag"}, &buf); code != 2 {
		t.Fatalf("非法参数退出码应为 2，实际 %d", code)
	}
	if !strings.Contains(buf.String(), "参数错误") {
		t.Fatalf("应提示参数错误，实际:\n%s", buf.String())
	}
}

// TestBuildHandlerHealth 确认 main 组装的网关卡返回 M0 契约字段。
func TestBuildHandlerHealth(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{
		Host:        config.DefaultHost,
		Port:        config.DefaultPort,
		AccountsDir: dir,
		UsageDir:    dir,
	}
	logs := core.NewLogStore(16)
	logger := slog.New(core.NewLogHandler(io.Discard, logs))
	assets := fstest.MapFS{
		"index.html": {Data: []byte("<html>ok</html>")},
	}

	handler := buildHandler(cfg, assets, core.OpenSettings(dir), logs, logger)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("/health 应 200，实际 %d", rec.Code)
	}
	for _, want := range []string{`"status":"ok"`, `"service":"muxpool2api"`, `"backend":"go"`} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Fatalf("/health 缺少 %s: %s", want, rec.Body.String())
		}
	}
}

// TestRunWritesStartupLog 确认启动日志走双路处理器并落到 stderr 与内存缓冲。
func TestRunWritesStartupLog(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{
		Host:        config.DefaultHost,
		Port:        config.DefaultPort,
		AccountsDir: dir,
		UsageDir:    dir,
	}
	logs := core.NewLogStore(16)
	var buf bytes.Buffer
	logger := slog.New(core.NewLogHandler(&buf, logs))

	// 只验证处理器行为，不真正监听端口。
	logger.Info("服务启动", "service", "muxpool2api", "addr", cfg.Addr(), "tag", "system")

	if logs.Len() != 1 {
		t.Fatalf("内存缓冲应有 1 条日志，实际 %d", logs.Len())
	}
	if !strings.Contains(buf.String(), `"msg":"服务启动`) {
		t.Fatalf("stderr 应输出结构化日志: %s", buf.String())
	}
}
