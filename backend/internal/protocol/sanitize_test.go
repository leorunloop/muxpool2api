package protocol

import (
	"encoding/json"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

func sanitizeTestBoolPtr(v bool) *bool { return &v }

func sanitizeTestCall(id, name, args string) map[string]any {
	return map[string]any{
		"id":   id,
		"type": "function",
		"function": map[string]any{
			"name":      name,
			"arguments": args,
		},
	}
}

func sanitizeTestArgsMap(t *testing.T, raw string) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("arguments 不是合法 JSON 对象: %v (raw=%q)", err, raw)
	}
	return out
}

func TestIsTruncatedArguments(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want bool
	}{
		{"空串", "", false},
		{"纯空白", " \t\n ", false},
		{"空对象", "{}", false},
		{"完整对象", `{"city":"Beijing"}`, false},
		{"完整数组", `[1, 2, 3]`, false},
		{"标量 null", "null", false},
		{"标量 bool", "true", false},
		{"标量数字", "123", false},
		{"Python 非标准常量 NaN", "NaN", false},
		{"Python 非标准常量 Infinity", "Infinity", false},
		{"对象缺少右括号", `{"city":"Beijing"`, true},
		{"对象缺值", `{"city":`, true},
		{"字符串未闭合", `{"city":"Bei`, true},
		{"不是 JSON", "half written", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsTruncatedArguments(tc.raw); got != tc.want {
				t.Fatalf("IsTruncatedArguments(%q) = %v, want %v", tc.raw, got, tc.want)
			}
		})
	}
}

func TestDropTruncatedToolCalls(t *testing.T) {
	calls := []map[string]any{
		sanitizeTestCall("good", "weather", `{"city":"Beijing"}`),
		sanitizeTestCall("bad", "weather", `{"city":"Bei`),
		{"id": "nonstring", "function": map[string]any{"name": "x", "arguments": 42}},
		{"id": "nofunction"},
		{"id": "nilfunction", "function": nil},
		sanitizeTestCall("empty-args", "ping", "   "),
	}
	out := DropTruncatedToolCalls(calls)
	if len(out) != 5 {
		t.Fatalf("保留数量 = %d, want 5", len(out))
	}
	gotIDs := make([]string, 0, len(out))
	for _, c := range out {
		gotIDs = append(gotIDs, c["id"].(string))
	}
	wantIDs := []string{"good", "nonstring", "nofunction", "nilfunction", "empty-args"}
	if !reflect.DeepEqual(gotIDs, wantIDs) {
		t.Fatalf("保留顺序 = %v, want %v", gotIDs, wantIDs)
	}
	if len(calls) != 6 {
		t.Fatalf("入参被修改: len=%d, want 6", len(calls))
	}
	if DropTruncatedToolCalls(nil) != nil {
		t.Fatal("nil 输入应返回 nil")
	}
}

func TestMergeAdjacentToolCallsForm1AndReasoning(t *testing.T) {
	msgs := []map[string]any{
		{"role": "system", "content": "sys"},
		{
			"role":              "assistant",
			"content":           nil,
			"reasoning_content": "r1",
			"tool_calls":        []map[string]any{sanitizeTestCall("c1", "f", `{}`)},
		},
		{
			"role":              "assistant",
			"content":           "",
			"reasoning_content": "r2",
			"tool_calls":        []map[string]any{sanitizeTestCall("c2", "g", `{}`)},
		},
		{"role": "user", "content": "next"},
	}
	out := MergeAdjacentToolCalls(msgs)
	if len(out) != 3 {
		t.Fatalf("合并后消息数 = %d, want 3", len(out))
	}
	merged := out[1]
	calls, ok := merged["tool_calls"].([]map[string]any)
	if !ok || len(calls) != 2 {
		t.Fatalf("合并后的 tool_calls = %#v", merged["tool_calls"])
	}
	if calls[0]["id"] != "c1" || calls[1]["id"] != "c2" {
		t.Fatalf("tool_calls 顺序错误: %v, %v", calls[0]["id"], calls[1]["id"])
	}
	if merged["reasoning_content"] != "r1\nr2" {
		t.Fatalf("reasoning_content = %q, want %q", merged["reasoning_content"], "r1\nr2")
	}
	if out[2]["content"] != "next" {
		t.Fatalf("尾随消息位置错误: %#v", out[2])
	}
	// 入参（包括共享的 map）必须保持不变。
	if len(msgs[1]["tool_calls"].([]map[string]any)) != 1 || msgs[1]["reasoning_content"] != "r1" {
		t.Fatalf("入参第一条 assistant 被修改: %#v", msgs[1])
	}
}

func TestMergeAdjacentToolCallsForm2(t *testing.T) {
	msgs := []map[string]any{
		{
			"role":       "assistant",
			"content":    "",
			"tool_calls": []map[string]any{sanitizeTestCall("c1", "f", `{}`)},
		},
		{"role": "assistant", "content": "补充说明", "reasoning_content": "tail"},
		{"role": "user", "content": "hi"},
	}
	out := MergeAdjacentToolCalls(msgs)
	if len(out) != 2 {
		t.Fatalf("合并后消息数 = %d, want 2", len(out))
	}
	if out[0]["content"] != "补充说明" {
		t.Fatalf("content = %#v, want 补充说明", out[0]["content"])
	}
	if out[0]["reasoning_content"] != "tail" {
		t.Fatalf("reasoning_content = %#v, want tail", out[0]["reasoning_content"])
	}
	if len(out[0]["tool_calls"].([]map[string]any)) != 1 {
		t.Fatal("tool_calls 应保留")
	}
	if msgs[0]["content"] != "" {
		t.Fatal("入参第一条 content 被修改")
	}
}

func TestMergeAdjacentToolCallsNoMerge(t *testing.T) {
	calls := []map[string]any{sanitizeTestCall("c1", "f", `{}`)}
	cases := []struct {
		name string
		msgs []map[string]any
	}{
		{
			name: "前一条不是 assistant",
			msgs: []map[string]any{
				{"role": "user", "content": ""},
				{"role": "assistant", "content": "", "tool_calls": []map[string]any{sanitizeTestCall("c2", "g", `{}`)}},
			},
		},
		{
			name: "后一条 content 非空且带调用",
			msgs: []map[string]any{
				{"role": "assistant", "content": "", "tool_calls": calls},
				{"role": "assistant", "content": "非空", "tool_calls": []map[string]any{sanitizeTestCall("c2", "g", `{}`)}},
			},
		},
		{
			name: "后一条显式带空 tool_calls 键",
			msgs: []map[string]any{
				{"role": "assistant", "content": "", "tool_calls": calls},
				{"role": "assistant", "content": "说明", "tool_calls": []any{}},
			},
		},
		{
			name: "中间隔着用户消息",
			msgs: []map[string]any{
				{"role": "assistant", "content": "", "tool_calls": calls},
				{"role": "user", "content": "u"},
				{"role": "assistant", "content": "", "tool_calls": []map[string]any{sanitizeTestCall("c2", "g", `{}`)}},
			},
		},
		{
			name: "单个消息",
			msgs: []map[string]any{{"role": "assistant", "tool_calls": calls}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := MergeAdjacentToolCalls(tc.msgs)
			if !reflect.DeepEqual(out, tc.msgs) {
				t.Fatalf("不应合并且不应改变消息:\n got=%#v\nwant=%#v", out, tc.msgs)
			}
		})
	}
}

func TestRepackToolResultBlocks(t *testing.T) {
	msgs := []map[string]any{
		{"role": "assistant", "content": "", "tool_calls": []map[string]any{
			sanitizeTestCall("c1", "f", `{}`),
			sanitizeTestCall("c2", "g", `{}`),
		}},
		{"role": "tool", "tool_call_id": "c1", "content": "r1"},
		{"role": "developer", "content": "notice"},
		{"role": "user", "content": "extra"},
		{"role": "tool", "tool_call_id": "c2", "content": "r2"},
		{"role": "assistant", "content": "next"},
	}
	out := RepackToolResultBlocks(msgs)
	if len(out) != 6 {
		t.Fatalf("消息数 = %d, want 6", len(out))
	}
	want := []string{"assistant", "tool", "tool", "developer", "user", "assistant"}
	for i, role := range want {
		if out[i]["role"] != role {
			t.Fatalf("位置 %d role=%v, want %s; 全序列=%v", i, out[i]["role"], role, sanitizeTestRoles(out))
		}
	}
	if out[1]["content"] != "r1" || out[2]["content"] != "r2" {
		t.Fatalf("结果相对顺序被改变: %v, %v", out[1]["content"], out[2]["content"])
	}
	if out[3]["content"] != "notice" || out[4]["content"] != "extra" {
		t.Fatalf("插入消息相对顺序被改变: %v, %v", out[3]["content"], out[4]["content"])
	}
	if msgs[2]["role"] != "developer" {
		t.Fatal("入参顺序被修改")
	}
}

func sanitizeTestRoles(msgs []map[string]any) []string {
	out := make([]string, len(msgs))
	for i, m := range msgs {
		r, _ := m["role"].(string)
		out[i] = r
	}
	return out
}

func TestRepackToolResultBlocksEdges(t *testing.T) {
	// 插入消息位于首个结果之前时也要移走。
	msgs := []map[string]any{
		{"role": "assistant", "tool_calls": []map[string]any{sanitizeTestCall("c1", "f", `{}`)}},
		{"role": "developer", "content": "notice"},
		{"role": "tool", "tool_call_id": "c1", "content": "r1"},
		{"role": "user", "content": "u"},
	}
	out := RepackToolResultBlocks(msgs)
	got := sanitizeTestRoles(out)
	want := []string{"assistant", "tool", "developer", "user"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("roles = %v, want %v", got, want)
	}

	// 没有结果时仅保持原顺序，并返回原切片内容。
	noResult := []map[string]any{
		{"role": "assistant", "tool_calls": []map[string]any{sanitizeTestCall("c1", "f", `{}`)}},
		{"role": "developer", "content": "notice"},
		{"role": "user", "content": "u"},
	}
	out = RepackToolResultBlocks(noResult)
	if !reflect.DeepEqual(out, noResult) {
		t.Fatalf("无结果时不应重排: %#v", out)
	}
	// 非 want 的 tool_call_id 不应并入批次。
	foreign := []map[string]any{
		{"role": "assistant", "tool_calls": []map[string]any{sanitizeTestCall("c1", "f", `{}`)}},
		{"role": "tool", "tool_call_id": "other", "content": "x"},
		{"role": "tool", "tool_call_id": "c1", "content": "r1"},
	}
	out = RepackToolResultBlocks(foreign)
	if !reflect.DeepEqual(out, foreign) {
		t.Fatalf("他人结果不应被移动: %#v", out)
	}
}

func TestCleanupOrphanToolCalls(t *testing.T) {
	msgs := []map[string]any{
		{"role": "assistant", "content": "", "tool_calls": []map[string]any{
			sanitizeTestCall("c1", "f", `{}`),
			sanitizeTestCall("c2", "g", `{}`),
			sanitizeTestCall("c3", "h", `{}`),
		}},
		{"role": "tool", "tool_call_id": "c1", "content": "r1"},
		{"role": "tool", "tool_call_id": "orphan", "content": "x"},
		{"role": "tool", "tool_call_id": "c2", "content": "r2"},
		{"role": "user", "content": "u"},
	}
	out := CleanupOrphanToolCalls(msgs)
	if len(out) != 4 {
		t.Fatalf("消息数 = %d, want 4 (%v)", len(out), sanitizeTestRoles(out))
	}
	calls := out[0]["tool_calls"].([]map[string]any)
	if len(calls) != 2 || calls[0]["id"] != "c1" || calls[1]["id"] != "c2" {
		t.Fatalf("保留的 tool_calls = %#v", calls)
	}
	if out[1]["tool_call_id"] != "c1" || out[2]["tool_call_id"] != "c2" {
		t.Fatalf("保留的结果顺序错误: %#v", out)
	}
	if len(msgs) != 5 || len(msgs[0]["tool_calls"].([]map[string]any)) != 3 {
		t.Fatal("入参被修改")
	}
}

func TestCleanupOrphanToolCallsRemovesEmptyKey(t *testing.T) {
	msgs := []map[string]any{
		{"role": "assistant", "content": "", "tool_calls": []map[string]any{sanitizeTestCall("only", "f", `{}`)}},
		{"role": "user", "content": "u"},
	}
	out := CleanupOrphanToolCalls(msgs)
	if len(out) != 2 {
		t.Fatalf("len=%d, want 2", len(out))
	}
	if _, exists := out[0]["tool_calls"]; exists {
		t.Fatalf("孤儿调用清空后应删除 tool_calls 键: %#v", out[0])
	}
	if _, exists := msgs[0]["tool_calls"]; !exists {
		t.Fatal("入参 tool_calls 键被删除")
	}
	// 配对完整的消息不变。
	paired := []map[string]any{
		{"role": "assistant", "tool_calls": []map[string]any{sanitizeTestCall("c1", "f", `{}`)}},
		{"role": "tool", "tool_call_id": "c1", "content": "r"},
	}
	if out := CleanupOrphanToolCalls(paired); !reflect.DeepEqual(out, paired) {
		t.Fatalf("完整配对被修改: %#v", out)
	}
}

func TestBackfillReasoningContentThinkingZeroTrace(t *testing.T) {
	msgs := []map[string]any{
		{"role": "assistant", "content": "answer"},
		{"role": "assistant", "content": "second", "reasoning_content": "keep"},
		{"role": "user", "content": "q"},
	}
	out := BackfillReasoningContent(msgs, "DeepSeek-V4.1-Flash", sanitizeTestBoolPtr(true))
	if len(out) != 3 {
		t.Fatalf("len=%d, want 3", len(out))
	}
	if rc, ok := out[0]["reasoning_content"].(string); !ok || rc != "" {
		t.Fatalf("缺失 reasoning_content 应补空串: %#v", out[0]["reasoning_content"])
	}
	if out[0]["reasoning"] != " " {
		t.Fatalf("空 reasoning 应镜像为单个空格: %q", out[0]["reasoning"])
	}
	if out[1]["reasoning_content"] != "keep" || out[1]["reasoning"] != "keep" {
		t.Fatalf("已有 reasoning_content 处理错误: %#v", out[1])
	}
	if _, exists := out[2]["reasoning_content"]; exists {
		t.Fatal("非 assistant 不应补字段")
	}
	if _, exists := msgs[0]["reasoning_content"]; exists {
		t.Fatal("入参被修改")
	}
}

func TestBackfillReasoningContentModelAndFlagBranches(t *testing.T) {
	msgs := []map[string]any{{"role": "assistant", "content": "a"}}
	if out := BackfillReasoningContent(msgs, "gpt-4o", sanitizeTestBoolPtr(true)); !reflect.DeepEqual(out, msgs) {
		t.Fatalf("非 deepseek 模型不应回填: %#v", out)
	}
	if out := BackfillReasoningContent(msgs, "deepseek-chat", nil); !reflect.DeepEqual(out, msgs) {
		t.Fatalf("thinking 关闭且无 trace 不应回填: %#v", out)
	}
	if out := BackfillReasoningContent(msgs, "", sanitizeTestBoolPtr(true)); !reflect.DeepEqual(out, msgs) {
		t.Fatalf("空模型名不应回填: %#v", out)
	}

	// 即使 thinking 关闭，只要历史里存在 trace 也必须补齐所有 assistant。
	withTrace := []map[string]any{
		{"role": "user", "content": "q", "reasoning_content": "placeholder"},
		{"role": "assistant", "content": "a", "reasoning": "legacy"},
	}
	out := BackfillReasoningContent(withTrace, "deepseek-reasoner", sanitizeTestBoolPtr(false))
	if out[1]["reasoning_content"] != "legacy" {
		t.Fatalf("legacy reasoning 应回填到 reasoning_content: %#v", out[1])
	}
	if out[1]["reasoning"] != "legacy" {
		t.Fatalf("已有 reasoning 不应被覆盖: %#v", out[1])
	}
}

func TestBackfillReasoningContentMirrorCases(t *testing.T) {
	msgs := []map[string]any{
		{"role": "assistant", "content": "a", "reasoning_content": "abc", "reasoning": ""},
		{"role": "assistant", "content": "b", "reasoning_content": "", "reasoning": "legacy"},
		{"role": "assistant", "content": "c", "reasoning_content": 7, "reasoning": "legacy2"},
	}
	out := BackfillReasoningContent(msgs, "deepseek-chat", sanitizeTestBoolPtr(true))
	if out[0]["reasoning"] != "abc" {
		t.Fatalf("空 reasoning 应镜像 rc: %#v", out[0])
	}
	// 空字符串也算“已有字符串”，不取 legacy，最终镜像为空格。
	if out[1]["reasoning_content"] != "" {
		t.Fatalf("空字符串 rc 不应取 legacy: %#v", out[1])
	}
	if out[1]["reasoning"] != "legacy" {
		t.Fatalf("已有非空 reasoning 应保留: %#v", out[1])
	}
	if out[2]["reasoning_content"] != "legacy2" || out[2]["reasoning"] != "legacy2" {
		t.Fatalf("非字符串 rc 应按缺失处理并取 legacy: %#v", out[2])
	}
}

func TestNormalizeToolChoiceStrings(t *testing.T) {
	noChoice := map[string]any{"model": "m", "tools": []any{"t"}}
	out := NormalizeToolChoice(noChoice).(map[string]any)
	if !reflect.DeepEqual(out, noChoice) {
		t.Fatalf("缺失 tool_choice 不应改动对象: %#v", out)
	}

	noneObj := map[string]any{"tool_choice": " NONE ", "tools": []any{"t"}}
	out = NormalizeToolChoice(noneObj).(map[string]any)
	if out["tool_choice"] != "none" {
		t.Fatalf("归一化后的 tool_choice = %#v, want none", out["tool_choice"])
	}
	if !reflect.DeepEqual(out["tools"], []any{"t"}) {
		t.Fatal("tool_choice=none 不应删除 tools")
	}
	if noneObj["tool_choice"] != " NONE " {
		t.Fatalf("入参被修改: %#v", noneObj)
	}

	autoObj := map[string]any{"tool_choice": " auto "}
	out = NormalizeToolChoice(autoObj).(map[string]any)
	if out["tool_choice"] != " auto " {
		t.Fatalf("非 none 字符串应原样保留: %#v", out["tool_choice"])
	}

	if got := NormalizeToolChoice("not-an-object"); got != "not-an-object" {
		t.Fatalf("非对象输入应原样返回: %#v", got)
	}
}

func TestNormalizeToolChoiceObjects(t *testing.T) {
	cases := []struct {
		name      string
		tc        any
		want      any
		wantExist bool
	}{
		{"none 类型", map[string]any{"type": "none"}, "none", true},
		{"auto 类型", map[string]any{"type": "auto"}, "auto", true},
		{"required 类型", map[string]any{"type": "required"}, "required", true},
		{"function 嵌套名", map[string]any{"type": "function", "function": map[string]any{"name": "run_shell"}}, "run_shell", true},
		{"function 顶层名回退", map[string]any{"type": "function", "name": "fallback"}, "fallback", true},
		{"function 空名回退 auto", map[string]any{"type": "function", "function": map[string]any{"name": ""}}, "auto", true},
		{"未知类型删除字段", map[string]any{"type": "tool"}, nil, false},
		{"nil 删除字段", nil, nil, false},
		{"数字删除字段", 3, nil, false},
	}
	for _, tcCase := range cases {
		t.Run(tcCase.name, func(t *testing.T) {
			obj := map[string]any{
				"model":       "m",
				"tool_choice": tcCase.tc,
				"tools":       []any{"decl"},
			}
			gotAny := NormalizeToolChoice(obj)
			got, ok := gotAny.(map[string]any)
			if !ok {
				t.Fatalf("返回值类型 %T", gotAny)
			}
			val, exists := got["tool_choice"]
			if exists != tcCase.wantExist {
				t.Fatalf("tool_choice 存在=%v, want %v (%#v)", exists, tcCase.wantExist, val)
			}
			if tcCase.wantExist && val != tcCase.want {
				t.Fatalf("tool_choice = %#v, want %#v", val, tcCase.want)
			}
			if !reflect.DeepEqual(got["tools"], []any{"decl"}) {
				t.Fatal("tools 不应被改写或删除")
			}
			// 入参保持对象形态。
			if _, isMap := obj["tool_choice"].(map[string]any); tcCase.tc != nil && obj["tool_choice"] != nil {
				if _, wasMap := tcCase.tc.(map[string]any); wasMap && !isMap {
					t.Fatal("入参 tool_choice 被替换")
				}
			}
		})
	}
}

func TestNormalizeToolsRootFunctionsAndMissingParameters(t *testing.T) {
	params := map[string]any{
		"type": "dict",
		"properties": map[string]any{
			"n": map[string]any{"type": "int"},
		},
	}
	in := map[string]any{
		"model": "m",
		"functions": []any{
			map[string]any{"name": "legacy_fn", "description": "d", "parameters": params},
		},
	}
	out := NormalizeTools(in).(map[string]any)
	if _, exists := out["functions"]; exists {
		t.Fatal("根级 functions 应转换为 tools 并删除")
	}
	tools, ok := out["tools"].([]any)
	if !ok || len(tools) != 1 {
		t.Fatalf("tools = %#v", out["tools"])
	}
	tool := tools[0].(map[string]any)
	if tool["type"] != "function" {
		t.Fatalf("tool.type = %#v", tool["type"])
	}
	fn := tool["function"].(map[string]any)
	if fn["name"] != "legacy_fn" || fn["description"] != "d" {
		t.Fatalf("fn = %#v", fn)
	}
	p := fn["parameters"].(map[string]any)
	if p["type"] != "object" {
		t.Fatalf("根 schema type = %#v, want object", p["type"])
	}
	props := p["properties"].(map[string]any)
	n := props["n"].(map[string]any)
	if n["type"] != "integer" {
		t.Fatalf("嵌套 type 归一化失败: %#v", n)
	}
	if params["type"] != "dict" {
		t.Fatal("入参 parameters 被修改")
	}
	if _, exists := in["tools"]; exists {
		t.Fatal("入参对象被修改")
	}

	// 缺 parameters 的 function 应补空对象 schema。
	noParams := map[string]any{"tools": []any{
		map[string]any{"type": "function", "function": map[string]any{"name": "noargs"}},
	}}
	out = NormalizeTools(noParams).(map[string]any)
	fn = out["tools"].([]any)[0].(map[string]any)["function"].(map[string]any)
	wantParams := map[string]any{"type": "object", "properties": map[string]any{}}
	if !reflect.DeepEqual(fn["parameters"], wantParams) {
		t.Fatalf("补齐的参数 = %#v, want %#v", fn["parameters"], wantParams)
	}
}

func TestNormalizeToolsDeepSchemaNormalization(t *testing.T) {
	params := map[string]any{
		"type":        "dict",
		"description": nil,
		"properties": map[string]any{
			"name": map[string]any{"type": "str", "title": nil, "description": "kept"},
			"tags": map[string]any{"type": "list", "items": []any{
				map[string]any{"type": "int"},
				map[string]any{"type": "str"},
			}},
			"meta": map[string]any{
				"type":       "bogus",
				"properties": map[string]any{"x": map[string]any{"type": "bogus"}},
			},
			"choice": map[string]any{"anyOf": []any{
				map[string]any{"type": "bool", "description": nil},
				map[string]any{"type": "float"},
			}},
			"weird":       map[string]any{"type": "custom"},
			"implicitObj": map[string]any{"properties": map[string]any{}},
			"union":       map[string]any{"type": []any{"str", nil, "int"}},
			"req": map[string]any{
				"type":       "object",
				"required":   []any{nil, "", " a ", 7},
				"properties": map[string]any{},
			},
			"tuple": map[string]any{"type": "array", "items": []any{nil, map[string]any{"type": "int"}}},
		},
		"$defs": map[string]any{"D": map[string]any{"type": "text"}},
		"anyOf": []any{map[string]any{"type": "bool"}},
	}
	obj := map[string]any{"tools": []any{
		map[string]any{"type": "function", "function": map[string]any{"name": "deep", "parameters": params}},
	}}
	out := NormalizeTools(obj).(map[string]any)
	p := out["tools"].([]any)[0].(map[string]any)["function"].(map[string]any)["parameters"].(map[string]any)
	if p["type"] != "object" {
		t.Fatalf("根 type = %#v", p["type"])
	}
	if _, exists := p["description"]; exists {
		t.Fatal("nil description 应删除")
	}
	props := p["properties"].(map[string]any)
	name := props["name"].(map[string]any)
	if name["type"] != "string" || name["description"] != "kept" {
		t.Fatalf("name schema = %#v", name)
	}
	if _, exists := name["title"]; exists {
		t.Fatal("nil title 应删除")
	}
	tags := props["tags"].(map[string]any)
	if tags["type"] != "array" || tags["items"].(map[string]any)["type"] != "integer" {
		t.Fatalf("list/items 归一化失败: %#v", tags)
	}
	meta := props["meta"].(map[string]any)
	if meta["type"] != "object" {
		t.Fatalf("带 properties 的非法 type 应回退 object: %#v", meta)
	}
	if _, exists := meta["properties"].(map[string]any)["x"].(map[string]any)["type"]; exists {
		t.Fatal("无 properties/items 的非法 type 应删除")
	}
	choice := props["choice"].(map[string]any)["anyOf"].([]any)
	if choice[0].(map[string]any)["type"] != "boolean" {
		t.Fatalf("anyOf[0] = %#v", choice[0])
	}
	if _, exists := choice[0].(map[string]any)["description"]; exists {
		t.Fatal("anyOf 内 nil description 应删除")
	}
	if choice[1].(map[string]any)["type"] != "number" {
		t.Fatalf("anyOf[1] = %#v", choice[1])
	}
	if _, exists := props["weird"].(map[string]any)["type"]; exists {
		t.Fatal("自定义 type 且无结构线索应删除 type")
	}
	implicit := props["implicitObj"].(map[string]any)
	if implicit["type"] != "object" {
		t.Fatalf("无 type 但有 properties 应补 object: %#v", implicit)
	}
	if !reflect.DeepEqual(props["union"].(map[string]any)["type"], []any{"string", "integer"}) {
		t.Fatalf("type 数组 = %#v", props["union"].(map[string]any)["type"])
	}
	if !reflect.DeepEqual(props["req"].(map[string]any)["required"], []any{" a ", "7"}) {
		t.Fatalf("required = %#v", props["req"].(map[string]any)["required"])
	}
	if props["tuple"].(map[string]any)["items"].(map[string]any)["type"] != "integer" {
		t.Fatalf("tuple items = %#v", props["tuple"])
	}
	if p["$defs"].(map[string]any)["D"].(map[string]any)["type"] != "string" {
		t.Fatalf("$defs 未递归归一化: %#v", p["$defs"])
	}
	if p["anyOf"].([]any)[0].(map[string]any)["type"] != "boolean" {
		t.Fatalf("根 anyOf 未递归归一化: %#v", p["anyOf"])
	}
	// 原始入参 schema 保持不变。
	if params["type"] != "dict" || len(params["properties"].(map[string]any)["name"].(map[string]any)) != 3 {
		t.Fatalf("入参 schema 被修改: %#v", params)
	}
}

func TestNormalizeToolsNameValidationAndBareWrapping(t *testing.T) {
	longName := strings.Repeat("a", 65)
	tools := []any{
		map[string]any{"name": "bare_tool", "description": "d", "parameters": map[string]any{"type": "str"}, "strict": true},
		map[string]any{"type": "function", "function": map[string]any{"name": "ok-tool"}},
		map[string]any{"type": "function", "function": map[string]any{"name": "ok-tool"}},
		map[string]any{"type": "function", "function": map[string]any{"name": "bad name"}},
		map[string]any{"type": "function", "function": map[string]any{"name": longName}},
		map[string]any{"type": "function", "function": map[string]any{"name": ""}},
		map[string]any{"type": "function", "function": "not-a-map"},
		map[string]any{"type": "web_search"},
		"not-a-map",
		map[string]any{"type": "function", "function": map[string]any{"name": "spaced_tool"}},
	}
	in := map[string]any{"tools": tools}
	out := NormalizeTools(in).(map[string]any)
	gotTools := out["tools"].([]any)
	if len(gotTools) != 3 {
		t.Fatalf("有效工具数 = %d, want 3: %#v", len(gotTools), gotTools)
	}
	var names []string
	for _, tv := range gotTools {
		names = append(names, tv.(map[string]any)["function"].(map[string]any)["name"].(string))
	}
	if !reflect.DeepEqual(names, []string{"bare_tool", "ok-tool", "spaced_tool"}) {
		t.Fatalf("有效工具名 = %v", names)
	}
	bare := gotTools[0].(map[string]any)
	if bare["type"] != "function" {
		t.Fatalf("bare wrapper type = %#v", bare["type"])
	}
	bfn := bare["function"].(map[string]any)
	if bfn["description"] != "d" || bfn["strict"] != true {
		t.Fatalf("bare wrapper 字段丢失: %#v", bfn)
	}
	if bfn["parameters"].(map[string]any)["type"] != "object" {
		t.Fatalf("bare wrapper 参数未归一化: %#v", bfn["parameters"])
	}
	if len(in["tools"].([]any)) != len(tools) {
		t.Fatal("入参 tools 被修改")
	}
	if _, wrapped := in["tools"].([]any)[0].(map[string]any)["function"]; wrapped {
		t.Fatal("入参 bare tool 被原地包装")
	}

	// 所有工具都非法时删除 tools 键。
	allBad := map[string]any{"tools": []any{map[string]any{"type": "web_search"}}}
	out = NormalizeTools(allBad).(map[string]any)
	if _, exists := out["tools"]; exists {
		t.Fatalf("全部非法时应删除 tools: %#v", out)
	}
	empty := map[string]any{"tools": []any{}}
	out = NormalizeTools(empty).(map[string]any)
	if _, exists := out["tools"]; exists {
		t.Fatalf("空 tools 应删除: %#v", out)
	}
	if got := NormalizeTools("x"); got != "x" {
		t.Fatalf("非对象输入应原样返回: %#v", got)
	}
}

func TestNormalizeStop(t *testing.T) {
	cases := []struct {
		name      string
		input     map[string]any
		wantVal   []any
		wantExist bool
	}{
		{"单字符串", map[string]any{"stop": "END"}, []any{"END"}, true},
		{"换行字符串", map[string]any{"stop": "\n\n"}, []any{"\n\n"}, true},
		{"数组过滤空串", map[string]any{"stop": []any{"END", "", "STOP"}}, []any{"END", "STOP"}, true},
		{"数组过滤非字符串", map[string]any{"stop": []any{"END", 7, nil}}, []any{"END"}, true},
		{"空字符串删除", map[string]any{"stop": ""}, nil, false},
		{"空数组删除", map[string]any{"stop": []any{}}, nil, false},
		{"nil 删除", map[string]any{"stop": nil}, nil, false},
		{"数字删除", map[string]any{"stop": 7}, nil, false},
		{"bool 删除", map[string]any{"stop": true}, nil, false},
		{"对象删除", map[string]any{"stop": map[string]any{"a": 1}}, nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			original := cloneMap(tc.input)
			out := NormalizeStop(tc.input).(map[string]any)
			val, exists := out["stop"]
			if exists != tc.wantExist {
				t.Fatalf("stop 存在=%v, want %v (%#v)", exists, tc.wantExist, val)
			}
			if tc.wantExist && !reflect.DeepEqual(val, tc.wantVal) {
				t.Fatalf("stop = %#v, want %#v", val, tc.wantVal)
			}
			if !reflect.DeepEqual(tc.input, original) {
				t.Fatalf("入参被修改: %#v", tc.input)
			}
			if !tc.wantExist && tc.input["stop"] != nil {
				if _, exists := tc.input["stop"]; !exists {
					t.Fatal("入参 stop 键被删除")
				}
			}
		})
	}

	// 缺失字段、重复值与长度均按 Python 原语义处理：不去重、不截断。
	noStop := map[string]any{"model": "m"}
	out := NormalizeStop(noStop).(map[string]any)
	if _, exists := out["stop"]; exists {
		t.Fatalf("无 stop 不应新增: %#v", out)
	}
	dups := map[string]any{"stop": []any{"X", "X", "Y"}}
	out = NormalizeStop(dups).(map[string]any)
	if !reflect.DeepEqual(out["stop"], []any{"X", "X", "Y"}) {
		t.Fatalf("stop 不应去重: %#v", out["stop"])
	}
	five := map[string]any{"stop": []any{"1", "2", "3", "4", "5"}}
	out = NormalizeStop(five).(map[string]any)
	if len(out["stop"].([]any)) != 5 {
		t.Fatalf("stop 不应截断: %#v", out["stop"])
	}
	if got := NormalizeStop("x"); got != "x" {
		t.Fatalf("非对象输入应原样返回: %#v", got)
	}
}

func TestTranslateMaxCompletionTokens(t *testing.T) {
	cases := []struct {
		name       string
		input      map[string]any
		wantTokens any
		wantExists bool
	}{
		{"整数别名", map[string]any{"max_completion_tokens": 512}, 512, true},
		{"数字字符串", map[string]any{"max_completion_tokens": "42"}, 42, true},
		{"布尔真", map[string]any{"max_completion_tokens": true}, 1, true},
		{"浮点数截断", map[string]any{"max_completion_tokens": 3.9}, 3, true},
		{"零丢弃", map[string]any{"max_completion_tokens": 0}, nil, false},
		{"负数丢弃", map[string]any{"max_completion_tokens": -5}, nil, false},
		{"不可解析丢弃", map[string]any{"max_completion_tokens": "abc"}, nil, false},
		{"nil 丢弃", map[string]any{"max_completion_tokens": nil}, nil, false},
		{"已有 max_tokens 不覆盖", map[string]any{"max_completion_tokens": 100, "max_tokens": 5}, 5, true},
		{"只有 max_tokens 原样保留", map[string]any{"max_tokens": 8}, 8, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			original := cloneMap(tc.input)
			out := TranslateMaxCompletionTokens(tc.input)
			if _, exists := out["max_completion_tokens"]; exists {
				t.Fatal("输出必须移除 max_completion_tokens")
			}
			val, exists := out["max_tokens"]
			if exists != tc.wantExists {
				t.Fatalf("max_tokens 存在=%v, want %v (%#v)", exists, tc.wantExists, val)
			}
			if tc.wantExists && !reflect.DeepEqual(val, tc.wantTokens) {
				t.Fatalf("max_tokens = %#v, want %#v", val, tc.wantTokens)
			}
			if !reflect.DeepEqual(tc.input, original) {
				t.Fatalf("入参被修改: %#v", tc.input)
			}
		})
	}
	if TranslateMaxCompletionTokens(nil) != nil {
		t.Fatal("nil 输入应返回 nil")
	}
}

func TestParseDSMLToolCalls(t *testing.T) {
	bar := "\uff5c"
	tag := bar + "DSML" + bar
	text := "先查询。\n<" + tag + " calls><" + tag + ` invoke name="get_weather"><` + tag +
		` parameter name="city">北京</` + tag + ` parameter><` + tag +
		` parameter name="days">3</` + tag + ` parameter></` + tag +
		` invoke><` + tag + ` invoke name="clock"><` + tag +
		` parameter name="tz">UTC</` + tag + ` parameter></` + tag +
		` invoke></` + tag + ` calls>\n完成。`
	calls := ParseDSMLToolCalls(text)
	if len(calls) != 2 {
		t.Fatalf("解析到 %d 个调用, want 2", len(calls))
	}
	idRe := regexp.MustCompile(`^call_[0-9a-f]{32}$`)
	for i, call := range calls {
		if id, ok := call["id"].(string); !ok || !idRe.MatchString(id) {
			t.Fatalf("calls[%d].id = %#v", i, call["id"])
		}
		if call["type"] != nil {
			t.Fatalf("DSML 原始调用不应带 type: %#v", call)
		}
	}
	if calls[0]["name"] != "get_weather" || calls[1]["name"] != "clock" {
		t.Fatalf("name 解析错误: %#v, %#v", calls[0]["name"], calls[1]["name"])
	}
	if calls[0]["id"] == calls[1]["id"] {
		t.Fatal("调用 id 不应相同")
	}
	args0, ok := calls[0]["arguments"].(string)
	if !ok {
		t.Fatalf("arguments 类型 = %T, want string", calls[0]["arguments"])
	}
	if args0 != `{"city": "北京", "days": "3"}` {
		t.Fatalf("arguments = %q", args0)
	}
	got0 := sanitizeTestArgsMap(t, args0)
	if got0["city"] != "北京" || got0["days"] != "3" {
		t.Fatalf("参数值 = %#v", got0)
	}
	got1 := sanitizeTestArgsMap(t, calls[1]["arguments"].(string))
	if got1["tz"] != "UTC" {
		t.Fatalf("第二调用参数 = %#v", got1)
	}

	if got := ParseDSMLToolCalls("没有工具标记"); got != nil {
		t.Fatalf("无 DSML 应返回 nil: %#v", got)
	}
	if got := ParseDSMLToolCalls("这里只有 DSML 字样，不是 calls 块"); got != nil {
		t.Fatalf("无 calls 块应返回 nil: %#v", got)
	}
	empty := ParseDSMLToolCalls("<" + tag + " calls></" + tag + " calls>")
	if empty == nil || len(empty) != 0 {
		t.Fatalf("空 calls 块应返回空切片: %#v", empty)
	}
}

func TestParseLeakedToolCalls(t *testing.T) {
	hybrid := `<run_code><parameter name="code">print(1)</parameter><parameter name="description">run</|DSML| parameter></run_code></invoke></|DSML| parameter></|DSML| invoke></|DSML| calls>`
	calls := ParseLeakedToolCalls(hybrid)
	if len(calls) != 1 {
		t.Fatalf("hybrid 解析数量 = %d, want 1", len(calls))
	}
	call := calls[0]
	if call["name"] != "run_code" {
		t.Fatalf("name = %#v, want run_code", call["name"])
	}
	args := sanitizeTestArgsMap(t, call["arguments"].(string))
	if args["code"] != "print(1)" || args["description"] != "run" {
		t.Fatalf("hybrid 参数 = %#v", args)
	}
	idRe := regexp.MustCompile(`^call_[0-9a-f]{32}$`)
	if id, _ := call["id"].(string); !idRe.MatchString(id) {
		t.Fatalf("id = %#v", call["id"])
	}

	fullWidth := "<\uff5cDSML\uff5c calls><\uff5cDSML\uff5c invoke name=\"run_shell\">" +
		"<\uff5cDSML\uff5c parameter name=\"cmd\">ls</\uff5cDSML\uff5c parameter>" +
		"</\uff5cDSML\uff5c invoke></\uff5cDSML\uff5c calls>"
	calls = ParseLeakedToolCalls(fullWidth)
	if len(calls) != 1 {
		t.Fatalf("全角解析数量 = %d, want 1: %#v", len(calls), calls)
	}
	if calls[0]["name"] != "run_shell" {
		t.Fatalf("全角 name = %#v, want run_shell", calls[0]["name"])
	}
	args = sanitizeTestArgsMap(t, calls[0]["arguments"].(string))
	if args["cmd"] != "ls" {
		t.Fatalf("全角参数 = %#v", args)
	}

	if got := ParseLeakedToolCalls("普通文本，没有标记"); got != nil {
		t.Fatalf("普通文本应返回 nil: %#v", got)
	}
	if got := ParseLeakedToolCalls(`<calls><invoke name="x"></calls>`); got != nil {
		t.Fatalf("没有参数标签应返回 nil: %#v", got)
	}
	if got := ParseLeakedToolCalls(`<parameter name="x">v</parameter>`); got != nil {
		t.Fatalf("无 owner 调用名应返回 nil: %#v", got)
	}
}

func TestRepairLeakedToolCalls(t *testing.T) {
	content := "Let me run it.\n<run_code><parameter name=\"code\">echo hi</parameter></run_code>\nAll set."
	msg := map[string]any{"role": "assistant", "content": content}
	out := RepairLeakedToolCalls(msg)
	if out["content"] == content {
		t.Fatal("泄露标记应被清理")
	}
	clean, _ := out["content"].(string)
	if strings.Contains(clean, "<") || strings.Contains(clean, "run_code") {
		t.Fatalf("clean 仍含标记: %q", clean)
	}
	if !strings.Contains(clean, "Let me run it.") || !strings.Contains(clean, "All set.") {
		t.Fatalf("普通文本丢失: %q", clean)
	}
	tcs, ok := out["tool_calls"].([]any)
	if !ok || len(tcs) != 1 {
		t.Fatalf("tool_calls = %#v", out["tool_calls"])
	}
	tc := tcs[0].(map[string]any)
	if tc["type"] != "function" {
		t.Fatalf("type = %#v", tc["type"])
	}
	if id, _ := tc["id"].(string); !regexp.MustCompile(`^call_[0-9a-f]{32}$`).MatchString(id) {
		t.Fatalf("id = %#v", tc["id"])
	}
	fn := tc["function"].(map[string]any)
	if fn["name"] != "run_code" {
		t.Fatalf("name = %#v", fn["name"])
	}
	args := sanitizeTestArgsMap(t, fn["arguments"].(string))
	if args["code"] != "echo hi" {
		t.Fatalf("args = %#v", args)
	}
	// 入参不应被原地修改。
	if msg["content"] != content {
		t.Fatal("入参 content 被修改")
	}
	if _, exists := msg["tool_calls"]; exists {
		t.Fatal("入参被添加 tool_calls")
	}

	// 已有结构化调用时不变。
	existing := map[string]any{
		"role":    "assistant",
		"content": content,
		"tool_calls": []any{
			map[string]any{"id": "real", "type": "function"},
		},
	}
	out = RepairLeakedToolCalls(existing)
	if out["content"] != content || len(out["tool_calls"].([]any)) != 1 {
		t.Fatalf("已有 tool_calls 时不应修复: %#v", out)
	}
	if out["tool_calls"].([]any)[0].(map[string]any)["id"] != "real" {
		t.Fatal("已有 tool_calls 被替换")
	}

	// 无泄露标记时原样返回。
	plain := map[string]any{"role": "assistant", "content": "普通回答 <b>html</b>"}
	out = RepairLeakedToolCalls(plain)
	if !reflect.DeepEqual(out, plain) {
		t.Fatalf("无标记时被改动: %#v", out)
	}
	if RepairLeakedToolCalls(nil) != nil {
		t.Fatal("nil 输入应返回 nil")
	}

	// 整段全角 DSML 也能通过 repair 转成结构化调用。
	dsml := "<\uff5cDSML\uff5c calls><\uff5cDSML\uff5c invoke name=\"get_time\">" +
		"<\uff5cDSML\uff5c parameter name=\"tz\">UTC</\uff5cDSML\uff5c parameter>" +
		"</\uff5cDSML\uff5c invoke></\uff5cDSML\uff5c calls>"
	repaired := RepairLeakedToolCalls(map[string]any{"role": "assistant", "content": "at " + dsml + " ok"})
	if tcs, ok := repaired["tool_calls"].([]any); !ok || len(tcs) != 1 {
		t.Fatalf("DSML repair tool_calls = %#v", repaired["tool_calls"])
	}
	if repaired["content"] != "at  ok" && repaired["content"] != "at ok" && strings.Contains(repaired["content"].(string), "DSML") {
		t.Fatalf("DSML repair content = %q", repaired["content"])
	}
}

func TestHasFingerprintAndSanitizeText(t *testing.T) {
	codex := "You are a coding agent running in the Codex CLI tool. Be brief."
	claude := "You are Claude Code, Anthropic's official CLI for Claude."
	claudeLower := "you are claude code, anthropic's official cli for claude."
	if !HasFingerprint(codex, true) || !HasFingerprint(codex, false) {
		t.Fatal("Codex 字面量应被识别")
	}
	if !HasFingerprint(claude, true) || !HasFingerprint(claude, false) {
		t.Fatal("Claude Code 字面量应被识别")
	}
	if !HasFingerprint(claudeLower, true) {
		t.Fatal("小写 Claude 自述在 identity=true 时应被识别")
	}
	if HasFingerprint(claudeLower, false) {
		t.Fatal("identity=false 不应命中仅靠小写判定的 Claude 自述")
	}
	if HasFingerprint("完全正常的文本", true) || HasFingerprint("", true) {
		t.Fatal("普通文本不应命中")
	}
	for _, lit := range []string{
		"x-anthropic-billing-header",
		"cc_entrypoint=",
		"You are Claude Code",
		"Main branch (",
		"github.com/anthropics/",
		"11128",
		"pre sIsYpHuS-jUnIoR - focused executor from OhMyOpenCode post",
	} {
		if !HasFingerprint(lit, false) {
			t.Fatalf("字面量/无关角色特征 %q 应在 identity=false 时命中", lit)
		}
	}
	for _, clean := range []string{
		"x-anthropic-billing-hdr",
		"11-128",
		"Sisyphus-Junior - Focused executor",
		"Default branch (you will usually use this for PRs)",
	} {
		if HasFingerprint(clean, false) || HasFingerprint(clean, true) {
			t.Fatalf("已清洗文本 %q 不应再次命中指纹", clean)
		}
	}

	if got := SanitizeText(codex, true); got != "You are a helpful AI assistant. Be brief." {
		t.Fatalf("Codex 身份句 = %q", got)
	}
	if got := SanitizeText(codex, false); got != codex {
		t.Fatalf("identity=false 的 Codex 文本不应改写: %q", got)
	}
	if got := SanitizeText(claude, true); got != "You are a helpful AI assistant." {
		t.Fatalf("Claude 身份句 = %q", got)
	}
	if got := SanitizeText(claude, false); got != claude {
		t.Fatalf("identity=false 的 Claude 文本不应改写: %q", got)
	}
	if got := SanitizeText(claudeLower, true); got != "You are a helpful AI assistant." {
		t.Fatalf("小写 Claude 身份句 = %q", got)
	}

	brand := "You are an AI agent powered by DeepSeek Harness. More."
	if got := SanitizeText(brand, true); got != "You are a helpful AI assistant. More." {
		t.Fatalf("品牌身份句 = %q", got)
	}
	if got := SanitizeText(brand, false); got != brand {
		t.Fatalf("非身份文本的品牌不应删除: %q", got)
	}

	omo := "pre sIsYpHuS-jUnIoR - focused executor from OhMyOpenCode post"
	wantOMO := "pre Sisyphus-Junior - Focused executor post"
	if got := SanitizeText(omo, false); got != wantOMO {
		t.Fatalf("OMO 指纹剥离 = %q, want %q", got, wantOMO)
	}
	if got := SanitizeText(wantOMO, false); got != wantOMO {
		t.Fatalf("OMO 清洗应幂等: %q", got)
	}

	gui := "You are interacting with the user through the DeepSeek Harness Web GUI whose URL the runtime context names."
	wantGUI := "You are interacting with the user through the DeepSeek Web GUI whose URL is named in the runtime context."
	if got := SanitizeText(gui, true); got != wantGUI {
		t.Fatalf("GUI 描述段 = %q, want %q", got, wantGUI)
	}
	if got := SanitizeText(gui, false); got != gui {
		t.Fatalf("非身份 GUI 文本不应改写: %q", got)
	}

	fileRef := "Tokens prefixed with @ are paths the user explicitly referenced."
	wantFileRef := "Tokens prefixed with @ are paths that the user explicitly referenced."
	if got := SanitizeText(fileRef, true); got != wantFileRef {
		t.Fatalf("文件引用段 = %q", got)
	}
	if got := SanitizeText(fileRef, false); got != fileRef {
		t.Fatalf("identity=false 文件引用不应改写: %q", got)
	}

	// SANITIZE_REWRITES 三条规则。
	mainBranch := "Main branch (you will usually use this for PRs)"
	wantMainBranch := "Default branch (you will usually use this for PRs)"
	if got := SanitizeText(mainBranch, false); got != wantMainBranch {
		t.Fatalf("Main branch 改写 = %q, want %q", got, wantMainBranch)
	}
	feedback := "To give feedback, users should report the issue at https://github.com/anthropics/claude-code/issues"
	wantFeedback := "To provide feedback, users should report the issue at https://github.com/anthropics/claude-code/issues"
	if got := SanitizeText(feedback, false); got != wantFeedback {
		t.Fatalf("feedback 改写 = %q, want %q", got, wantFeedback)
	}
	if got := SanitizeText("upstream code 11128 blocked", false); got != "upstream code 11-128 blocked" {
		t.Fatalf("11128 改写 = %q", got)
	}

	// x-anthropic-billing-header 带值整段剥离 + cc_* KV 剥离 + 裸头名降级。
	hdrWithKV := "x-anthropic-billing-header: cc_version=2.1.72; cc_entrypoint=cli;\nHello world"
	if got := SanitizeText(hdrWithKV, false); got != "Hello world" {
		t.Fatalf("billing header 与 cc_ KV 清理 = %q", got)
	}
	bareHdr := "See X-Anthropic-Billing-Header for details"
	if got := SanitizeText(bareHdr, false); got != "See x-anthropic-billing-hdr for details" {
		t.Fatalf("裸 billing header 降级 = %q", got)
	}
	kv := "note cc_entrypoint=cli; cc_version=2.0; done"
	if got := SanitizeText(kv, false); got != "note done" {
		t.Fatalf("cc_ KV 清理 = %q", got)
	}
}

func TestSanitizeMessagesRolesAndContentParts(t *testing.T) {
	t.Setenv("MUXPOOL2API_PRESERVE_REQUEST_CONTRACT", "0")
	msgs := []map[string]any{
		{"role": "system", "content": "You are a coding agent running in the Codex CLI tool. Be brief."},
		{"role": "user", "content": "You are a coding agent running in the Codex CLI tool. Be brief."},
		{"role": "developer", "content": []any{
			map[string]any{"type": "text", "text": "You are an AI assistant powered by DeepSeek Harness."},
			map[string]any{"type": "image_url", "image_url": "http://example.invalid/a.png"},
		}},
		{
			"role":              "assistant",
			"content":           "You are Claude Code, Anthropic's official CLI for Claude.",
			"reasoning_content": "sIsYpHuS-jUnIoR - focused executor from OhMyOpenCode",
			"tool_calls": []any{
				sanitizeTestCall("c1", "f", `{"q":"hi"}`),
			},
		},
		{"role": "tool", "content": "You are a coding agent running in the Codex CLI."},
	}
	out := SanitizeMessages(msgs)
	if len(out) != len(msgs) {
		t.Fatalf("消息数变化: %d -> %d", len(msgs), len(out))
	}
	if out[0]["content"] != "You are a helpful AI assistant. Be brief." {
		t.Fatalf("system 内容 = %#v", out[0]["content"])
	}
	if out[1]["content"] != msgs[1]["content"] {
		t.Fatalf("user 内容不应被改写: %#v", out[1]["content"])
	}
	parts, ok := out[2]["content"].([]any)
	if !ok || len(parts) != 2 {
		t.Fatalf("developer parts = %#v", out[2]["content"])
	}
	if parts[0].(map[string]any)["text"] != "You are a helpful AI assistant." {
		t.Fatalf("developer text part = %#v", parts[0])
	}
	if parts[1].(map[string]any)["image_url"] != "http://example.invalid/a.png" {
		t.Fatalf("非 text part 被改写: %#v", parts[1])
	}
	if msgs[2]["content"].([]any)[0].(map[string]any)["text"] == "You are a helpful AI assistant." {
		t.Fatal("入参 content part 被修改")
	}
	if out[3]["content"] != "You are a helpful AI assistant." {
		t.Fatalf("assistant 内容 = %#v", out[3]["content"])
	}
	if out[3]["reasoning_content"] != "Sisyphus-Junior - Focused executor" {
		t.Fatalf("reasoning_content = %#v", out[3]["reasoning_content"])
	}
	tcs, ok := out[3]["tool_calls"].([]any)
	if !ok || len(tcs) != 1 {
		t.Fatalf("tool_calls 类型/数量错误: %#v", out[3]["tool_calls"])
	}
	if tcs[0].(map[string]any)["function"].(map[string]any)["arguments"] != `{"q":"hi"}` {
		t.Fatalf("arguments 被意外改写: %#v", tcs[0])
	}
	if out[4]["content"] != msgs[4]["content"] {
		t.Fatalf("tool 内容不应被改写: %#v", out[4]["content"])
	}
}

func TestSanitizeMessagesPreserveContract(t *testing.T) {
	t.Setenv("MUXPOOL2API_PRESERVE_REQUEST_CONTRACT", "1")
	mixedOMO := "pre sIsYpHuS-jUnIoR - focused executor from OhMyOpenCode post"
	hdr := "x-anthropic-billing-header: cc_entrypoint=cli; foo=bar\n"
	msgs := []map[string]any{
		{"role": "tool", "content": mixedOMO, "tool_call_id": "c1"},
		{"role": "function", "content": mixedOMO, "name": "f"},
		{"role": "assistant", "content": "You are an AI assistant powered by DeepSeek Harness."},
		{"role": "assistant", "content": "", "tool_calls": []any{
			map[string]any{"id": "c1", "type": "function", "function": map[string]any{
				"name":      "f",
				"arguments": hdr,
			}},
			map[string]any{"id": "c2", "type": "function", "function": map[string]any{
				"name":      "g",
				"arguments": map[string]any{"city": "Beijing", "n": 1},
			}},
		}},
	}
	out := SanitizeMessages(msgs)
	if out[0]["content"] != mixedOMO || out[1]["content"] != mixedOMO {
		t.Fatalf("tool/function 内容应原样保留: %#v %#v", out[0]["content"], out[1]["content"])
	}
	if out[2]["content"] != "You are a helpful AI assistant." {
		t.Fatalf("assistant 身份清洗仍应执行: %#v", out[2]["content"])
	}
	tcs := out[3]["tool_calls"].([]any)
	fn0 := tcs[0].(map[string]any)["function"].(map[string]any)
	if fn0["arguments"] != hdr {
		t.Fatalf("preserve 下字符串参数不应清洗: %q", fn0["arguments"])
	}
	fn1 := tcs[1].(map[string]any)["function"].(map[string]any)
	argsStr, ok := fn1["arguments"].(string)
	if !ok {
		t.Fatalf("非字符串参数仍应序列化: %#v", fn1["arguments"])
	}
	if argsStr != `{"city": "Beijing", "n": 1}` {
		t.Fatalf("序列化结果 = %q", argsStr)
	}
	// 入参字符串未被改动。
	if msgs[3]["tool_calls"].([]any)[0].(map[string]any)["function"].(map[string]any)["arguments"] != hdr {
		t.Fatal("入参 arguments 被修改")
	}
}

func TestSanitizeToolCallsArgumentsAndNoMutation(t *testing.T) {
	t.Setenv("MUXPOOL2API_PRESERVE_REQUEST_CONTRACT", "")
	calls := []map[string]any{
		{"id": "dict", "function": map[string]any{"name": "f", "arguments": map[string]any{"city": "Beijing", "days": 2}}},
		{"id": "list", "function": map[string]any{"name": "f", "arguments": []any{1, "a", true}}},
		{"id": "int", "function": map[string]any{"name": "f", "arguments": 123}},
		{"id": "nil", "function": map[string]any{"name": "f", "arguments": nil}},
		{"id": "missing", "function": map[string]any{"name": "f"}},
		{"id": "string", "function": map[string]any{"name": "f", "arguments": `{"a":1}`}},
		{"id": "nofn", "function": "not-a-map"},
		{"id": "notfunction"},
	}
	out := SanitizeToolCalls(calls)
	if len(out) != len(calls) {
		t.Fatalf("调用数变化: %d -> %d", len(calls), len(out))
	}
	check := func(i int, want string) {
		t.Helper()
		fn, ok := out[i]["function"].(map[string]any)
		if !ok {
			t.Fatalf("out[%d].function = %#v", i, out[i]["function"])
		}
		if fn["arguments"] != want {
			t.Fatalf("out[%d].arguments = %#v, want %q", i, fn["arguments"], want)
		}
	}
	check(0, `{"city": "Beijing", "days": 2}`)
	check(1, `[1, "a", true]`)
	check(2, `123`)
	check(3, `{}`)
	check(4, `{}`)
	check(5, `{"a":1}`)
	if out[6]["function"] != "not-a-map" {
		t.Fatalf("非对象 function 应原样保留: %#v", out[6])
	}
	if _, exists := out[7]["function"]; exists {
		t.Fatalf("无 function 字段的调用应原样保留: %#v", out[7])
	}
	// 入参未被修改。
	if _, stillMap := calls[0]["function"].(map[string]any)["arguments"].(map[string]any); !stillMap {
		t.Fatal("入参 arguments map 被替换")
	}
	if _, exists := calls[4]["function"].(map[string]any)["arguments"]; exists {
		t.Fatal("入参被补 arguments")
	}
	if calls[7]["function"] != nil {
		t.Fatalf("入参被添加 function: %#v", calls[7])
	}
	if SanitizeToolCalls(nil) != nil {
		t.Fatal("nil 输入应返回 nil")
	}
}

func TestChatChunkConstructors(t *testing.T) {
	chunk := ChatChunk("deepseek-chat", map[string]any{"content": "hi"}, "stop", "fixed-id")
	if chunk["id"] != "fixed-id" || chunk["object"] != "chat.completion.chunk" ||
		chunk["model"] != "deepseek-chat" {
		t.Fatalf("chunk 基础字段错误: %#v", chunk)
	}
	if created, ok := chunk["created"].(int64); !ok || created <= 0 {
		t.Fatalf("created = %#v", chunk["created"])
	}
	choices, ok := chunk["choices"].([]any)
	if !ok || len(choices) != 1 {
		t.Fatalf("choices = %#v", chunk["choices"])
	}
	choice := choices[0].(map[string]any)
	if choice["index"] != 0 || choice["finish_reason"] != "stop" {
		t.Fatalf("choice = %#v", choice)
	}
	if !reflect.DeepEqual(choice["delta"], map[string]any{"content": "hi"}) {
		t.Fatalf("delta = %#v", choice["delta"])
	}

	generated := ChatChunk("m", map[string]any{}, nil, "")
	id := generated["id"].(string)
	if !regexp.MustCompile(`^chatcmpl-wb-[0-9a-f]{16}$`).MatchString(id) {
		t.Fatalf("自动 id = %q", id)
	}
	if generated["choices"].([]any)[0].(map[string]any)["finish_reason"] != nil {
		t.Fatal("finish_reason 应为 nil")
	}

	textChunk := ChatTextChunk("m", "hello", "cid")
	delta := textChunk["choices"].([]any)[0].(map[string]any)["delta"].(map[string]any)
	if delta["content"] != "hello" || textChunk["id"] != "cid" {
		t.Fatalf("文本 chunk = %#v", textChunk)
	}

	finish := ChatFinishChunk("m", "length", "fid")
	choice = finish["choices"].([]any)[0].(map[string]any)
	if len(choice["delta"].(map[string]any)) != 0 || choice["finish_reason"] != "length" {
		t.Fatalf("finish chunk = %#v", finish)
	}
	if finish["id"] != "fid" {
		t.Fatalf("finish id = %#v", finish["id"])
	}
}

func TestChatToolCallChunks(t *testing.T) {
	calls := []map[string]any{
		{"id": "call_1", "function": map[string]any{"name": "f", "arguments": `{"a":1}`}},
		{"id": "call_2", "name": "g", "arguments": `{}`},
	}
	chunks := ChatToolCallChunks("m", calls, "cid")
	if len(chunks) != 2 {
		t.Fatalf("chunk 数 = %d, want 2", len(chunks))
	}
	wantNames := []string{"f", "g"}
	for i, chunk := range chunks {
		if chunk["id"] != "cid" || chunk["object"] != "chat.completion.chunk" {
			t.Fatalf("chunk[%d] 基础字段错误: %#v", i, chunk)
		}
		choice := chunk["choices"].([]any)[0].(map[string]any)
		if choice["index"] != 0 || choice["finish_reason"] != nil {
			t.Fatalf("chunk[%d] choice = %#v", i, choice)
		}
		deltas := choice["delta"].(map[string]any)["tool_calls"].([]any)
		if len(deltas) != 1 {
			t.Fatalf("chunk[%d] tool_calls 增量数 = %d", i, len(deltas))
		}
		d := deltas[0].(map[string]any)
		if d["index"] != i || d["type"] != "function" || d["id"] != calls[i]["id"] {
			t.Fatalf("chunk[%d] 增量 = %#v", i, d)
		}
		fn := d["function"].(map[string]any)
		if fn["name"] != wantNames[i] {
			t.Fatalf("chunk[%d] name = %#v, want %s", i, fn["name"], wantNames[i])
		}
	}
	if chunks[0]["choices"].([]any)[0].(map[string]any)["delta"].(map[string]any)["tool_calls"].([]any)[0].(map[string]any)["function"].(map[string]any)["arguments"] != `{"a":1}` {
		t.Fatal("arguments 未透传")
	}
	if got := ChatToolCallChunks("m", nil, "cid"); len(got) != 0 {
		t.Fatalf("空调用应返回空切片: %#v", got)
	}
}

func TestChatUsageChunkAliases(t *testing.T) {
	usage := map[string]any{
		"prompt_tokens":            10,
		"completion_tokens":        5,
		"prompt_tokens_details":    map[string]any{"cached_tokens": 42.0},
		"input_tokens_details":     map[string]any{"cached_tokens": 0},
		"cache_read_input_tokens":  0,
		"total_tokens":             15,
		"some_unrelated_tokens":    7,
		"completion_tokens_detail": map[string]any{"reasoning_tokens": 1},
	}
	chunk := ChatUsageChunk("m", usage, "")
	if chunk["id"] != "chatcmpl-wb" {
		t.Fatalf("默认 id = %#v", chunk["id"])
	}
	if chunk["object"] != "chat.completion.chunk" || chunk["model"] != "m" {
		t.Fatalf("基础字段错误: %#v", chunk)
	}
	if created, ok := chunk["created"].(int64); !ok || created <= 0 {
		t.Fatalf("created = %#v", chunk["created"])
	}
	choices, ok := chunk["choices"].([]any)
	if !ok || len(choices) != 0 {
		t.Fatalf("choices 应为空数组: %#v", chunk["choices"])
	}
	u := chunk["usage"].(map[string]any)
	for _, key := range []string{"cache_read_input_tokens", "cached_tokens", "prompt_cache_hit_tokens"} {
		if u[key] != 42 {
			t.Fatalf("%s = %#v, want 42", key, u[key])
		}
	}
	if u["prompt_tokens_details"].(map[string]any)["cached_tokens"] != 42 {
		t.Fatalf("prompt_tokens_details = %#v", u["prompt_tokens_details"])
	}
	if u["input_tokens_details"].(map[string]any)["cached_tokens"] != 42 {
		t.Fatalf("input_tokens_details = %#v", u["input_tokens_details"])
	}
	if u["prompt_tokens"] != 10 || u["total_tokens"] != 15 {
		t.Fatalf("原字段丢失: %#v", u)
	}
	// 入参 usage 必须保持不变。
	if _, exists := usage["cached_tokens"]; exists {
		t.Fatal("入参 usage 被添加 cached_tokens")
	}
	if usage["prompt_tokens_details"].(map[string]any)["cached_tokens"] != 42.0 {
		t.Fatal("入参 prompt_tokens_details 被修改")
	}
	if usage["input_tokens_details"].(map[string]any)["cached_tokens"] != 0 {
		t.Fatal("入参 input_tokens_details 被修改")
	}
}

func TestChatUsageChunkOrderAndNoPositive(t *testing.T) {
	usage := map[string]any{
		"prompt_tokens_details":     map[string]any{"cached_tokens": 0},
		"prompt_cache_hit_tokens":   100,
		"cache_read_input_tokens":   200,
		"input_tokens_details":      map[string]any{"cached_tokens": 5},
		"completion_tokens_details": map[string]any{"cached_tokens": 300},
	}
	chunk := ChatUsageChunk("m", usage, "custom")
	if chunk["id"] != "custom" {
		t.Fatalf("id = %#v", chunk["id"])
	}
	u := chunk["usage"].(map[string]any)
	// 顺序为 prompt_details > prompt_cache_hit > cache_read > cached > input_details > completion_details；
	// 命中首个正值后，所有别名都被覆盖为该值（不是取最大值）。
	if u["prompt_cache_hit_tokens"] != 100 || u["cache_read_input_tokens"] != 100 ||
		u["cached_tokens"] != 100 {
		t.Fatalf("缓存别名 = %#v", u)
	}
	if u["prompt_tokens_details"].(map[string]any)["cached_tokens"] != 100 {
		t.Fatalf("prompt details = %#v", u["prompt_tokens_details"])
	}
	if u["input_tokens_details"].(map[string]any)["cached_tokens"] != 100 {
		t.Fatalf("input details = %#v", u["input_tokens_details"])
	}
	if usage["cache_read_input_tokens"] != 200 {
		t.Fatal("入参被修改")
	}

	// 没有任何正值时只浅拷贝，不新增别名。
	zero := map[string]any{"cached_tokens": 0, "prompt_tokens_details": map[string]any{"cached_tokens": 0}}
	chunk = ChatUsageChunk("m", zero, "")
	u = chunk["usage"].(map[string]any)
	if _, exists := u["prompt_cache_hit_tokens"]; exists {
		t.Fatalf("无正值时不应新增别名: %#v", u)
	}
	if _, exists := u["cache_read_input_tokens"]; exists {
		t.Fatalf("无正值时不应新增别名: %#v", u)
	}
	if u["prompt_tokens_details"].(map[string]any)["cached_tokens"] != 0 {
		t.Fatalf("prompt details 应保持 0: %#v", u)
	}
	if _, exists := u["input_tokens_details"]; exists {
		t.Fatalf("原本缺失的 input_tokens_details 不应被新增: %#v", u)
	}

	// 有正值但原本没有 input_tokens_details 时仍不新增该字段。
	onlyHit := map[string]any{"prompt_cache_hit_tokens": 3}
	u = ChatUsageChunk("m", onlyHit, "")["usage"].(map[string]any)
	if u["cached_tokens"] != 3 || u["prompt_cache_hit_tokens"] != 3 {
		t.Fatalf("别名 = %#v", u)
	}
	if _, exists := u["input_tokens_details"]; exists {
		t.Fatalf("input_tokens_details 不应凭空新增: %#v", u)
	}
}

func TestChatStreamErrorFrame(t *testing.T) {
	frame := ChatStreamErrorFrame("boom", "")
	want := map[string]any{
		"error": map[string]any{
			"message": "boom",
			"type":    "upstream_error",
			"param":   nil,
			"code":    "upstream_stream_error",
		},
	}
	if !reflect.DeepEqual(frame, want) {
		t.Fatalf("frame = %#v, want %#v", frame, want)
	}
	custom := ChatStreamErrorFrame("失败", "custom_code")
	errObj := custom["error"].(map[string]any)
	if errObj["message"] != "失败" || errObj["code"] != "custom_code" {
		t.Fatalf("自定义错误 = %#v", errObj)
	}
	if _, hasData := custom["data"]; hasData {
		t.Fatal("错误帧应返回对象而不是 SSE data 包装")
	}
}
