// Package config 解析 muxpool2api 后端的启动配置。
//
// 配置来源按优先级从低到高为：内置默认值 -> 环境变量 -> 命令行参数。
// 环境变量与命令行参数的名字沿用历史约定（HOST / PORT / API_KEY 等），保证老部署脚本无缝迁移。
package config

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
)

// 内置默认值。
const (
	// DefaultHost 是默认监听地址，只绑定回环地址。
	DefaultHost = "127.0.0.1"
	// DefaultLANHost 是开启 --lan 后使用的监听地址。
	DefaultLANHost = "0.0.0.0"
	// DefaultPort 是网关默认监听端口。
	DefaultPort = 8790
	// DefaultAccountsDir 是账号目录默认值。
	DefaultAccountsDir = "accounts"
	// DefaultUsageDir 是用量目录默认值。
	DefaultUsageDir = "usage"
)

// 兼容的环境变量名。
const (
	EnvHost            = "HOST"
	EnvPort            = "PORT"
	EnvAPIKey          = "API_KEY"
	EnvProxyKey        = "MUXPOOL2API_PROXY_KEY"
	EnvProxyAPIKey     = "MUXPOOL2API_PROXY_API_KEY" //nolint:gosec // 这是环境变量名，不是硬编码密钥。
	EnvAccountsDir     = "ACCOUNTS_DIR"
	EnvUsageDir        = "MUXPOOL2API_PROXY_USAGE_DIR"
	EnvFrontendDist    = "MUXPOOL2API_FRONTEND_DIST"
	EnvMaxPayloadBytes = "MUXPOOL2API_MAX_PAYLOAD_BYTES"
	// EnvTrustedProxies 是可信反向代理列表（逗号分隔的 IP 或 CIDR）。
	EnvTrustedProxies = "MUXPOOL2API_TRUSTED_PROXIES"
)

// minPort 与 maxPort 限定合法端口范围。
const (
	minPort = 1
	maxPort = 65535
)

// Config 是后端进程的完整启动配置。
type Config struct {
	// Host 是 HTTP 监听地址。
	Host string
	// Port 是 HTTP 监听端口。
	Port int
	// LAN 表示是否对外网卡开放；为真时未显式指定 Host 则绑定 0.0.0.0。
	LAN bool
	// APIKey 是数据面 /v1/* 的访问密钥。
	APIKey string
	// AccountsDir 是账号池磁盘目录。
	AccountsDir string
	// UsageDir 是用量日志磁盘目录。
	UsageDir string
	// PanelPassword 是面板口令。
	PanelPassword string
	// FrontendDist 是外部前端产物目录，为空时使用内嵌资源。
	FrontendDist string
	// MaxPayloadBytes 是请求体大小上限；0 表示使用数据面默认值。
	MaxPayloadBytes int64
	// TrustedProxies 是允许提供 X-Forwarded-For 的反向代理地址列表（IP 或 CIDR）。
	// 为空时一律只信 TCP 直连来源，避免 --lan 下伪造请求头绕过登录限流。
	TrustedProxies []string
}

// Load 使用进程环境变量与给定命令行参数解析配置。
func Load(args []string) (*Config, error) {
	return load(args, os.LookupEnv)
}

// Addr 返回可用于 net.Listen 的 host:port。
func (c *Config) Addr() string {
	return net.JoinHostPort(c.Host, strconv.Itoa(c.Port))
}

// load 允许注入环境变量查询函数，便于测试。
func load(args []string, lookup func(string) (string, bool)) (*Config, error) {
	cfg := defaults()
	if err := cfg.applyEnv(lookup); err != nil {
		return nil, err
	}

	fs := flag.NewFlagSet("muxpool2api", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	register(fs, cfg)
	if err := fs.Parse(args); err != nil {
		// --help/-h 是正常路径（退出码 0），调用方需要能区分出来。
		if errors.Is(err, flag.ErrHelp) {
			return nil, flag.ErrHelp
		}
		return nil, fmt.Errorf("解析命令行参数失败: %w", err)
	}

	hostExplicit := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "host" {
			hostExplicit = true
		}
	})
	cfg.applyLAN(hostExplicit)

	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// register 把全部参数注册到给定的 FlagSet 上。
func register(fs *flag.FlagSet, cfg *Config) {
	fs.StringVar(&cfg.Host, "host", cfg.Host, "监听地址，默认 127.0.0.1")
	fs.IntVar(&cfg.Port, "port", cfg.Port, "监听端口，默认 8790")
	fs.BoolVar(&cfg.LAN, "lan", cfg.LAN, "监听 0.0.0.0，允许局域网访问")
	fs.StringVar(&cfg.APIKey, "api-key", cfg.APIKey, "数据面 API Key")
	fs.StringVar(&cfg.AccountsDir, "accounts-dir", cfg.AccountsDir, "账号目录")
	fs.StringVar(&cfg.UsageDir, "usage-dir", cfg.UsageDir, "用量目录")
	fs.StringVar(&cfg.PanelPassword, "panel-password", cfg.PanelPassword, "面板口令（启动时写入）")
}

// Usage 渲染命令行帮助文本。
//
// 由调用方写入 os.Stderr：帮助信息属于诊断输出，不能污染 stdout，
// 也避免 --help 被当成错误打印日志。
func Usage() string {
	var buf strings.Builder
	buf.WriteString("muxpool2api 后端（Go 版）\n\n")
	buf.WriteString("用法:\n")
	buf.WriteString("  muxpool2api [参数]\n\n")
	buf.WriteString("参数:\n")

	fs := flag.NewFlagSet("muxpool2api", flag.ContinueOnError)
	fs.SetOutput(&buf)
	register(fs, &Config{})
	fs.PrintDefaults()

	buf.WriteString("\n环境变量（同名命令行参数优先）:\n")
	buf.WriteString("  HOST, PORT, API_KEY / MUXPOOL2API_PROXY_KEY / MUXPOOL2API_PROXY_API_KEY,\n")
	buf.WriteString("  ACCOUNTS_DIR, MUXPOOL2API_PROXY_USAGE_DIR,\n")
	buf.WriteString("  MUXPOOL2API_FRONTEND_DIST\n")
	return buf.String()
}

// defaults 返回内置默认配置。
func defaults() *Config {
	return &Config{
		Host:        DefaultHost,
		Port:        DefaultPort,
		AccountsDir: DefaultAccountsDir,
		UsageDir:    DefaultUsageDir,
	}
}

// applyEnv 用环境变量覆盖默认值。
func (c *Config) applyEnv(lookup func(string) (string, bool)) error {
	if v, ok := envValue(lookup, EnvHost); ok {
		c.Host = v
	}
	if v, ok := envValue(lookup, EnvPort); ok {
		port, err := strconv.Atoi(v)
		if err != nil {
			return fmt.Errorf("环境变量 %s 不是合法端口 %q: %w", EnvPort, v, err)
		}
		c.Port = port
	}
	// API Key 三个历史变量名按 API_KEY -> MUXPOOL2API_PROXY_KEY -> MUXPOOL2API_PROXY_API_KEY 依次回退。
	for _, name := range []string{EnvAPIKey, EnvProxyKey, EnvProxyAPIKey} {
		if v, ok := envValue(lookup, name); ok {
			c.APIKey = v
			break
		}
	}
	if v, ok := envValue(lookup, EnvAccountsDir); ok {
		c.AccountsDir = v
	}
	if v, ok := envValue(lookup, EnvUsageDir); ok {
		c.UsageDir = v
	}
	if v, ok := envValue(lookup, EnvFrontendDist); ok {
		c.FrontendDist = v
	}
	if v, ok := envValue(lookup, EnvMaxPayloadBytes); ok {
		n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		if err != nil || n <= 0 {
			return fmt.Errorf("环境变量 %s 不是合法字节数 %q", EnvMaxPayloadBytes, v)
		}
		c.MaxPayloadBytes = n
	}
	if v, ok := envValue(lookup, EnvTrustedProxies); ok {
		c.TrustedProxies = splitList(v)
	}
	return nil
}

// splitList 把逗号分隔的配置项拆成去空白、去空项的切片。
func splitList(value string) []string {
	parts := strings.Split(value, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// applyLAN 在开启 --lan 且未显式指定 host 时绑定全部网卡。
func (c *Config) applyLAN(hostExplicit bool) {
	if c.LAN && !hostExplicit && c.Host == DefaultHost {
		c.Host = DefaultLANHost
	}
}

// Validate 校验配置合法性。
func (c *Config) Validate() error {
	var errs []error
	if strings.TrimSpace(c.Host) == "" {
		errs = append(errs, errors.New("监听地址不能为空"))
	}
	if c.Port < minPort || c.Port > maxPort {
		errs = append(errs, fmt.Errorf("监听端口必须在 %d-%d 之间，当前为 %d", minPort, maxPort, c.Port))
	}
	if strings.TrimSpace(c.AccountsDir) == "" {
		errs = append(errs, errors.New("账号目录不能为空"))
	}
	if strings.TrimSpace(c.UsageDir) == "" {
		errs = append(errs, errors.New("用量目录不能为空"))
	}
	return errors.Join(errs...)
}

// envValue 读取并裁剪环境变量，空字符串视为未设置。
func envValue(lookup func(string) (string, bool), name string) (string, bool) {
	v, ok := lookup(name)
	if !ok {
		return "", false
	}
	v = strings.TrimSpace(v)
	if v == "" {
		return "", false
	}
	return v, true
}
