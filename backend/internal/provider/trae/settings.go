package trae

import (
	"encoding/json"
)

// MaskedConfig 按当前规范masked_config：设置页视图（不含任何密钥）。
func (m *Manager) MaskedConfig() map[string]any {
	cfg := m.Config()
	return map[string]any{
		"enabled":                cfg.Enabled,
		"auto_checkin":           cfg.AutoCheckin,
		"max_concurrent":         cfg.MaxConcurrent,
		"timeout_seconds":        cfg.TimeoutSeconds,
		"stream_timeout_seconds": cfg.StreamTimeoutSeconds,
		"models_ttl_seconds":     cfg.ModelsTTLSeconds,
		"balance_ttl_seconds":    cfg.BalanceTTLSeconds,
		"configured":             cfg.Enabled,
		"core_url":               coreURL(),
		"stats":                  m.pool.Stats(),
	}
}

// SaveConfigPatch 合并面板提交的 trae 段（只认 DEFAULTS 键）并写回 settings.json。
func (m *Manager) SaveConfigPatch(patch map[string]any) (Config, error) {
	current := m.Config()
	merged := map[string]any{
		"enabled":                current.Enabled,
		"auto_checkin":           current.AutoCheckin,
		"max_concurrent":         current.MaxConcurrent,
		"timeout_seconds":        current.TimeoutSeconds,
		"stream_timeout_seconds": current.StreamTimeoutSeconds,
		"models_ttl_seconds":     current.ModelsTTLSeconds,
		"balance_ttl_seconds":    current.BalanceTTLSeconds,
	}
	for key := range merged {
		if v, ok := patch[key]; ok {
			merged[key] = v
		}
	}
	cfg := normalizeConfig(merged, m.accountsDir)
	section, err := json.Marshal(map[string]any{
		"enabled":                cfg.Enabled,
		"auto_checkin":           cfg.AutoCheckin,
		"max_concurrent":         cfg.MaxConcurrent,
		"timeout_seconds":        cfg.TimeoutSeconds,
		"stream_timeout_seconds": cfg.StreamTimeoutSeconds,
		"models_ttl_seconds":     cfg.ModelsTTLSeconds,
		"balance_ttl_seconds":    cfg.BalanceTTLSeconds,
	})
	if err != nil {
		return cfg, err
	}
	data, err := m.settings.Load()
	if err != nil {
		return cfg, err
	}
	data["trae"] = section
	if err := m.settings.Save(data); err != nil {
		return cfg, err
	}
	m.pool.SetMaxConcurrent(cfg.MaxConcurrent)
	return cfg, nil
}
