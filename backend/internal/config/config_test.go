package config

import (
	"strings"
	"testing"
)

// lookupFrom 用固定 map 构造环境变量查询函数。
func lookupFrom(env map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		v, ok := env[name]
		return v, ok
	}
}

func TestLoadDefaults(t *testing.T) {
	cfg, err := load(nil, lookupFrom(nil))
	if err != nil {
		t.Fatalf("解析默认配置失败: %v", err)
	}
	if cfg.Host != DefaultHost {
		t.Errorf("Host = %q, 期望 %q", cfg.Host, DefaultHost)
	}
	if cfg.Port != DefaultPort {
		t.Errorf("Port = %d, 期望 %d", cfg.Port, DefaultPort)
	}
	if cfg.LAN {
		t.Error("LAN 默认应为 false")
	}
	if cfg.APIKey != "" {
		t.Errorf("APIKey = %q, 期望空", cfg.APIKey)
	}
	if cfg.AccountsDir != DefaultAccountsDir {
		t.Errorf("AccountsDir = %q, 期望 %q", cfg.AccountsDir, DefaultAccountsDir)
	}
	if cfg.UsageDir != DefaultUsageDir {
		t.Errorf("UsageDir = %q, 期望 %q", cfg.UsageDir, DefaultUsageDir)
	}
	if cfg.Addr() != "127.0.0.1:8790" {
		t.Errorf("Addr() = %q, 期望 127.0.0.1:8790", cfg.Addr())
	}
}

func TestLoadEnvOverridesDefaults(t *testing.T) {
	//nolint:gosec // 测试夹具里的假密钥，用于验证环境变量读取。
	env := map[string]string{
		EnvHost:         "10.1.2.3",
		EnvPort:         "19000",
		EnvAPIKey:       "key-from-env",
		EnvAccountsDir:  "/tmp/acc",
		EnvUsageDir:     "/tmp/usage",
		EnvFrontendDist: "/tmp/dist",
	}
	cfg, err := load(nil, lookupFrom(env))
	if err != nil {
		t.Fatalf("解析环境变量配置失败: %v", err)
	}
	if cfg.Host != "10.1.2.3" {
		t.Errorf("Host = %q, 期望 10.1.2.3", cfg.Host)
	}
	if cfg.Port != 19000 {
		t.Errorf("Port = %d, 期望 19000", cfg.Port)
	}
	if cfg.APIKey != "key-from-env" {
		t.Errorf("APIKey = %q, 期望 key-from-env", cfg.APIKey)
	}
	if cfg.AccountsDir != "/tmp/acc" {
		t.Errorf("AccountsDir = %q, 期望 /tmp/acc", cfg.AccountsDir)
	}
	if cfg.UsageDir != "/tmp/usage" {
		t.Errorf("UsageDir = %q, 期望 /tmp/usage", cfg.UsageDir)
	}
	if cfg.FrontendDist != "/tmp/dist" {
		t.Errorf("FrontendDist = %q, 期望 /tmp/dist", cfg.FrontendDist)
	}
}

func TestLoadAPIKeyEnvPriority(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
		want string
	}{
		{
			name: "API_KEY 优先",
			env:  map[string]string{EnvAPIKey: "a", EnvProxyKey: "b", EnvProxyAPIKey: "c"},
			want: "a",
		},
		{
			name: "MUXPOOL2API_PROXY_KEY 次之",
			env:  map[string]string{EnvProxyKey: "b", EnvProxyAPIKey: "c"},
			want: "b",
		},
		{
			name: "MUXPOOL2API_PROXY_API_KEY 兜底",
			env:  map[string]string{EnvProxyAPIKey: "c"},
			want: "c",
		},
		{
			name: "空值视为未设置",
			env:  map[string]string{EnvAPIKey: "   ", EnvProxyKey: "b"},
			want: "b",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := load(nil, lookupFrom(tc.env))
			if err != nil {
				t.Fatalf("解析配置失败: %v", err)
			}
			if cfg.APIKey != tc.want {
				t.Errorf("APIKey = %q, 期望 %q", cfg.APIKey, tc.want)
			}
		})
	}
}

func TestLoadCLIOverridesEnv(t *testing.T) {
	env := map[string]string{
		EnvHost:        "10.0.0.1",
		EnvPort:        "9000",
		EnvAPIKey:      "from-env",
		EnvAccountsDir: "env-accounts",
		EnvUsageDir:    "env-usage",
	}
	args := []string{
		"--host", "127.0.0.1",
		"--port", "18080",
		"--api-key", "from-cli",
		"--accounts-dir", "/tmp/muxpool2api-dev-data/accounts",
		"--usage-dir", "/tmp/muxpool2api-dev-data/usage",
		"--panel-password", "pw",
	}
	cfg, err := load(args, lookupFrom(env))
	if err != nil {
		t.Fatalf("解析命令行配置失败: %v", err)
	}
	if cfg.Host != "127.0.0.1" {
		t.Errorf("Host = %q, 命令行应覆盖环境变量", cfg.Host)
	}
	if cfg.Port != 18080 {
		t.Errorf("Port = %d, 期望 18080", cfg.Port)
	}
	if cfg.APIKey != "from-cli" {
		t.Errorf("APIKey = %q, 期望 from-cli", cfg.APIKey)
	}
	if cfg.AccountsDir != "/tmp/muxpool2api-dev-data/accounts" {
		t.Errorf("AccountsDir = %q, 期望 /tmp/muxpool2api-dev-data/accounts", cfg.AccountsDir)
	}
	if cfg.UsageDir != "/tmp/muxpool2api-dev-data/usage" {
		t.Errorf("UsageDir = %q, 期望 /tmp/muxpool2api-dev-data/usage", cfg.UsageDir)
	}
	if cfg.PanelPassword != "pw" {
		t.Errorf("PanelPassword = %q, 期望 pw", cfg.PanelPassword)
	}
}

func TestLoadLAN(t *testing.T) {
	t.Run("仅 --lan 绑定 0.0.0.0", func(t *testing.T) {
		cfg, err := load([]string{"--lan"}, lookupFrom(nil))
		if err != nil {
			t.Fatalf("解析配置失败: %v", err)
		}
		if !cfg.LAN {
			t.Fatal("LAN 应为 true")
		}
		if cfg.Host != DefaultLANHost {
			t.Errorf("Host = %q, 期望 %q", cfg.Host, DefaultLANHost)
		}
	})

	t.Run("--lan 与显式 --host 时保留 host", func(t *testing.T) {
		cfg, err := load([]string{"--lan", "--host", "192.168.1.2"}, lookupFrom(nil))
		if err != nil {
			t.Fatalf("解析配置失败: %v", err)
		}
		if cfg.Host != "192.168.1.2" {
			t.Errorf("Host = %q, 期望 192.168.1.2", cfg.Host)
		}
	})

	t.Run("--lan 不覆盖用户设置的 HOST 环境变量", func(t *testing.T) {
		cfg, err := load([]string{"--lan"}, lookupFrom(map[string]string{EnvHost: "10.0.0.9"}))
		if err != nil {
			t.Fatalf("解析配置失败: %v", err)
		}
		if cfg.Host != "10.0.0.9" {
			t.Errorf("Host = %q, 期望 10.0.0.9", cfg.Host)
		}
	})
}

func TestLoadInvalidValues(t *testing.T) {
	cases := []struct {
		name   string
		args   []string
		env    map[string]string
		errSub string
	}{
		{name: "端口过小", args: []string{"--port", "0"}, errSub: "监听端口必须在"},
		{name: "端口过大", args: []string{"--port", "70000"}, errSub: "监听端口必须在"},
		{name: "端口非数字", args: []string{"--port", "abc"}, errSub: "invalid value"},
		{name: "地址为空", args: []string{"--host", ""}, errSub: "监听地址不能为空"},
		{name: "环境变量端口非法", env: map[string]string{EnvPort: "eight"}, errSub: "不是合法端口"},
		{name: "账号目录为空", args: []string{"--accounts-dir", " "}, errSub: "账号目录不能为空"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := load(tc.args, lookupFrom(tc.env))
			if err == nil {
				t.Fatalf("期望报错，实际通过")
			}
			if !strings.Contains(err.Error(), tc.errSub) {
				t.Errorf("错误信息 %q 未包含 %q", err.Error(), tc.errSub)
			}
		})
	}
}

func TestAddr(t *testing.T) {
	cfg := &Config{Host: "0.0.0.0", Port: 18080}
	if got := cfg.Addr(); got != "0.0.0.0:18080" {
		t.Errorf("Addr() = %q, 期望 0.0.0.0:18080", got)
	}
}

func TestLoadIgnoresBlankEnv(t *testing.T) {
	cfg, err := load(nil, lookupFrom(map[string]string{
		EnvHost:        "   ",
		EnvPort:        "",
		EnvAccountsDir: "  ",
	}))
	if err != nil {
		t.Fatalf("解析配置失败: %v", err)
	}
	if cfg.Host != DefaultHost || cfg.Port != DefaultPort || cfg.AccountsDir != DefaultAccountsDir {
		t.Errorf("空白环境变量不应覆盖默认值，实际 %+v", cfg)
	}
}

func TestLoadTrustedProxies(t *testing.T) {
	cfg, err := load(nil, lookupFrom(map[string]string{
		EnvTrustedProxies: " 127.0.0.1 , 10.0.0.0/8 ,, ",
	}))
	if err != nil {
		t.Fatalf("解析配置失败: %v", err)
	}
	want := []string{"127.0.0.1", "10.0.0.0/8"}
	if len(cfg.TrustedProxies) != len(want) {
		t.Fatalf("可信代理应解析出 %d 项，实际 %v", len(want), cfg.TrustedProxies)
	}
	for i, entry := range want {
		if cfg.TrustedProxies[i] != entry {
			t.Fatalf("第 %d 项应为 %q，实际 %q", i, entry, cfg.TrustedProxies[i])
		}
	}

	// 未配置时默认为空，即只信直连来源。
	defaults, err := load(nil, lookupFrom(nil))
	if err != nil {
		t.Fatalf("解析默认配置失败: %v", err)
	}
	if len(defaults.TrustedProxies) != 0 {
		t.Fatalf("默认不应有可信代理，实际 %v", defaults.TrustedProxies)
	}
}
