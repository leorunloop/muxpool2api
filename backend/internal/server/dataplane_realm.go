package server

import (
	"encoding/json"
	"strings"

	"muxpool2api/backend/internal/core"
	"muxpool2api/backend/internal/provider/codearts"
	"muxpool2api/backend/internal/provider/doubaowork"
	"muxpool2api/backend/internal/provider/quwork"
	"muxpool2api/backend/internal/provider/trae"
)

// realmSelectable 报告这个出口现在能不能被选为默认出口（按当前规范
// _realm_selectable）：intl/cn 永远可用；codearts/quwork/trae 只有已启用
// 时才可选，避免持久化一个被关闭的出口后所有未绑定 Key 的请求落到 503。
func (d *DataPlane) realmSelectable(realm string) bool {
	if d == nil || d.cfg == nil {
		return realm == core.RealmIntl || realm == core.RealmCN
	}
	switch realm {
	case core.RealmIntl, core.RealmCN:
		return true
	case realmAuto:
		// 虚拟出口只在自动池开启且至少有一个可调度账号时才可选，
		// 否则持久化 auto 会让所有未绑定 Key 的请求直接落到 503。
		return d.autoPoolReady()
	case realmCodeArts:
		return codearts.LoadConfig(d.cfg.AccountsDir).Enabled
	case realmQuWork:
		return quwork.LoadConfig(d.cfg.AccountsDir).Enabled
	case realmDoubaoWork:
		return doubaowork.LoadConfig(d.cfg.AccountsDir).Enabled
	case realmTrae:
		return trae.LoadConfig(d.settings, d.cfg.AccountsDir).Enabled
	default:
		return false
	}
}

// realmOptions 返回 /realm 的选项列表，顺序与 Python realm_options() 一致。
func (d *DataPlane) realmOptions() []string {
	options := make([]string, 0, 6)
	if d.realmSelectable(realmAuto) {
		options = append(options, realmAuto)
	}
	options = append(options, core.RealmIntl, core.RealmCN)
	for _, realm := range []string{realmCodeArts, realmQuWork, realmDoubaoWork, realmTrae} {
		if d.realmSelectable(realm) {
			options = append(options, realm)
		}
	}
	return options
}

func realmOptionContains(options []string, realm string) bool {
	for _, item := range options {
		if item == realm {
			return true
		}
	}
	return false
}

// mirrorRealmToSettings 把当前默认出口记进 settings.json 的 active_realm 键。
// active_realm.json 仍是第一读写源；这份镜像只是让设置
// 文件同样可观察、可在 settings.json 里找到出口选择。失败只记日志，不把
// 已经成功的默认出口切换回报成失败。
func (d *DataPlane) mirrorRealmToSettings(realm string) {
	if d == nil || d.settings == nil {
		return
	}
	data, err := d.settings.Load()
	if err != nil {
		d.logger.Warn("读取 settings.json 失败，跳过默认出口镜像", "err", err)
		return
	}
	raw, err := json.Marshal(realm)
	if err != nil {
		return
	}
	data["active_realm"] = raw
	if err := d.settings.Save(data); err != nil {
		d.logger.Warn("默认出口镜像写入 settings.json 失败", "err", err)
	}
}

// realmFromSettings 在 active_realm.json 缺失时，从 settings.json 的
// active_realm 镜像兜底读取。
func (d *DataPlane) realmFromSettings() string {
	if d == nil || d.settings == nil {
		return ""
	}
	data, err := d.settings.Load()
	if err != nil {
		return ""
	}
	raw, ok := data["active_realm"]
	if !ok || len(raw) == 0 {
		return ""
	}
	var realm string
	if json.Unmarshal(raw, &realm) != nil {
		return ""
	}
	return strings.TrimSpace(realm)
}
