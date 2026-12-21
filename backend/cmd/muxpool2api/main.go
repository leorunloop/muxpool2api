// Command muxpool2api 是 muxpool2api 后端的 Go 入口。
//
// 负责解析启动配置、组装网关（前端托管 + 面板鉴权 + 控制面 + 回退代理），
// 并在收到 SIGINT/SIGTERM 时优雅关闭。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"muxpool2api/backend/internal/config"
	"muxpool2api/backend/internal/core"
	"muxpool2api/backend/internal/server"
	"muxpool2api/backend/webui"
)

// 服务运行期参数。
const (
	// shutdownTimeout 是优雅关闭允许的最长等待时间。
	shutdownTimeout = 10 * time.Second
	// readHeaderTimeout 限制请求头读取时长，避免慢连接长期占用连接。
	readHeaderTimeout = 10 * time.Second
	// idleTimeout 回收空闲连接。
	idleTimeout = 60 * time.Second
)

func main() {
	os.Exit(mainWith(os.Args[1:], os.Stderr))
}

// mainWith 是 main 的可测试入口：解析参数、启动服务并返回退出码。
func mainWith(args []string, stderr io.Writer) int {
	cfg, err := config.Load(args)
	if err != nil {
		// --help 是正常路径：帮助信息打到 stderr，退出码 0，不打印错误日志。
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stderr, config.Usage())
			return 0
		}
		fmt.Fprintf(stderr, "muxpool2api: 参数错误: %v\n\n%s", err, config.Usage())
		return 2
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, cfg, stderr); err != nil {
		return 1
	}
	return 0
}

// run 组装并运行 HTTP 服务，返回退出原因。
func run(ctx context.Context, cfg *config.Config, stderr io.Writer) error {
	logs := core.NewLogStore(core.DefaultLogCapacity)
	// 双路 slog：结构化一行到 stderr，同时进内存环形缓冲供 /logs 使用。
	logger := slog.New(core.NewLogHandler(stderr, logs))
	slog.SetDefault(logger)

	assets, err := webui.Resolve(cfg.FrontendDist)
	if err != nil {
		logger.Error("前端资源不可用", "tag", "webui", "error", err)
		return err
	}

	settings := core.OpenSettings(cfg.AccountsDir)
	if cfg.PanelPassword != "" {
		if err := settings.SetPanelPassword(cfg.PanelPassword); err != nil {
			logger.Warn("按 --panel-password 写入面板口令失败", "tag", "panel", "error", err)
		} else {
			logger.Info("面板口令已按 --panel-password 写入", "tag", "panel")
		}
	} else if settings.PanelPasswordIsDefault() {
		logger.Warn("面板仍在使用默认口令 admin，建议尽快在面板里修改", "tag", "panel")
	}

	// runCtx 让 /shutdown 能走和 SIGINT/SIGTERM 相同的优雅关闭路径。
	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()

	gateway := buildHandler(cfg, assets, settings, logs, logger)
	gateway.SetShutdownFunc(cancelRun)

	srv := &http.Server{
		Addr:              cfg.Addr(),
		Handler:           gateway,
		ReadHeaderTimeout: readHeaderTimeout,
		IdleTimeout:       idleTimeout,
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelWarn),
	}

	logger.Info("服务启动",
		"service", server.ServiceName,
		"backend", server.BackendName,
		"addr", cfg.Addr(),
		"lan", cfg.LAN,
		"accounts_dir", cfg.AccountsDir,
		"usage_dir", cfg.UsageDir,
		"frontend_dist", cfg.FrontendDist,
	)

	serveErr := make(chan error, 1)
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr <- err
		}
	}()

	select {
	case err := <-serveErr:
		logger.Error("HTTP 服务异常", "service", server.ServiceName, "error", err)
		return fmt.Errorf("HTTP 服务异常: %w", err)
	case <-runCtx.Done():
		logger.Info("收到退出信号，开始优雅关闭", "timeout", shutdownTimeout.String())
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Error("优雅关闭失败", "service", server.ServiceName, "error", err)
		return fmt.Errorf("优雅关闭超时: %w", err)
	}
	gateway.Close()
	logger.Info("服务已停止", "service", server.ServiceName)
	return nil
}

// buildHandler 组装网关，便于 main 与测试共用。
func buildHandler(
	cfg *config.Config,
	assets fs.FS,
	settings *core.Settings,
	logs *core.LogStore,
	logger *slog.Logger,
) *server.Gateway {
	return server.New(cfg, assets, settings, core.NewSessions(core.SessionTTL), logs, logger)
}
