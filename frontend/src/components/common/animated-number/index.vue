<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'

/**
 * 轻量数字平滑过渡组件：
 * - 首次渲染直接显示目标值（不做浮夸的 0->N 进场滚动，也保证单测首帧稳定）；
 * - 数值变更时使用 rAF + easeOutQuart 从当前显示值无缝衔接至新值；
 * - 自动遵循 prefers-reduced-motion，并在卸载时清理动画帧。
 */
const props = withDefaults(defineProps<{
  value: number
  formatter: (value: number) => string
  duration?: number
}>(), {
  duration: 420,
})

const displayValue = ref<number>(props.value)
let rafId: number | null = null

function prefersReducedMotion(): boolean {
  return typeof window !== 'undefined'
    && typeof window.matchMedia === 'function'
    && window.matchMedia('(prefers-reduced-motion: reduce)').matches
}

function stopAnimation(): void {
  if (rafId !== null && typeof cancelAnimationFrame === 'function') {
    cancelAnimationFrame(rafId)
  }
  rafId = null
}

watch(() => props.value, (next) => {
  stopAnimation()

  const from = displayValue.value
  if (
    !Number.isFinite(from)
    || !Number.isFinite(next)
    || from === next
    || props.duration <= 0
    || prefersReducedMotion()
    || typeof requestAnimationFrame !== 'function'
  ) {
    displayValue.value = next
    return
  }

  const start = performance.now()
  const delta = next - from

  const step = (now: number): void => {
    const progress = Math.min(1, (now - start) / props.duration)
    // easeOutQuart：起步干脆、收尾细腻停稳
    const eased = 1 - (1 - progress) ** 4
    displayValue.value = from + delta * eased
    if (progress < 1) {
      rafId = requestAnimationFrame(step)
    }
    else {
      displayValue.value = next
      rafId = null
    }
  }

  rafId = requestAnimationFrame(step)
})

onBeforeUnmount(stopAnimation)

const formatted = computed(() => props.formatter(displayValue.value))
</script>

<template>
  <span class="tabular-nums">{{ formatted }}</span>
</template>
