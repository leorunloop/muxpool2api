package protocol

import "strings"

// trimPath 去掉查询串与末尾斜杠，便于路径判定。
func trimPath(path string) string {
	p := path
	if idx := strings.IndexByte(p, '?'); idx >= 0 {
		p = p[:idx]
	}
	return strings.TrimRight(p, "/")
}

// IsResponsesPath 判断是否为 /responses（含 /v1 前缀与无前缀别名）。
func IsResponsesPath(path string) bool {
	p := trimPath(path)
	if p != "/responses" && !strings.HasSuffix(p, "/responses") {
		return false
	}
	// /responses/compact 不算普通 responses。
	return !strings.HasSuffix(p, "/responses/compact")
}

// IsChatCompletionsPath 判断是否为 chat/completions。
func IsChatCompletionsPath(path string) bool {
	return strings.HasSuffix(trimPath(path), "/chat/completions")
}

// IsCompletionsPath 判断是否为 legacy completions（不含 chat 变体）。
func IsCompletionsPath(path string) bool {
	p := trimPath(path)
	if strings.HasSuffix(p, "/chat/completions") {
		return false
	}
	return p == "/completions" || strings.HasSuffix(p, "/completions")
}

// IsModelsPath 判断是否为模型目录路径。
func IsModelsPath(path string) bool {
	p := trimPath(path)
	if strings.HasSuffix(p, "/chat/completions") || strings.HasSuffix(p, "/completions") {
		return false
	}
	return p == "/models" || strings.HasSuffix(p, "/models")
}

// IsRealmPath 判断是否为 realm 读写路径。
func IsRealmPath(path string) bool {
	p := trimPath(path)
	return p == "/realm" || strings.HasSuffix(p, "/realm")
}

// IsAccountsPath 判断是否为账号控制面路径。
func IsAccountsPath(path string) bool {
	p := trimPath(path)
	return p == "/accounts" || strings.HasPrefix(p, "/accounts/") || strings.HasSuffix(p, "/accounts")
}
