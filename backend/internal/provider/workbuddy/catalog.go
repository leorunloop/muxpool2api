package workbuddy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"muxpool2api/backend/internal/netx"
)

// catalogDefaultTTL 是未指定 TTL 时的缓存有效期，按当前规范
// `fetch_models` 的 300 秒保持一致。
const catalogDefaultTTL = 300 * time.Second

// catalogTimeout 是单次向上游拉取模型目录的超时。
const catalogTimeout = 20 * time.Second

// catalogMaxBody 限制模型目录响应体的读取上限，避免异常上游把内存打满。
const catalogMaxBody = 8 << 20

// catalogModelsPath 是上游模型目录的相对路径。
const catalogModelsPath = "/v1/models"

// catalogRedacted 是错误信息里替换凭证的占位串。
const catalogRedacted = "[redacted]"

// Model 是单个模型条目，字段对齐上游返回：id/object/created/owned_by 以及
// 其它未知字段原样保留在 Extra。
type Model struct {
	// ID 是模型标识，上游缺失时视为非法条目。
	ID string `json:"id"`
	// Object 是对象类型，上游缺省时补 "model"。
	Object string `json:"object,omitempty"`
	// Created 是上游给出的创建时间戳（秒），0 表示上游未给出。
	Created int64 `json:"created,omitempty"`
	// OwnedBy 是模型归属方。
	OwnedBy string `json:"owned_by,omitempty"`
	// Extra 保存上游返回的未知字段，序列化时与已知字段平铺输出。
	Extra map[string]json.RawMessage `json:"-"`
}

// MarshalJSON 把 Extra 里的未知字段与已知字段平铺到同一个对象里，避免出现
// 嵌套的 extra 子对象。
//
// `object` 在上游缺省时补齐为 "model"；`created`/`owned_by` 为空时省略，
// 与它们的 omitempty 语义一致。
func (m Model) MarshalJSON() ([]byte, error) {
	fields := make(map[string]json.RawMessage, len(m.Extra)+4)
	for name, raw := range m.Extra {
		if strings.TrimSpace(name) == "" {
			continue
		}
		if len(raw) == 0 {
			fields[name] = json.RawMessage("null")
			continue
		}
		if !json.Valid(raw) {
			return nil, fmt.Errorf("模型 %q 的附加字段 %q 不是合法 JSON", m.ID, name)
		}
		fields[name] = raw
	}
	id, err := json.Marshal(m.ID)
	if err != nil {
		return nil, fmt.Errorf("序列化模型 id 失败: %w", err)
	}
	fields["id"] = id
	object := m.Object
	if strings.TrimSpace(object) == "" {
		object = "model"
	}
	rawObject, err := json.Marshal(object)
	if err != nil {
		return nil, fmt.Errorf("序列化模型 object 失败: %w", err)
	}
	fields["object"] = rawObject
	if m.Created != 0 {
		rawCreated, err := json.Marshal(m.Created)
		if err != nil {
			return nil, fmt.Errorf("序列化模型 created 失败: %w", err)
		}
		fields["created"] = rawCreated
	}
	if m.OwnedBy != "" {
		rawOwner, err := json.Marshal(m.OwnedBy)
		if err != nil {
			return nil, fmt.Errorf("序列化模型 owned_by 失败: %w", err)
		}
		fields["owned_by"] = rawOwner
	}
	out, err := json.Marshal(fields)
	if err != nil {
		return nil, fmt.Errorf("序列化模型失败: %w", err)
	}
	return out, nil
}

// catalogEntry 是某一个上游 base 的缓存快照。
type catalogEntry struct {
	at     time.Time
	models []Model
}

// catalogCall 是一次进行中的上游拉取，供并发等待者共享同一结果。
type catalogCall struct {
	done   chan struct{}
	models []Model
	err    error
}

// Catalog 负责拉取并缓存上游模型目录。
//
// 缓存按上游 base 分键：不同 realm 的 chat_upstream 指向不同上游时，各自的
// 目录互不串味。同一时刻同一 base 的多个 Fetch 只会打一次上游。
type Catalog struct {
	mu       sync.RWMutex
	ttl      time.Duration
	byBase   map[string]catalogEntry
	inflight map[string]*catalogCall
	// latest 是最近一次成功拉取的 base 键，Cached 与 Response 以它为准。
	latest string
}

// NewCatalog 构造模型目录缓存；ttl 不大于 0 时使用默认的 300 秒。
func NewCatalog(ttl time.Duration) *Catalog {
	if ttl <= 0 {
		ttl = catalogDefaultTTL
	}
	return &Catalog{
		ttl:      ttl,
		byBase:   make(map[string]catalogEntry),
		inflight: make(map[string]*catalogCall),
	}
}

// Fetch 通过给定账号拉取模型目录；失败时返回缓存（若有）与错误。
//
// 请求走 `GET <base>/v1/models`，请求头由 netx.Identity 生成；成功时刷新
// 该 base 的缓存快照。缓存未过期时直接返回副本，不打上游；多个并发调用
// 命中同一 base 时只有一个真正发出请求。
func (c *Catalog) Fetch(ctx context.Context, pool *netx.Pool, ident netx.Identity, turn netx.Turn, base string) ([]Model, error) {
	if pool == nil {
		return nil, errors.New("拉取模型目录失败: 缺少账号连接池")
	}
	key, err := catalogBaseKey(base)
	if err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	// 等待者被领航者的取消连带失败时，允许在自己的 ctx 仍有效时重试一次。
	for attempt := 0; ; attempt++ {
		c.mu.Lock()
		if entry, ok := c.byBase[key]; ok && c.fresh(entry) {
			models := cloneModels(entry.models)
			// 命中缓存也算「最近一次读到的目录」，供 Cached/Response 使用。
			c.latest = key
			c.mu.Unlock()
			return models, nil
		}
		if call, ok := c.inflight[key]; ok {
			c.mu.Unlock()
			<-call.done
			if call.err == nil {
				return cloneModels(call.models), nil
			}
			if attempt == 0 && ctx.Err() == nil && errors.Is(call.err, context.Canceled) {
				continue
			}
			return cloneModels(call.models), call.err
		}
		call := &catalogCall{done: make(chan struct{})}
		c.inflight[key] = call
		c.mu.Unlock()

		models, fetchErr := c.fetchUpstream(ctx, pool, ident, turn, key)

		c.mu.Lock()
		delete(c.inflight, key)
		if fetchErr == nil {
			c.byBase[key] = catalogEntry{at: time.Now(), models: models}
			c.latest = key
		} else if entry, ok := c.byBase[key]; ok {
			// 失败回退：本次错误照旧返回，但目录内容退回过期前的那份。
			models = cloneModels(entry.models)
			c.latest = key
		}
		call.models = models
		call.err = fetchErr
		c.mu.Unlock()
		close(call.done)
		return cloneModels(models), fetchErr
	}
}

// Cached 返回未过期的缓存副本（可能为 nil）。
func (c *Catalog) Cached() []Model {
	c.mu.RLock()
	defer c.mu.RUnlock()
	entry, ok := c.byBase[c.latest]
	if !ok || !c.fresh(entry) {
		return nil
	}
	return cloneModels(entry.models)
}

// Invalidate 清空缓存。
func (c *Catalog) Invalidate() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.byBase = make(map[string]catalogEntry)
	c.latest = ""
}

// Response 生成 {"object":"list","data":[...]} 的 JSON（含 Extra 字段合并）。
//
// 数据取自未过期的缓存；没有可用缓存时 data 为空数组。
func (c *Catalog) Response() []byte {
	models := c.Cached()
	if models == nil {
		models = []Model{}
	}
	out, err := json.Marshal(catalogList{Object: "list", Data: models})
	if err != nil {
		// 模型条目本身是字符串字段与已校验的 RawMessage，正常不会失败；
		// 真失败了也回一个结构合法的空清单而不是 panic。
		return []byte(`{"object":"list","data":[]}`)
	}
	return out
}

// catalogList 是 /v1/models 的响应外壳。
type catalogList struct {
	Object string  `json:"object"`
	Data   []Model `json:"data"`
}

// fresh 判断缓存条目是否仍在 TTL 内；调用方需持有读锁或写锁。
func (c *Catalog) fresh(entry catalogEntry) bool {
	return entry.at.Add(c.ttl).After(time.Now())
}

// fetchUpstream 真正向上游发一次请求并解析结果。
func (c *Catalog) fetchUpstream(ctx context.Context, pool *netx.Pool, ident netx.Identity, turn netx.Turn, key string) ([]Model, error) {
	ctx, cancel := context.WithTimeout(ctx, catalogTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, key+catalogModelsPath, nil)
	if err != nil {
		return nil, fmt.Errorf("构造模型目录请求失败: %w", err)
	}
	for name, values := range ident.Headers(turn) {
		for _, v := range values {
			req.Header.Add(name, v)
		}
	}
	req.Header.Set("Accept", "application/json")

	resp, err := pool.HTTPClient().Do(req)
	if err != nil {
		// 传输层错误只带 URL 与网络原因，不含请求头；用 %w 保留错误链，
		// 上层才能用 errors.Is 判断超时与取消。
		return nil, fmt.Errorf("请求模型目录失败: %w", err)
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, catalogMaxBody))
		_ = resp.Body.Close()
	}()

	if resp.StatusCode != http.StatusOK {
		detail := redactText(ReadError(resp.Body), ident.Token)
		if detail == "" {
			return nil, fmt.Errorf("模型目录上游返回 HTTP %d", resp.StatusCode)
		}
		return nil, fmt.Errorf("模型目录上游返回 HTTP %d: %s", resp.StatusCode, detail)
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, catalogMaxBody))
	if err != nil {
		return nil, fmt.Errorf("读取模型目录响应失败: %w", err)
	}
	models, err := parseCatalog(raw)
	if err != nil {
		// 移植自 Python 的 fetch_models：上游返回非法 JSON 时不能把错误体
		// 原样带回客户端，只报解析位置。
		return nil, err
	}
	return models, nil
}

// parseCatalog 解析上游 `{"data":[...]}` 结构，未知字段保留到 Extra。
func parseCatalog(raw []byte) ([]Model, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return nil, errors.New("模型目录响应为空")
	}
	var payload struct {
		Object string            `json:"object"`
		Data   []json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("解析模型目录失败: %w", err)
	}
	if payload.Data == nil {
		// `{"data":null}` 与 `{}` 都视为上游没有给出清单。
		return nil, errors.New("模型目录响应缺少 data 数组")
	}
	models := make([]Model, 0, len(payload.Data))
	for idx, item := range payload.Data {
		model, err := parseModelEntry(item)
		if err != nil {
			return nil, fmt.Errorf("模型目录第 %d 项无效: %w", idx, err)
		}
		models = append(models, model)
	}
	return models, nil
}

// parseModelEntry 解析单个模型条目，把已知字段抽出、其余原样留在 Extra。
func parseModelEntry(raw json.RawMessage) (Model, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return Model{}, fmt.Errorf("条目不是对象: %w", err)
	}
	var model Model
	if id, ok := fields["id"]; ok {
		if err := json.Unmarshal(id, &model.ID); err != nil {
			return Model{}, fmt.Errorf("id 不是字符串: %w", err)
		}
	}
	if strings.TrimSpace(model.ID) == "" {
		return Model{}, errors.New("条目缺少 id")
	}
	if object, ok := fields["object"]; ok {
		if err := json.Unmarshal(object, &model.Object); err != nil {
			return Model{}, fmt.Errorf("object 不是字符串: %w", err)
		}
	}
	if strings.TrimSpace(model.Object) == "" {
		model.Object = "model"
	}
	if created, ok := fields["created"]; ok {
		if err := json.Unmarshal(created, &model.Created); err != nil {
			return Model{}, fmt.Errorf("created 不是整数: %w", err)
		}
	}
	if owner, ok := fields["owned_by"]; ok {
		if err := json.Unmarshal(owner, &model.OwnedBy); err != nil {
			return Model{}, fmt.Errorf("owned_by 不是字符串: %w", err)
		}
	}
	delete(fields, "id")
	delete(fields, "object")
	delete(fields, "created")
	delete(fields, "owned_by")
	if len(fields) > 0 {
		model.Extra = fields
	}
	return model, nil
}

// catalogBaseKey 归一化上游 base：去掉首尾空白与结尾斜杠，并要求是 http(s)。
func catalogBaseKey(base string) (string, error) {
	trimmed := strings.TrimSpace(base)
	if trimmed == "" {
		return "", errors.New("拉取模型目录失败: 上游 base 为空")
	}
	lower := strings.ToLower(trimmed)
	if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
		return "", fmt.Errorf("拉取模型目录失败: 上游 base 不是 http(s) 地址: %s", trimmed)
	}
	key := strings.TrimRight(trimmed, "/")
	if key == "" || key == "http:" || key == "https:" {
		return "", fmt.Errorf("拉取模型目录失败: 上游 base 缺少主机名: %s", trimmed)
	}
	return key, nil
}

// cloneModels 返回模型切片的深拷贝：调用方改动不会回流到缓存。
func cloneModels(in []Model) []Model {
	if in == nil {
		return nil
	}
	out := make([]Model, len(in))
	for i, m := range in {
		out[i] = m
		if m.Extra == nil {
			continue
		}
		extra := make(map[string]json.RawMessage, len(m.Extra))
		for k, v := range m.Extra {
			extra[k] = v
		}
		out[i].Extra = extra
	}
	return out
}

// redactText 把文本里出现的凭证原文替换成占位串。
func redactText(text, token string) string {
	secret := strings.TrimSpace(token)
	if secret == "" {
		return text
	}
	return strings.ReplaceAll(text, secret, catalogRedacted)
}
