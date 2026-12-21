package server

import (
	"testing"
	"time"

	"muxpool2api/backend/internal/core"
)

func TestAutoRouterModelLevelVisionFilter(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	r := newAutoRouter(AutoPoolConfig{MaxFailovers: 8})

	// CodeArts 目录同时有纯文本模型 glm-5.2 和视觉模型 qwen3-vl，但 VisionModels 只含 qwen3-vl。
	codearts := autoTestCand("codearts", "ca-1")
	codearts.Models = []string{"glm-5.2", "qwen3-vl"}
	codearts.VisionModels = []string{"qwen3-vl"}

	// WorkBuddy 未提供 VisionModels（nil），退回通道级 SupportsVision=true。
	wb := autoTestCand("cn", "wb-1")
	wb.Models = []string{"glm-5.2", "qwen3-vl"}

	// 带图指定 glm-5.2：应排除明确不支持视觉的 codearts，只留 wb。
	got := r.Select(now, AutoRouteRequest{Model: "glm-5.2", NeedsVision: true}, []core.AutoCandidate{codearts, wb})
	autoTestSameOrder(t, got, "wb-1")

	// 带图指定 qwen3-vl：两者都支持视觉，均放行。
	got = r.Select(now, AutoRouteRequest{Model: "QWEN3-VL", NeedsVision: true}, []core.AutoCandidate{codearts, wb})
	autoTestSameOrder(t, got, "wb-1", "ca-1")

	// 不带图指定 glm-5.2：两者均放行。
	got = r.Select(now, AutoRouteRequest{Model: "glm-5.2", NeedsVision: false}, []core.AutoCandidate{codearts, wb})
	autoTestSameOrder(t, got, "wb-1", "ca-1")
}
