package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func loadSettingsMap(t *testing.T, dir string) map[string]json.RawMessage {
	t.Helper()
	data, err := OpenSettings(dir).Load()
	if err != nil {
		t.Fatalf("读取设置失败: %v", err)
	}
	return data
}

func TestCleanProxySlotDefaultsAndExtra(t *testing.T) {
	raw := json.RawMessage(`{
		"url": "203.0.113.9:8080:alice:s3cret",
		"name": "  Tokyo  ",
		"country_code": "jp",
		"ip_type": "DATACENTER",
		"probed_at": "42",
		"enabled": false,
		"zone": "ap-east"
	}`)
	slot, ok := CleanProxySlotRaw(raw, "")
	if !ok {
		t.Fatal("有效槽被判为无效")
	}
	wantURL := "http://" + "alice" + ":" + "s3cret" + "@203.0.113.9:8080"
	if slot.URL != wantURL {
		t.Fatalf("URL 归一化错误: %q", slot.URL)
	}
	if slot.Name != "Tokyo" || slot.CountryCode != "JP" || slot.IPType != "datacenter" {
		t.Fatalf("字段清洗错误: %+v", slot)
	}
	if slot.Enabled {
		t.Fatal("enabled=false 未生效")
	}
	if slot.ProbedAt != 42 {
		t.Fatalf("probed_at 解析错误: %d", slot.ProbedAt)
	}
	encoded, err := json.Marshal(slot)
	if err != nil {
		t.Fatalf("序列化槽失败: %v", err)
	}
	var roundTrip map[string]any
	if err := json.Unmarshal(encoded, &roundTrip); err != nil {
		t.Fatalf("反序列化槽失败: %v", err)
	}
	if roundTrip["zone"] != "ap-east" {
		t.Fatalf("未知扩展字段丢失: %v", roundTrip["zone"])
	}
	if _, ok := CleanProxySlotRaw(json.RawMessage(`{"name":"no url"}`), ""); ok {
		t.Fatal("缺少 URL 的槽应被拒绝")
	}
	if _, ok := CleanProxySlotRaw(json.RawMessage(`[]`), ""); ok {
		t.Fatal("数组不应被当成槽对象")
	}
	defaults, ok := CleanProxySlotRaw(json.RawMessage(`{"url":"example.com:8000"}`), "")
	if !ok || !defaults.Enabled {
		t.Fatalf("enabled 默认值应为 true: %+v", defaults)
	}
}

func TestSetProxySlotsPreservesOtherSettingsAndAtomicWrite(t *testing.T) {
	dir := t.TempDir()
	original := `{
  "api_key": "sk-panel",
  "panel_password_rounds": 120000,
  "custom": {"nested": 1},
  "proxy_slot_seq": 7
}` + "\n"
	if err := os.WriteFile(SettingsPath(dir), []byte(original), 0o600); err != nil {
		t.Fatalf("写入设置失败: %v", err)
	}

	saved, err := SetProxySlots(dir, []ProxySlot{{URL: "http://127.0.0.1:8001", Name: "first", Enabled: true}})
	if err != nil {
		t.Fatalf("保存槽失败: %v", err)
	}
	if len(saved) != 1 || saved[0].ID != "slot-8" {
		t.Fatalf("编号签发错误: %+v", saved)
	}

	data := loadSettingsMap(t, dir)
	if RawString(data, "api_key") != "sk-panel" {
		t.Fatal("settings.json 其它键被破坏")
	}
	if RawInt(data, "panel_password_rounds", 0) != 120000 {
		t.Fatal("settings.json 数值键被破坏")
	}
	custom := RawObject(data["custom"])
	if custom == nil || string(custom["nested"]) != "1" {
		t.Fatal("settings.json 嵌套对象被破坏")
	}
	if RawInt(data, KeyProxySlotSeq, 0) != 8 {
		t.Fatalf("proxy_slot_seq 应为 8，实际 %d", RawInt(data, KeyProxySlotSeq, 0))
	}

	reloaded := ProxySlots(dir)
	if len(reloaded) != 1 || reloaded[0].URL != "http://127.0.0.1:8001" || reloaded[0].ID != "slot-8" {
		t.Fatalf("重读槽不一致: %+v", reloaded)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("读取目录失败: %v", err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "settings.json.tmp") {
			t.Fatalf("原子写残留临时文件: %s", entry.Name())
		}
	}

	// 原样再存一次：id 稳定，计数器不再增长。
	second, err := SetProxySlots(dir, reloaded)
	if err != nil {
		t.Fatalf("第二次保存失败: %v", err)
	}
	if second[0].ID != "slot-8" {
		t.Fatalf("稳定 id 被改写: %+v", second)
	}
	if seq := RawInt(loadSettingsMap(t, dir), KeyProxySlotSeq, 0); seq != 8 {
		t.Fatalf("计数器不应回落: %d", seq)
	}
}

func TestProxySlotsLegacyIDsAndURLDedup(t *testing.T) {
	dir := t.TempDir()
	legacy := `{"proxy_slots":[
		{"url":"http://127.0.0.1:9001"},
		{"url":"http://127.0.0.1:9001","name":"dup"},
		{"url":"http://127.0.0.1:9002"}
	]}` + "\n"
	if err := os.WriteFile(SettingsPath(dir), []byte(legacy), 0o600); err != nil {
		t.Fatalf("写入设置失败: %v", err)
	}
	slots := ProxySlots(dir)
	if len(slots) != 2 {
		t.Fatalf("URL 去重失败: %+v", slots)
	}
	if slots[0].ID != "slot-1" || slots[1].ID != "slot-2" {
		t.Fatalf("legacy id 补号错误: %+v", slots)
	}
}

func TestFindUpdateProxySlot(t *testing.T) {
	dir := t.TempDir()
	saved, err := SetProxySlots(dir, []ProxySlot{{
		URL:     "http://127.0.0.1:8100",
		Name:    "one",
		Enabled: true,
		Extra:   map[string]json.RawMessage{"zone": json.RawMessage(`"eu"`)},
	}})
	if err != nil {
		t.Fatalf("保存槽失败: %v", err)
	}
	id := saved[0].ID
	found := FindProxySlot(dir, id)
	if found == nil || found.URL != "http://127.0.0.1:8100" {
		t.Fatalf("查找失败: %+v", found)
	}
	if FindProxySlot(dir, "slot-404") != nil || FindProxySlot(dir, "  ") != nil {
		t.Fatal("不存在的槽应返回 nil")
	}

	updated, err := UpdateProxySlot(dir, id, map[string]any{
		"ip":        "203.0.113.7",
		"country":   "日本",
		"probed_at": 1234,
	})
	if err != nil {
		t.Fatalf("更新失败: %v", err)
	}
	if updated == nil || updated.IP != "203.0.113.7" || updated.ProbedAt != 1234 {
		t.Fatalf("更新结果错误: %+v", updated)
	}
	encoded, err := json.Marshal(updated)
	if err != nil {
		t.Fatalf("序列化更新结果失败: %v", err)
	}
	var object map[string]any
	if err := json.Unmarshal(encoded, &object); err != nil {
		t.Fatalf("反序列化更新结果失败: %v", err)
	}
	if object["zone"] != "eu" {
		t.Fatalf("更新时未知字段丢失: %v", object["zone"])
	}
	missing, err := UpdateProxySlot(dir, "slot-404", map[string]any{"ip": "1.2.3.4"})
	if err != nil || missing != nil {
		t.Fatalf("更新不存在的槽应返回 (nil,nil): %+v %v", missing, err)
	}
}

func TestApplyProxySlotsUnbindCount(t *testing.T) {
	dir := t.TempDir()
	pool := NewPool(dir)
	accounts := []*Account{
		NewAPIKeyAccount("a1", "ck_1", "a1"),
		NewAPIKeyAccount("a2", "ck_2", "a2"),
		NewAPIKeyAccount("a3", "ck_3", "a3"),
		NewAPIKeyAccount("a4", "ck_4", "a4"),
	}
	accounts[0].ProxySlot = "slot-1"
	accounts[0].Proxy = "http://old:1"
	accounts[1].ProxySlot = "slot-2"
	accounts[1].Proxy = "http://old:2"
	accounts[2].ProxySlot = "slot-3"
	accounts[2].Proxy = "http://old:3"
	accounts[3].Proxy = "http://manual:4"
	for _, account := range accounts {
		if err := pool.Add(account); err != nil {
			t.Fatalf("加入账号失败: %v", err)
		}
	}

	slots := []ProxySlot{
		{ID: "slot-1", URL: "http://127.0.0.1:8201", Enabled: true},
		{ID: "slot-2", URL: "http://127.0.0.1:8202", Enabled: false},
	}
	if unbound := ApplyProxySlots(pool, slots); unbound != 2 {
		t.Fatalf("解绑计数错误: %d", unbound)
	}
	if got := pool.Get("a1").Proxy; got != "http://127.0.0.1:8201" {
		t.Fatalf("绑定槽的账号未应用新 URL: %q", got)
	}
	for _, uid := range []string{"a2", "a3"} {
		account := pool.Get(uid)
		if account.ProxySlot != "" || account.Proxy != "" {
			t.Fatalf("%s 应被解绑: proxySlot=%q proxy=%q", uid, account.ProxySlot, account.Proxy)
		}
	}
	if got := pool.Get("a4").Proxy; got != "http://manual:4" {
		t.Fatalf("未绑定账号的手工代理不应改动: %q", got)
	}

	reloaded := NewPool(dir)
	if err := reloaded.Load(); err != nil {
		t.Fatalf("重载账号池失败: %v", err)
	}
	if account := reloaded.Get("a1"); account.Proxy != "http://127.0.0.1:8201" || account.ProxySlot != "slot-1" {
		t.Fatalf("a1 绑定未落盘: %+v", account)
	}
	if account := reloaded.Get("a2"); account.ProxySlot != "" || account.Proxy != "" {
		t.Fatalf("a2 解绑未落盘: %+v", account)
	}
}

func TestProxySlotsViewShape(t *testing.T) {
	slots := []ProxySlot{
		{ID: "slot-1", Country: "美国", IPType: "residential"},
		{ID: "slot-2", Name: "备用", Country: "日本", IPType: "datacenter"},
	}
	counts := map[string]int{"slot-1": 3}
	view := ProxySlotsView(slots, counts)
	if len(view) != 2 {
		t.Fatalf("视图长度错误: %d", len(view))
	}
	if view[0]["bound"] != 3 || view[0]["label"] != "美国 住宅" {
		t.Fatalf("视图绑定/标签错误: %+v", view[0])
	}
	if view[1]["bound"] != 0 || view[1]["label"] != "备用" {
		t.Fatalf("视图第二项错误: %+v", view[1])
	}
	if empty := ProxySlotsView(nil, nil); empty == nil {
		t.Fatal("空视图应为空数组而不是 nil")
	}
}

func TestProxySlotLabelFallsBackToID(t *testing.T) {
	if got := SlotLabel(ProxySlot{ID: "slot-9"}); got != "slot-9" {
		t.Fatalf("无 name/country 时应回退 id: %q", got)
	}
	if got := ProxySlotName("", "residential"); got != "" {
		t.Fatalf("无国家不应生成名字: %q", got)
	}
	dir := t.TempDir()
	if _, err := UpdateProxySlot(dir, "slot-1", map[string]any{"name": "x"}); err != nil {
		t.Fatalf("空目录更新不应报错: %v", err)
	}
	if path := filepath.Join(dir, "settings.json"); path == "" {
		t.Fatal("unreachable")
	}
}
