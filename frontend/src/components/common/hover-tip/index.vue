<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'

/**
 * HoverTip：轻量悬浮提示。
 *
 * 用于表格单元格里的补充信息（例如一行失败请求的完整错误文案）。它不参与
 * 布局、不占位、不换行插入 DOM 流：气泡 teleport 到 body 并用 fixed 定位，
 * 因此不会被 `.mp-table-scroll` 的 overflow 裁掉，也不会把行高撑开。
 */
const props = withDefaults(
  defineProps<{ text?: string | null, maxWidth?: number }>(),
  { text: '', maxWidth: 360 },
)

const trigger = ref<HTMLElement | null>(null)
const bubble = ref<HTMLElement | null>(null)
const visible = ref(false)
const placed = ref(false)
const coords = ref({ top: 0, left: 0 })

const bubbleStyle = computed(() => ({
  top: `${coords.value.top}px`,
  left: `${coords.value.left}px`,
  maxWidth: `${props.maxWidth}px`,
  visibility: placed.value ? ('visible' as const) : ('hidden' as const),
}))

async function place(): Promise<void> {
  const el = trigger.value
  if (!el)
    return
  const rect = el.getBoundingClientRect()
  await nextTick()
  if (!visible.value)
    return
  const width = bubble.value?.offsetWidth ?? 0
  const height = bubble.value?.offsetHeight ?? 0
  const margin = 8
  const gap = 7
  const above = rect.top - height - gap >= margin
  const top = above
    ? rect.top - height - gap
    : rect.bottom + gap
  let left = rect.left + rect.width / 2 - width / 2
  left = Math.min(Math.max(margin, left), Math.max(margin, window.innerWidth - width - margin))
  coords.value = { top, left }
  placed.value = true
}

function open(): void {
  if (!props.text)
    return
  placed.value = false
  visible.value = true
  void place()
}

function close(): void {
  visible.value = false
  placed.value = false
}

function onViewportChange(): void {
  if (visible.value)
    close()
}

watch(visible, (value) => {
  if (typeof window === 'undefined')
    return
  if (value) {
    window.addEventListener('scroll', onViewportChange, true)
    window.addEventListener('resize', onViewportChange)
  }
  else {
    window.removeEventListener('scroll', onViewportChange, true)
    window.removeEventListener('resize', onViewportChange)
  }
})

onBeforeUnmount(() => {
  if (typeof window === 'undefined')
    return
  window.removeEventListener('scroll', onViewportChange, true)
  window.removeEventListener('resize', onViewportChange)
})
</script>

<template>
  <span
    ref="trigger"
    class="inline-flex"
    @mouseenter="open"
    @mouseleave="close"
    @focusin="open"
    @focusout="close"
    @keydown.esc="close"
  >
    <slot />
  </span>
  <Teleport to="body">
    <div v-if="visible" ref="bubble" class="hover-tip" role="tooltip" :style="bubbleStyle">
      {{ text }}
    </div>
  </Teleport>
</template>

<style scoped>
.hover-tip {
  position: fixed;
  z-index: 90;
  padding: 6px 9px;
  border: 1px solid var(--border-default);
  border-radius: 6px;
  background: var(--bg-surface);
  box-shadow: var(--shadow-popover);
  color: var(--text-primary);
  font-size: 12px;
  line-height: 1.5;
  white-space: pre-wrap;
  word-break: break-word;
  pointer-events: none;
}
</style>
