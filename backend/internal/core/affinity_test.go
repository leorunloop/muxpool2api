package core

import (
	"testing"
	"time"
)

func TestSessionAffinityMRUAndLimit(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	clock := base
	aff := NewSessionAffinity(time.Hour, 10, 3)
	aff.SetClock(func() time.Time { return clock })

	aff.Bind("s1", "uid-a")
	clock = clock.Add(time.Second)
	aff.Bind("s1", "uid-b")
	clock = clock.Add(time.Second)
	aff.Bind("s1", "uid-c")
	clock = clock.Add(time.Second)
	aff.Bind("s1", "uid-d") // 超过 history=3，最旧的 uid-a 被挤掉

	recent := aff.Recent("s1")
	if len(recent) != 3 {
		t.Fatalf("历史应保留 3 条，实际 %d: %v", len(recent), recent)
	}
	if recent[0] != "uid-d" || recent[1] != "uid-c" || recent[2] != "uid-b" {
		t.Fatalf("MRU 顺序错误: %v", recent)
	}

	// 重复 bind 应去重并把该账号提到最前，而不是产生重复项。
	aff.Bind("s1", "uid-c")
	recent = aff.Recent("s1")
	if len(recent) != 3 || recent[0] != "uid-c" {
		t.Fatalf("重复 bind 后顺序错误: %v", recent)
	}
	if count := countOf(recent, "uid-c"); count != 1 {
		t.Fatalf("重复 bind 应去重，实际出现 %d 次", count)
	}
}

func TestSessionAffinityGetExtendsTTL(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	clock := base
	aff := NewSessionAffinity(time.Hour, 10, 3)
	aff.SetClock(func() time.Time { return clock })

	aff.Bind("s1", "uid-a")
	clock = clock.Add(50 * time.Minute)
	if got := aff.Get("s1"); got != "uid-a" {
		t.Fatalf("未过期时应命中，实际 %q", got)
	}
	// Get 命中后顺延 TTL：再过 50 分钟仍然有效。
	clock = clock.Add(50 * time.Minute)
	if got := aff.Get("s1"); got != "uid-a" {
		t.Fatalf("Get 应顺延 TTL，实际 %q", got)
	}
	// 不再访问后过期。
	clock = clock.Add(61 * time.Minute)
	if got := aff.Get("s1"); got != "" {
		t.Fatalf("过期后不应命中，实际 %q", got)
	}
	if recent := aff.Recent("s1"); len(recent) != 0 {
		t.Fatalf("过期项应被清理，实际 %v", recent)
	}
}

func TestSessionAffinityDemoteAndUnbind(t *testing.T) {
	aff := NewSessionAffinity(time.Hour, 10, 3)
	aff.Bind("s1", "uid-a")
	aff.Bind("s1", "uid-b")

	aff.Demote("s1", "")
	recent := aff.Recent("s1")
	if len(recent) != 1 || recent[0] != "uid-a" {
		t.Fatalf("Demote 空 uid 应丢弃队首，实际 %v", recent)
	}

	aff.Bind("s1", "uid-c")
	aff.Demote("s1", "uid-c")
	recent = aff.Recent("s1")
	if len(recent) != 1 || recent[0] != "uid-a" {
		t.Fatalf("Demote 指定 uid 后应只剩 uid-a，实际 %v", recent)
	}

	aff.Unbind("s1")
	if aff.Len() != 0 {
		t.Fatalf("Unbind 后应无会话，实际 %d", aff.Len())
	}
}

func TestSessionAffinityEvictionWhenFull(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	clock := base
	aff := NewSessionAffinity(time.Hour, 2, 3)
	aff.SetClock(func() time.Time { return clock })

	aff.Bind("s1", "uid-a")
	clock = clock.Add(time.Second)
	aff.Bind("s2", "uid-b")
	if aff.Len() != 2 {
		t.Fatalf("应容纳 2 个会话，实际 %d", aff.Len())
	}
	clock = clock.Add(time.Second)
	aff.Bind("s3", "uid-c") // 表满，淘汰最旧过期的 s1
	if aff.Len() != 2 {
		t.Fatalf("表满后仍应维持上限 2，实际 %d", aff.Len())
	}
	if got := aff.Get("s1"); got != "" {
		t.Fatalf("s1 应被淘汰，实际 %q", got)
	}
	if got := aff.Get("s3"); got != "uid-c" {
		t.Fatalf("新会话应保留，实际 %q", got)
	}
}

func countOf(items []string, want string) int {
	count := 0
	for _, item := range items {
		if item == want {
			count++
		}
	}
	return count
}
