package usage

import (
	"context"
	"math"
	"math/rand/v2"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"muxpool2api/backend/internal/core"
)

const creditSweepDefaultConcurrency = 4

// CreditsSweepGap 返回账号间节流的 (lo, hi)。
//
// 按当前规范_credits_sweep_gap_seconds：MUXPOOL2API_CREDITS_SWEEP_GAP_MS 可以是
// "min-max" 或单个数字（单位毫秒）；hi < lo 自动交换，负数钳到 0；变量为空、
// 解析失败或非有限值时回落默认 (800ms, 1200ms)。
func CreditsSweepGap() (time.Duration, time.Duration) {
	loMS, hiMS := 800.0, 1200.0
	raw := strings.TrimSpace(os.Getenv("MUXPOOL2API_CREDITS_SWEEP_GAP_MS"))
	if raw != "" {
		var lo, hi float64
		var err error
		if idx := strings.Index(raw, "-"); idx >= 0 {
			lo, err = strconv.ParseFloat(strings.TrimSpace(raw[:idx]), 64)
			if err == nil {
				hi, err = strconv.ParseFloat(strings.TrimSpace(raw[idx+1:]), 64)
			}
		} else {
			lo, err = strconv.ParseFloat(raw, 64)
			hi = lo
		}
		if err == nil && !math.IsNaN(lo) && !math.IsNaN(hi) && !math.IsInf(lo, 0) && !math.IsInf(hi, 0) {
			if hi < lo {
				lo, hi = hi, lo
			}
			loMS, hiMS = math.Max(0, lo), math.Max(0, hi)
		}
	}
	return quotaMilliseconds(loMS), quotaMilliseconds(hiMS)
}

func quotaMilliseconds(ms float64) time.Duration {
	if ms <= 0 {
		return 0
	}
	maxMS := float64(math.MaxInt64) / float64(time.Millisecond)
	if ms > maxMS {
		return time.Duration(math.MaxInt64)
	}
	return time.Duration(ms * float64(time.Millisecond))
}

// CreditSweepOptions 控制一次批量额度刷新。
type CreditSweepOptions struct {
	// Fetch 抓取并保存一个账号的额度。返回 Python fetch_credits 同形的 map。
	Fetch func(ctx context.Context, account *core.Account) map[string]any
	// Paced 为 true 时账号之间按 MUXPOOL2API_CREDITS_SWEEP_GAP_MS 间隔启动。
	Paced bool
	// Concurrency 是同时在途的刷新数量，<=0 时默认 4。
	Concurrency int
}

func creditSweepSleep(ctx context.Context, duration time.Duration) error {
	if duration <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func creditSweepOne(ctx context.Context, target *core.Account, fetch func(context.Context, *core.Account) map[string]any) (result map[string]any) {
	defer func() {
		if recovered := recover(); recovered != nil {
			result = map[string]any{
				"uid": target.UID, "ok": false, "credits": target.Credits,
				"error": strValue(recovered),
			}
		}
	}()
	if fetch == nil {
		return map[string]any{
			"uid": target.UID, "ok": false, "credits": target.Credits,
			"error": "额度刷新缺少取数回调",
		}
	}
	res := fetch(ctx, target)
	if res == nil {
		res = map[string]any{"ok": false, "error": "额度刷新未返回结果"}
	}
	var errValue any = ""
	if value, exists := res["error"]; exists {
		errValue = value
	}
	return map[string]any{
		"uid":     target.UID,
		"ok":      truthy(res["ok"]),
		"credits": target.Credits,
		"error":   errValue,
	}
}

// SweepAccountCredits 并发刷新一批账号的额度，结果顺序与输入顺序一致。
//
// 并发用 errgroup.SetLimit 限制；Paced 时用一个只按预约时刻发一枚令牌的门
// （等价于无突发的令牌桶）保证相邻账号请求的启动间隔落在 [lo, hi]，首个立即
// 启动。nil 目标被跳过。单个账号的取数 panic 只记为该账号失败，不影响其余。
// 环境变量在每次调用时读取，便于测试调整。
func SweepAccountCredits(ctx context.Context, targets []*core.Account, opts CreditSweepOptions) []map[string]any {
	if ctx == nil {
		ctx = context.Background()
	}
	nonNil := make([]*core.Account, 0, len(targets))
	for _, target := range targets {
		if target != nil {
			nonNil = append(nonNil, target)
		}
	}
	if len(nonNil) == 0 {
		return []map[string]any{}
	}
	concurrency := opts.Concurrency
	if concurrency <= 0 {
		concurrency = creditSweepDefaultConcurrency
	}
	results := make([]map[string]any, len(nonNil))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(concurrency)

	lo, hi := CreditsSweepGap()
	processed := 0
	for i, target := range nonNil {
		if i > 0 && opts.Paced {
			delay := lo
			if hi > lo {
				delay += time.Duration(rand.Float64() * float64(hi-lo)) //nolint:gosec // 仅对请求间隔做拟人抖动，不用于安全场景
			}
			if err := creditSweepSleep(ctx, delay); err != nil {
				break
			}
		}
		index := i
		account := target
		started := make(chan struct{})
		g.Go(func() error {
			close(started)
			results[index] = creditSweepOne(gctx, account, opts.Fetch)
			return nil
		})
		<-started
		processed++
	}
	_ = g.Wait()
	return results[:processed]
}
