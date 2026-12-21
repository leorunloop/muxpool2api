package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestExtractSessionKeyPriority(t *testing.T) {
	payload := map[string]any{
		"prompt_cache_key":     "pck-1",
		"conversation_id":      "conv-1",
		"session_id":           "sess-1",
		"previous_response_id": "resp-changes-every-turn",
		"user":                 "user-1",
		"metadata": map[string]any{
			"conversation_id": "meta-conv",
			"user_id":         "meta-user",
		},
		"messages": []any{
			map[string]any{"role": "user", "content": "hello"},
		},
	}

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req.Header.Set("X-Conversation-ID", "hdr-conv")
	if got := extractSessionKey(req, payload, "k1"); got != "hdr-conv" {
		t.Fatalf("header priority failed: got %q, want %q", got, "hdr-conv")
	}

	if got := extractSessionKey(nil, payload, "k1"); got != "pck-1" {
		t.Fatalf("prompt_cache_key priority failed: got %q, want %q", got, "pck-1")
	}

	delete(payload, "prompt_cache_key")
	if got := extractSessionKey(nil, payload, "k1"); got != "conv-1" {
		t.Fatalf("conversation_id priority failed: got %q, want %q", got, "conv-1")
	}

	delete(payload, "conversation_id")
	if got := extractSessionKey(nil, payload, "k1"); got != "sess-1" {
		t.Fatalf("session_id priority failed: got %q, want %q", got, "sess-1")
	}

	delete(payload, "session_id")
	if got := extractSessionKey(nil, payload, "k1"); got != "meta-conv" {
		t.Fatalf("metadata.conversation_id priority failed: got %q, want %q", got, "meta-conv")
	}

	delete(payload["metadata"].(map[string]any), "conversation_id")
	if got := extractSessionKey(nil, payload, "k1"); got != "meta-user" {
		t.Fatalf("metadata.user_id priority failed: got %q, want %q", got, "meta-user")
	}

	delete(payload, "metadata")
	if got := extractSessionKey(nil, payload, "k1"); got != "user-1" {
		t.Fatalf("user priority failed: got %q, want %q", got, "user-1")
	}

	// previous_response_id 绝不能被当作会话键（每轮都会变化）。
	delete(payload, "user")
	got := extractSessionKey(nil, payload, "k1")
	if !strings.HasPrefix(got, "fp:") {
		t.Fatalf("expected prefix fingerprint, got %q", got)
	}
	payload["previous_response_id"] = "resp-turn-2"
	if got2 := extractSessionKey(nil, payload, "k1"); got2 != got {
		t.Fatalf("previous_response_id change must not alter fingerprint: %q vs %q", got, got2)
	}
}

func TestExtractSessionKeyMultiTurnStabilityAndIsolation(t *testing.T) {
	// Chat Completions：Turn 1 -> Turn 2（带动态 system 时间戳）必须产出完全一致的指纹。
	turn1 := map[string]any{
		"model": "deepseek-v4.1-flash",
		"messages": []any{
			map[string]any{"role": "system", "content": "Current time: 2026-12-16 10:00:01"},
			map[string]any{"role": "user", "content": "帮我重构 muxpool2api 的缓存命中率"},
		},
	}
	turn2 := map[string]any{
		"model": "deepseek-v4.1-flash",
		"messages": []any{
			map[string]any{"role": "system", "content": "Current time: 2026-12-16 10:05:42"},
			map[string]any{"role": "user", "content": "帮我重构 muxpool2api 的缓存命中率"},
			map[string]any{"role": "assistant", "content": "好的，我们先看路由层"},
			map[string]any{"role": "user", "content": "继续把 Trae 通道也修掉"},
		},
	}
	otherConvo := map[string]any{
		"model": "deepseek-v4.1-flash",
		"messages": []any{
			map[string]any{"role": "system", "content": "Current time: 2026-12-16 10:05:42"},
			map[string]any{"role": "user", "content": "写一个 Python 脚本解析 CSV"},
		},
	}

	k1 := extractSessionKey(nil, turn1, "key-a")
	k2 := extractSessionKey(nil, turn2, "key-a")
	kOther := extractSessionKey(nil, otherConvo, "key-a")
	if k1 == "" || k1 != k2 {
		t.Fatalf("same conversation multi-turn fingerprint drifted: %q vs %q", k1, k2)
	}
	if k1 == kOther {
		t.Fatalf("different conversations sharing system prompt must not collide: %q", k1)
	}

	// OpenAI Responses：Turn 1（字符串 input）与 Turn 2（数组 input）必须命中同一指纹。
	respTurn1 := map[string]any{
		"model":        "deepseek-v4.1-flash",
		"instructions": "You are Codex. Time: 10:00",
		"input":        "修复缓存命中率",
	}
	respTurn2 := map[string]any{
		"model":        "deepseek-v4.1-flash",
		"instructions": "You are Codex. Time: 10:03",
		"input": []any{
			map[string]any{"role": "user", "content": []any{map[string]any{"type": "input_text", "text": "修复缓存命中率"}}},
			map[string]any{"role": "assistant", "content": "已分析"},
			map[string]any{"role": "user", "content": "开始改代码"},
		},
	}
	rk1 := extractSessionKey(nil, respTurn1, "key-a")
	rk2 := extractSessionKey(nil, respTurn2, "key-a")
	if rk1 == "" || rk1 != rk2 {
		t.Fatalf("responses multi-turn fingerprint drifted: %q vs %q", rk1, rk2)
	}

	// Anthropic Messages：Turn 1 与 Turn 2 必须命中同一指纹。
	anthTurn1 := map[string]any{
		"model":  "claude-sonnet-4",
		"system": []any{map[string]any{"type": "text", "text": "System v1"}},
		"messages": []any{
			map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "排查积分消耗过高"}}},
		},
	}
	anthTurn2 := map[string]any{
		"model":  "claude-sonnet-4",
		"system": []any{map[string]any{"type": "text", "text": "System v2"}},
		"messages": []any{
			map[string]any{"role": "user", "content": "排查积分消耗过高"},
			map[string]any{"role": "assistant", "content": "发现账号轮转导致缓存失效"},
			map[string]any{"role": "user", "content": "把缓存做到极致"},
		},
	}
	ak1 := extractSessionKey(nil, anthTurn1, "key-a")
	ak2 := extractSessionKey(nil, anthTurn2, "key-a")
	if ak1 == "" || ak1 != ak2 {
		t.Fatalf("anthropic multi-turn fingerprint drifted: %q vs %q", ak1, ak2)
	}
}

// TestMultiTurnStickyAccountAndConversationID 验证未携带任何 session/user 头与字段时，
// Chat / Responses / Messages 的多轮对话均能锁定同一上游账号且保持稳定的 X-Conversation-ID。
func TestMultiTurnStickyAccountAndConversationID(t *testing.T) {
	type hit struct {
		uid    string
		convID string
	}
	var (
		mu   sync.Mutex
		hits []hit
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		mu.Lock()
		hits = append(hits, hit{
			uid:    r.Header.Get("X-User-Id"),
			convID: r.Header.Get("X-Conversation-ID"),
		})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"chatcmpl-1","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":2,"total_tokens":12}}`)
	}))
	defer upstream.Close()

	dp := newTestPlane(t, upstream.URL,
		testAccount("u1", "tok1"),
		testAccount("u2", "tok2"),
		testAccount("u3", "tok3"),
	)

	send := func(path string, body map[string]any) {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(raw)))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		dp.Route(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status=%d body=%s", path, rec.Code, rec.Body.String())
		}
	}

	// 1. /v1/chat/completions 多轮无 user 字段
	send("/v1/chat/completions", map[string]any{
		"model": "deepseek-v4.1-flash",
		"messages": []any{
			map[string]any{"role": "system", "content": "sys-turn-1"},
			map[string]any{"role": "user", "content": "chat-convo-alpha"},
		},
	})
	send("/v1/chat/completions", map[string]any{
		"model": "deepseek-v4.1-flash",
		"messages": []any{
			map[string]any{"role": "system", "content": "sys-turn-2"},
			map[string]any{"role": "user", "content": "chat-convo-alpha"},
			map[string]any{"role": "assistant", "content": "ok"},
			map[string]any{"role": "user", "content": "follow-up"},
		},
	})

	// 2. /v1/responses 多轮无 session 字段
	send("/v1/responses", map[string]any{
		"model": "deepseek-v4.1-flash",
		"input": "responses-convo-beta",
	})
	send("/v1/responses", map[string]any{
		"model":                "deepseek-v4.1-flash",
		"previous_response_id": "resp_1",
		"input": []any{
			map[string]any{"role": "user", "content": "responses-convo-beta"},
			map[string]any{"role": "assistant", "content": "ok"},
			map[string]any{"role": "user", "content": "next"},
		},
	})

	// 3. /v1/messages 多轮无 metadata.user_id
	send("/v1/messages", map[string]any{
		"model":      "deepseek-v4.1-flash",
		"max_tokens": 64,
		"messages": []any{
			map[string]any{"role": "user", "content": "messages-convo-gamma"},
		},
	})
	send("/v1/messages", map[string]any{
		"model":      "deepseek-v4.1-flash",
		"max_tokens": 64,
		"messages": []any{
			map[string]any{"role": "user", "content": "messages-convo-gamma"},
			map[string]any{"role": "assistant", "content": "ok"},
			map[string]any{"role": "user", "content": "next"},
		},
	})

	mu.Lock()
	defer mu.Unlock()
	if len(hits) != 6 {
		t.Fatalf("expected 6 upstream hits, got %d", len(hits))
	}
	checkPair := func(name string, a, b hit) {
		if a.uid == "" || a.uid != b.uid {
			t.Fatalf("%s did not stick to same account: %q vs %q", name, a.uid, b.uid)
		}
		if a.convID == "" || a.convID != b.convID {
			t.Fatalf("%s did not preserve X-Conversation-ID: %q vs %q", name, a.convID, b.convID)
		}
	}
	checkPair("chat", hits[0], hits[1])
	checkPair("responses", hits[2], hits[3])
	checkPair("messages", hits[4], hits[5])

	// L3 热号聚焦（Pack-First）：三个新会话共享同一热账号以最大化前缀缓存复用，
	// 同时各自派生出独立的 X-Conversation-ID，避免不同会话相互串上下文。
	if hits[0].uid != hits[2].uid || hits[2].uid != hits[4].uid {
		t.Fatalf("expected pack-first warm reuse across new conversations, got %q / %q / %q", hits[0].uid, hits[2].uid, hits[4].uid)
	}
	if hits[0].convID == hits[2].convID || hits[2].convID == hits[4].convID || hits[0].convID == hits[4].convID {
		t.Fatalf("distinct conversations must keep distinct X-Conversation-IDs: %q / %q / %q", hits[0].convID, hits[2].convID, hits[4].convID)
	}
}

func TestExtractPrefixKey(t *testing.T) {
	// 相同 system + tools 的两个不同新会话必须产出完全一致的 L2 PrefixKey。
	convoA := map[string]any{
		"model": "deepseek-v4.1-flash",
		"messages": []any{
			map[string]any{"role": "system", "content": "You are a coding assistant."},
			map[string]any{"role": "user", "content": "task A"},
		},
		"tools": []any{
			map[string]any{"type": "function", "function": map[string]any{"name": "read_file"}},
			map[string]any{"type": "function", "function": map[string]any{"name": "edit_file"}},
		},
	}
	convoB := map[string]any{
		"model": "deepseek-v4.1-flash",
		"messages": []any{
			map[string]any{"role": "system", "content": "You are a coding assistant."},
			map[string]any{"role": "user", "content": "task B"},
		},
		"tools": []any{
			map[string]any{"type": "function", "function": map[string]any{"name": "read_file"}},
			map[string]any{"type": "function", "function": map[string]any{"name": "edit_file"}},
		},
	}
	convoOtherTools := map[string]any{
		"model": "deepseek-v4.1-flash",
		"messages": []any{
			map[string]any{"role": "system", "content": "You are a coding assistant."},
			map[string]any{"role": "user", "content": "task C"},
		},
		"tools": []any{
			map[string]any{"type": "function", "function": map[string]any{"name": "web_search"}},
		},
	}
	bareConvo := map[string]any{
		"model": "deepseek-v4.1-flash",
		"messages": []any{
			map[string]any{"role": "user", "content": "hi"},
		},
	}

	pA := extractPrefixKey(convoA, "k1")
	pB := extractPrefixKey(convoB, "k1")
	pC := extractPrefixKey(convoOtherTools, "k1")
	if !strings.HasPrefix(pA, "pfx:") || pA != pB {
		t.Fatalf("same system+tools should share prefix key: %q vs %q", pA, pB)
	}
	if pA == pC {
		t.Fatalf("different tools should produce distinct prefix keys: %q", pA)
	}
	if got := extractPrefixKey(bareConvo, "k1"); got != "" {
		t.Fatalf("bare request without system/tools should return empty prefix key, got %q", got)
	}
}
