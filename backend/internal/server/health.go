package server

import (
	"encoding/json"
	"net/http"

	"muxpool2api/backend/internal/core"
)

// realmReadiness 是单个 realm 的账号就绪情况。
type realmReadiness struct {
	Accounts      int `json:"accounts"`
	AccountsReady int `json:"accounts_ready"`
}

// restrictionState 是风控 hold 的当前状态。
type restrictionState struct {
	Held           bool `json:"held"`
	HoldRemainingS int  `json:"hold_remaining_s"`
}

// healthResponse 按当前规范 /health 的关键字段。
type healthResponse struct {
	OK             bool                      `json:"ok"`
	Status         string                    `json:"status"`
	Service        string                    `json:"service"`
	Backend        string                    `json:"backend"`
	Realm          string                    `json:"realm"`
	CryptoOK       bool                      `json:"crypto_ok"`
	APIKeyRequired bool                      `json:"api_key_required"`
	Accounts       int                       `json:"accounts"`
	AccountsReady  int                       `json:"accounts_ready"`
	Realms         map[string]realmReadiness `json:"realms"`
	Restriction    restrictionState          `json:"restriction"`
}

// handleHealth 返回健康检查结果。
//
// 字段同时满足 M0 契约（status/service/backend）按当前规范兼容字段
// （ok/realm/crypto_ok/api_key_required/accounts/accounts_ready），探针与前端
// 都无需改动；CodeArts/QuWork/Trae/媒体等子系统同样由 Go 原生承接，这里填入
// 各自的真实账号数与就绪数。
func (g *Gateway) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		g.notFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", CacheNoStore)

	resp := healthResponse{
		OK:             true,
		Status:         "ok",
		Service:        ServiceName,
		Backend:        BackendName,
		CryptoOK:       true,
		APIKeyRequired: g.apiKeyRequired(),
		Realms:         map[string]realmReadiness{},
	}
	resp.Realm = g.activeRealm()
	g.fillReadiness(&resp)
	writeJSON(w, http.StatusOK, resp)
}

// fillReadiness 填入账号池按 realm 的就绪数量与风控 hold 状态。
//
// ready 的判定与调度一致（enabled 且未过期、未处于冷却/restricted），因此它与
// /v1/chat/completions 是否可能立刻成功是同一个口径。
func (g *Gateway) fillReadiness(resp *healthResponse) {
	if g.data == nil {
		return
	}
	if g.data.pool != nil {
		accounts := g.data.pool.Accounts()
		resp.Accounts = len(accounts)
		for _, acc := range accounts {
			if acc == nil {
				continue
			}
			entry := resp.Realms[acc.Realm]
			entry.Accounts++
			if acc.Ready("", g.data.now()) {
				entry.AccountsReady++
				resp.AccountsReady++
			}
			resp.Realms[acc.Realm] = entry
		}
	}
	// 已迁到 Go 的非 WorkBuddy 通道：真实账号数/就绪数。
	if n, ready := g.data.codeartsRealmStats(); n > 0 {
		entry := resp.Realms[realmCodeArts]
		entry.Accounts += n
		entry.AccountsReady += ready
		resp.Realms[realmCodeArts] = entry
		resp.Accounts += n
		resp.AccountsReady += ready
	}
	if n, ready := g.data.doubaoworkRealmStats(); n > 0 || ready > 0 {
		entry := resp.Realms[realmDoubaoWork]
		entry.Accounts += n
		entry.AccountsReady += ready
		resp.Realms[realmDoubaoWork] = entry
		resp.Accounts += n
		resp.AccountsReady += ready
	}
	if n, ready := g.data.quworkRealmStats(); n > 0 || ready > 0 {
		entry := resp.Realms[realmQuWork]
		entry.Accounts += n
		entry.AccountsReady += ready
		resp.Realms[realmQuWork] = entry
		resp.Accounts += n
		resp.AccountsReady += ready
	}
	if n, ready := g.data.traeRealmStats(); n > 0 {
		entry := resp.Realms[realmTrae]
		entry.Accounts += n
		entry.AccountsReady += ready
		resp.Realms[realmTrae] = entry
		resp.Accounts += n
		resp.AccountsReady += ready
	}
	if g.data.gov != nil {
		resp.Restriction.Held = g.data.gov.RestrictionHeld()
		if remaining := g.data.gov.RestrictionHoldRemaining(); remaining > 0 {
			resp.Restriction.HoldRemainingS = int(remaining.Seconds())
		}
	}
}

// activeRealm 读取当前生效 realm，读不到时按默认 intl。
func (g *Gateway) activeRealm() string {
	if g.data != nil {
		if realm := g.data.activeRealm(); realm != "" {
			return realm
		}
	}
	return "intl"
}

// apiKeyRequired 报告数据面是否要求 API Key。
//
// 判定顺序按当前规范一致：auth_disabled 为 true 时直接放行；否则按
// --api-key 明文 > 面板写入的 api_key > 账号池里的多 Key 判断。
func (g *Gateway) apiKeyRequired() bool {
	var data map[string]json.RawMessage
	if g.settings != nil {
		if loaded, err := g.settings.Load(); err == nil {
			data = loaded
			if core.RawBool(data, "auth_disabled") {
				return false
			}
		}
	}
	if g.cfg != nil && g.cfg.APIKey != "" {
		return true
	}
	if g.settings == nil {
		return false
	}
	if g.settings.APIKey() != "" {
		return true
	}
	if data == nil {
		return false
	}
	keys := core.RawArray(data, core.KeyAPIKeys)
	for _, raw := range keys {
		entry := core.RawObject(raw)
		if entry == nil || core.RawString(entry, "deleted_at") != "" {
			continue
		}
		if core.RawString(entry, "key") != "" {
			return true
		}
	}
	return false
}
