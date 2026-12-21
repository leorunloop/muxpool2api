<script setup lang="ts">
import { DialogContent, DialogDescription, DialogOverlay, DialogPortal, DialogRoot, DialogTitle } from 'reka-ui'
import { computed, onBeforeUnmount, ref, watch } from 'vue'

/**
 * 右侧抽屉基座：焦点陷阱 / 滚动锁 / Esc 交给 reka-ui，
 * 面板滑入滑出与遮罩淡入淡出均由纯 CSS transition 驱动，reduced-motion 时由样式表关闭过渡。
 *
 * 关闭流程：父级 open=false → 面板与遮罩立刻播放 240ms 退场过渡，
 * 播完后再置 rootOpen=false 真正卸载，避免 reka 瞬间销毁节点看不到滑出。
 */
const props = withDefaults(defineProps<{
  open: boolean
  title: string
  description?: string
  dismissible?: boolean
  widthClass?: string
  flush?: boolean
}>(), {
  description: '',
  dismissible: true,
  widthClass: 'max-w-[560px]',
  flush: false,
})

const emit = defineEmits<{
  'update:open': [value: boolean]
}>()

const rootOpen = ref(false)
const shown = ref(false)
let closeTimer: ReturnType<typeof setTimeout> | null = null
let enterFrame: number | null = null
const PANEL_EXIT_MS = 240

function cancelTimers(): void {
  if (closeTimer !== null) {
    clearTimeout(closeTimer)
    closeTimer = null
  }
  if (enterFrame !== null && typeof cancelAnimationFrame === 'function') {
    cancelAnimationFrame(enterFrame)
    enterFrame = null
  }
}

watch(() => props.open, (open) => {
  cancelTimers()
  if (open) {
    rootOpen.value = true
    if (typeof requestAnimationFrame === 'function') {
      shown.value = false
      enterFrame = requestAnimationFrame(() => {
        enterFrame = requestAnimationFrame(() => {
          shown.value = true
          enterFrame = null
        })
      })
    }
    else {
      shown.value = true
    }
    return
  }
  shown.value = false
  closeTimer = setTimeout(() => {
    rootOpen.value = false
    closeTimer = null
  }, PANEL_EXIT_MS)
}, { immediate: true })

onBeforeUnmount(cancelTimers)

const panelClass = computed(() => (shown.value
  ? 'translate-x-0'
  : 'translate-x-full'))

const overlayClass = computed(() => (shown.value
  ? 'opacity-100'
  : 'pointer-events-none opacity-0'))

function onChange(next: boolean): void {
  if (!next) {
    emit('update:open', false)
  }
}
</script>

<template>
  <DialogRoot :open="rootOpen" @update:open="onChange">
    <DialogPortal>
      <DialogOverlay
        :class="overlayClass"
        class="fixed inset-0 z-40 bg-black/35 transition-opacity duration-[220ms] ease-out"
      />
      <DialogContent
        :class="widthClass"
        class="fixed inset-y-0 right-0 z-50 flex h-full w-full flex-col outline-none"
        @escape-key-down="(event: KeyboardEvent) => { if (!dismissible) event.preventDefault() }"
        @pointer-down-outside="(event: Event) => { if (!dismissible) event.preventDefault() }"
      >
        <div
          v-if="rootOpen"
          :class="[
            panelClass,
            flush
              ? 'overflow-hidden bg-[var(--bg-canvas)]'
              : 'overflow-y-auto bg-card p-5',
          ]"
          class="flex h-full flex-col border-l border-[var(--border-default)] shadow-2xl transition-transform duration-[240ms] ease-out will-change-transform"
        >
          <template v-if="flush">
            <DialogTitle class="sr-only">
              {{ title }}
            </DialogTitle>
            <DialogDescription class="sr-only">
              {{ description || title }}
            </DialogDescription>
            <slot />
          </template>
          <template v-else>
            <div class="flex items-start gap-2">
              <div class="min-w-0 flex-1">
                <DialogTitle class="text-sm font-semibold">
                  {{ title }}
                </DialogTitle>
                <DialogDescription class="mt-1 text-xs text-muted-foreground">
                  {{ description }}
                </DialogDescription>
              </div>
              <slot name="header-extra" />
            </div>
            <DialogDescription v-if="!description" class="sr-only">
              {{ title }}
            </DialogDescription>
            <slot />
          </template>
        </div>
      </DialogContent>
    </DialogPortal>
  </DialogRoot>
</template>
