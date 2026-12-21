package config

import (
	"errors"
	"flag"
	"strings"
	"testing"
)

// TestLoadHelpReturnsFlagErrHelp 确认 --help 被识别为正常路径而非解析失败。
func TestLoadHelpReturnsFlagErrHelp(t *testing.T) {
	for _, arg := range []string{"--help", "-h"} {
		_, err := load([]string{arg}, func(string) (string, bool) { return "", false })
		if !errors.Is(err, flag.ErrHelp) {
			t.Fatalf("%s 应返回 flag.ErrHelp，实际 %v", arg, err)
		}
	}
}

// TestLoadUnknownFlagWrapsError 确认非法参数仍是错误（不是 ErrHelp）。
func TestLoadUnknownFlagWrapsError(t *testing.T) {
	_, err := load([]string{"--nope"}, func(string) (string, bool) { return "", false })
	if err == nil {
		t.Fatal("非法参数应返回错误")
	}
	if errors.Is(err, flag.ErrHelp) {
		t.Fatal("非法参数不应被当成 --help")
	}
}

// TestUsageCoversFlagsAndEnv 确认帮助文本包含全部参数与环境变量。
func TestUsageCoversFlagsAndEnv(t *testing.T) {
	usage := Usage()
	flags := []string{
		"-host", "-port", "-lan", "-api-key", "-accounts-dir",
		"-usage-dir", "-panel-password",
	}
	for _, flagName := range flags {
		if !strings.Contains(usage, flagName) {
			t.Fatalf("帮助文本缺少参数 %s", flagName)
		}
	}
	envs := []string{
		"HOST", "PORT", "API_KEY", "MUXPOOL2API_PROXY_KEY", "MUXPOOL2API_PROXY_API_KEY",
		"ACCOUNTS_DIR", "MUXPOOL2API_PROXY_USAGE_DIR", "MUXPOOL2API_FRONTEND_DIST",
	}
	for _, envName := range envs {
		if !strings.Contains(usage, envName) {
			t.Fatalf("帮助文本缺少环境变量 %s", envName)
		}
	}
	if !strings.Contains(usage, "用法") {
		t.Fatal("帮助文本缺少用法段落")
	}
}
