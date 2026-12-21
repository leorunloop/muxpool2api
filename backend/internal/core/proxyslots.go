package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

// proxy_slots 持久化在 accounts/settings.json 中，按当前规范
// 现有实现 的字段口径保持一致：
//
//   - `proxy_slot_seq` 是只增不减的编号计数器；
//   - 每个槽的 id 由该计数器签发，账号持久化它绑定的 id；
//   - 账号的 proxy 是派生值，绑定关系以 proxySlot 为唯一事实来源。
const (
	// KeyProxySlots 是槽列表键。
	KeyProxySlots = "proxy_slots"
	// KeyProxySlotSeq 是编号计数器键。
	KeyProxySlotSeq = "proxy_slot_seq"
)

// proxySlotsStorageMu 串行化 settings.json 中槽列表的读-改-写。
//
// core.Settings 的锁只覆盖单次 Load/Save，覆盖不到「读出来、改、写回去」
// 这一段；面板的 save 与 test 并发时会互相覆盖，所以这里再加一把粗粒度锁。
var proxySlotsStorageMu sync.Mutex

var slotIDPattern = regexp.MustCompile(`^slot-(\d+)$`)

var knownSlotFields = map[string]bool{
	"id":           true,
	"name":         true,
	"url":          true,
	"enabled":      true,
	"ip":           true,
	"country":      true,
	"country_code": true,
	"ip_type":      true,
	"isp":          true,
	"asn":          true,
	"probed_at":    true,
}

// ProxySlot 是一个代理槽。
//
// 已知字段严格按当前规范`_clean_slot_entry`；Extra 保存未知扩展字段，
// 面板升级或第三方写入的附加键在 Go 读写一轮后仍然原样存在。
type ProxySlot struct {
	ID          string                     `json:"id"`
	Name        string                     `json:"name"`
	URL         string                     `json:"url"`
	Enabled     bool                       `json:"enabled"`
	IP          string                     `json:"ip"`
	Country     string                     `json:"country"`
	CountryCode string                     `json:"country_code"`
	IPType      string                     `json:"ip_type"`
	ISP         string                     `json:"isp"`
	ASN         string                     `json:"asn"`
	ProbedAt    int64                      `json:"probed_at"`
	Extra       map[string]json.RawMessage `json:"-"`
}

// ToMap 输出面板视图使用的对象；未知扩展字段一并带出。
func (s ProxySlot) ToMap() map[string]any {
	out := make(map[string]any, len(knownSlotFields)+len(s.Extra))
	out["id"] = s.ID
	out["name"] = s.Name
	out["url"] = s.URL
	out["enabled"] = s.Enabled
	out["ip"] = s.IP
	out["country"] = s.Country
	out["country_code"] = s.CountryCode
	out["ip_type"] = s.IPType
	out["isp"] = s.ISP
	out["asn"] = s.ASN
	out["probed_at"] = s.ProbedAt
	for key, value := range s.Extra {
		if knownSlotFields[key] || key == "bound" || key == "label" {
			continue
		}
		out[key] = value
	}
	return out
}

// MarshalJSON 让 ProxySlot 直接序列化时也保留扩展字段。
func (s ProxySlot) MarshalJSON() ([]byte, error) {
	return json.Marshal(s.ToMap())
}

// UnmarshalJSON 按 Python 的清洗口径解析一个槽对象（含扩展字段）。
func (s *ProxySlot) UnmarshalJSON(data []byte) error {
	parsed, ok := cleanSlotFromRaw(data, "")
	if !ok {
		return errors.New("invalid proxy slot")
	}
	*s = parsed
	return nil
}

// NormalizeProxyURL 把用户/厂商代理串归一成标准 http://[user:pass@]host:port。
//
// 支持 `host:port:user:pass`、`http://host:port:user:pass`、
// `user:pass@host:port` 与标准 URL；与 Python normalize_proxy_url 一致。
func NormalizeProxyURL(raw string) string {
	value := strings.TrimSpace(raw)
	if value == "" {
		return ""
	}
	scheme := "http"
	if idx := strings.Index(value, "://"); idx >= 0 {
		scheme = strings.ToLower(strings.TrimSpace(value[:idx]))
		if scheme == "" {
			scheme = "http"
		}
		value = strings.TrimSpace(value[idx+3:])
	}
	parts := strings.Split(value, ":")
	if len(parts) == 4 && isASCIIDigits(parts[1]) {
		return fmt.Sprintf("%s://%s:%s@%s:%s", scheme, parts[2], parts[3], parts[0], parts[1])
	}
	return scheme + "://" + value
}

// CleanProxySlotRaw 解析并清洗一个原始 JSON 槽对象；非对象或缺少可用 URL
// 时返回 false，与 Python `_clean_slot_entry` 返回 None 对应。
func CleanProxySlotRaw(raw json.RawMessage, fallbackID string) (ProxySlot, bool) {
	return cleanSlotFromRaw(raw, fallbackID)
}

func cleanSlotFromRaw(raw json.RawMessage, fallbackID string) (ProxySlot, bool) {
	fields := RawObject(raw)
	if fields == nil {
		return ProxySlot{}, false
	}
	urlRaw, ok := fields["url"]
	if !ok {
		return ProxySlot{}, false
	}
	url := NormalizeProxyURL(rawTextValue(urlRaw))
	if url == "" {
		return ProxySlot{}, false
	}

	id := strings.TrimSpace(rawTextValue(fields["id"]))
	if id == "" {
		id = fallbackID
	}

	enabled := true
	if enabledRaw, ok := fields["enabled"]; ok {
		var flag bool
		if err := json.Unmarshal(enabledRaw, &flag); err == nil {
			enabled = flag
		}
	}

	slot := ProxySlot{
		ID:          id,
		Name:        strings.TrimSpace(rawTextValue(fields["name"])),
		URL:         url,
		Enabled:     enabled,
		IP:          strings.TrimSpace(rawTextValue(fields["ip"])),
		Country:     strings.TrimSpace(rawTextValue(fields["country"])),
		CountryCode: strings.ToUpper(strings.TrimSpace(rawTextValue(fields["country_code"]))),
		IPType:      strings.ToLower(strings.TrimSpace(rawTextValue(fields["ip_type"]))),
		ISP:         strings.TrimSpace(rawTextValue(fields["isp"])),
		ASN:         strings.TrimSpace(rawTextValue(fields["asn"])),
		ProbedAt:    rawInt64Value(fields["probed_at"]),
	}
	for key, value := range fields {
		if knownSlotFields[key] {
			continue
		}
		if slot.Extra == nil {
			slot.Extra = make(map[string]json.RawMessage)
		}
		slot.Extra[key] = value
	}
	return slot, true
}

// rawTextValue 模仿 Python `str(value or "")`：字符串原样，数字/布尔转文本。
func rawTextValue(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return text
	}
	var generic any
	if err := json.Unmarshal(raw, &generic); err != nil {
		return ""
	}
	switch value := generic.(type) {
	case nil:
		return ""
	case bool:
		if value {
			return "True"
		}
		return "False"
	case float64:
		return strconv.FormatFloat(value, 'f', -1, 64)
	default:
		return fmt.Sprint(value)
	}
}

// rawInt64Value 容忍数字、数字字符串与布尔，解析失败按 0 处理。
func rawInt64Value(raw json.RawMessage) int64 {
	if len(raw) == 0 {
		return 0
	}
	var number int64
	if err := json.Unmarshal(raw, &number); err == nil {
		return number
	}
	var floating float64
	if err := json.Unmarshal(raw, &floating); err == nil {
		return int64(floating) //nolint:gosec // 探测时间戳只会是合理范围内的秒值
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		text = strings.TrimSpace(text)
		if parsed, err := strconv.ParseInt(text, 10, 64); err == nil {
			return parsed
		}
		if parsed, err := strconv.ParseFloat(text, 64); err == nil {
			return int64(parsed) //nolint:gosec // 同上，仅用于探测时间戳
		}
	}
	return 0
}

func isASCIIDigits(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// ProxySlots 返回全部已配置槽（按存储顺序，URL 去重，补齐 legacy id）。
func ProxySlots(dir string) []ProxySlot {
	data, err := OpenSettings(dir).Load()
	if err != nil {
		return []ProxySlot{}
	}
	stored := RawArray(data, KeyProxySlots)
	out := make([]ProxySlot, 0, len(stored))
	seen := make(map[string]bool, len(stored))
	for _, raw := range stored {
		slot, ok := cleanSlotFromRaw(raw, "")
		if !ok || seen[slot.URL] {
			continue
		}
		seen[slot.URL] = true
		if slot.ID == "" {
			slot.ID = nextSlotID(out)
		}
		out = append(out, slot)
	}
	return out
}

// SetProxySlots 整体替换槽列表；入参按 ProxySlot 传入，未知扩展字段随
// Extra 一起无损保留。
//
// id 由只增计数器签发；空 id 或与本次已清洗项冲突时分配新 id，从而不会
// 让一个旧账号因为 id 被回收而静默绑到新槽上。
func SetProxySlots(dir string, slots []ProxySlot) ([]ProxySlot, error) {
	proxySlotsStorageMu.Lock()
	defer proxySlotsStorageMu.Unlock()

	normalized := make([]ProxySlot, 0, len(slots))
	for _, slot := range slots {
		if cleaned, ok := normalizeTypedSlot(slot); ok {
			normalized = append(normalized, cleaned)
		}
	}

	settings := OpenSettings(dir)
	data, err := settings.Load()
	if err != nil {
		return nil, err
	}
	stored := RawArray(data, KeyProxySlots)
	seq := int64(slotSequence(data))
	for _, raw := range stored {
		if number, ok := slotIDNumber(raw); ok && number > seq {
			seq = number
		}
	}
	for _, slot := range slots {
		if number, ok := slotIDNumberOf(slot.ID); ok && number > seq {
			seq = number
		}
	}
	if int64(len(stored)) > seq {
		seq = int64(len(stored))
	}

	cleaned := make([]ProxySlot, 0, len(normalized))
	seen := make(map[string]bool, len(normalized))
	for _, slot := range normalized {
		if seen[slot.URL] {
			continue
		}
		seen[slot.URL] = true
		if slot.ID == "" || slotIDTaken(cleaned, slot.ID) {
			seq++
			slot.ID = fmt.Sprintf("slot-%d", seq)
		}
		cleaned = append(cleaned, slot)
	}
	if err := setRaw(data, KeyProxySlots, cleaned); err != nil {
		return nil, err
	}
	if err := setRaw(data, KeyProxySlotSeq, seq); err != nil {
		return nil, err
	}
	if err := settings.Save(data); err != nil {
		return nil, err
	}
	return cleaned, nil
}

// normalizeTypedSlot 把调用方给的 ProxySlot 再按 Python 清洗口径归一。
func normalizeTypedSlot(slot ProxySlot) (ProxySlot, bool) {
	encoded, err := json.Marshal(slot.ToMap())
	if err != nil {
		return ProxySlot{}, false
	}
	return cleanSlotFromRaw(encoded, "")
}

// FindProxySlot 按 id 查找槽；找不到返回 nil。
func FindProxySlot(dir, slotID string) *ProxySlot {
	slotID = strings.TrimSpace(slotID)
	if slotID == "" {
		return nil
	}
	for _, slot := range ProxySlots(dir) {
		if slot.ID == slotID {
			found := slot
			return &found
		}
	}
	return nil
}

// UpdateProxySlot 把 fields 合并进一个槽并落盘；找不到返回 (nil, nil)。
//
// 读-改-写整体持锁，避免和面板 save 互相覆盖。未知扩展字段保留。
func UpdateProxySlot(dir, slotID string, fields map[string]any) (*ProxySlot, error) {
	slotID = strings.TrimSpace(slotID)
	if slotID == "" {
		return nil, nil
	}
	proxySlotsStorageMu.Lock()
	defer proxySlotsStorageMu.Unlock()

	slots := ProxySlots(dir)
	foundIndex := -1
	for index := range slots {
		if slots[index].ID == slotID {
			foundIndex = index
			break
		}
	}
	if foundIndex < 0 {
		return nil, nil
	}
	entry := slots[foundIndex].ToMap()
	for key, value := range fields {
		entry[key] = value
	}
	encoded, err := json.Marshal(entry)
	if err != nil {
		return nil, fmt.Errorf("序列化代理槽失败: %w", err)
	}
	updated, ok := cleanSlotFromRaw(encoded, slotID)
	if !ok {
		return nil, errors.New("merged proxy slot is invalid")
	}
	slots[foundIndex] = updated

	settings := OpenSettings(dir)
	data, err := settings.Load()
	if err != nil {
		return nil, err
	}
	if err := setRaw(data, KeyProxySlots, slots); err != nil {
		return nil, err
	}
	if err := settings.Save(data); err != nil {
		return nil, err
	}
	return &updated, nil
}

// SlotLabel 返回槽的显示名：运维填写的 name，否则按出口生成，最后退回 id。
func SlotLabel(entry ProxySlot) string {
	if name := strings.TrimSpace(entry.Name); name != "" {
		return name
	}
	if auto := ProxySlotName(entry.Country, entry.IPType); auto != "" {
		return auto
	}
	return entry.ID
}

// ProxySlotName 按出口国家与地址类型生成默认名，例如「美国 住宅」。
func ProxySlotName(country, ipType string) string {
	where := strings.TrimSpace(country)
	if where == "" {
		return ""
	}
	kind := ""
	switch strings.ToLower(strings.TrimSpace(ipType)) {
	case "residential":
		kind = "住宅"
	case "datacenter":
		kind = "机房"
	}
	if kind == "" {
		return where
	}
	return where + " " + kind
}

// ProxySlotCounts 统计每个槽绑定的启用账号数。
func ProxySlotCounts(pool *Pool) map[string]int {
	counts := map[string]int{}
	if pool == nil {
		return counts
	}
	for _, account := range pool.Accounts() {
		if account.ProxySlot != "" && account.Enabled {
			counts[account.ProxySlot]++
		}
	}
	return counts
}

// ProxySlotsView 渲染面板视图：槽字段 + bound + label，保持存储顺序。
func ProxySlotsView(slots []ProxySlot, counts map[string]int) []map[string]any {
	out := make([]map[string]any, 0, len(slots))
	for _, slot := range slots {
		item := slot.ToMap()
		item["bound"] = counts[slot.ID]
		item["label"] = SlotLabel(slot)
		out = append(out, item)
	}
	return out
}

// ApplyProxySlots 按槽列表重算账号的派生出站代理。
//
// 绑定指向已删除或已禁用槽的账号会被解绑（proxySlot 与 proxy 都清空）
// 并计入返回值；其余绑定账号的 proxy 更新为槽的 url。有变化的账号立即
// 通过 Account.Save 原子落盘，与 Python apply_proxy_slots 的职责相当。
func ApplyProxySlots(pool *Pool, slots []ProxySlot) int {
	if pool == nil {
		return 0
	}
	enabled := make(map[string]string, len(slots))
	for _, slot := range slots {
		if slot.Enabled && slot.ID != "" {
			enabled[slot.ID] = slot.URL
		}
	}
	unbound := 0
	pool.mu.Lock()
	defer pool.mu.Unlock()
	for _, account := range pool.accounts {
		if account == nil || account.ProxySlot == "" {
			continue
		}
		if url, ok := enabled[account.ProxySlot]; ok {
			if account.Proxy != url {
				account.Proxy = url
				_ = account.Save(pool.dir)
			}
			continue
		}
		account.ProxySlot = ""
		account.Proxy = ""
		unbound++
		_ = account.Save(pool.dir)
	}
	return unbound
}

func nextSlotID(existing []ProxySlot) string {
	var highest int64
	for _, entry := range existing {
		if number, ok := slotIDNumberOf(entry.ID); ok && number > highest {
			highest = number
		}
	}
	return fmt.Sprintf("slot-%d", highest+1)
}

func slotIDNumber(raw json.RawMessage) (int64, bool) {
	fields := RawObject(raw)
	if fields == nil {
		return 0, false
	}
	return slotIDNumberOf(strings.TrimSpace(rawTextValue(fields["id"])))
}

func slotIDNumberOf(id string) (int64, bool) {
	match := slotIDPattern.FindStringSubmatch(id)
	if match == nil {
		return 0, false
	}
	number, err := strconv.ParseInt(match[1], 10, 64)
	if err != nil {
		return 0, false
	}
	return number, true
}

func slotIDTaken(slots []ProxySlot, id string) bool {
	for _, entry := range slots {
		if entry.ID == id {
			return true
		}
	}
	return false
}

func slotSequence(data map[string]json.RawMessage) int {
	return int(rawInt64Value(data[KeyProxySlotSeq]))
}
