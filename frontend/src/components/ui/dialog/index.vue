<script setup lang="ts">
import { X } from 'lucide-vue-next'
import {
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogOverlay,
  DialogPortal,
  DialogRoot,
  DialogTitle,
} from 'reka-ui'
import { computed } from 'vue'

/**
 * 通用对话框基座：焦点陷阱、背景滚动锁定、Esc 与遮罩点击关闭全部交给 reka-ui，
 * 业务层只传标题/描述与内容插槽，不再手写 Teleport + 遮罩 + 手动 focus()。
 */
const props = withDefaults(defineProps<{
  open: boolean
  title: string
  description?: string
  /** 关闭时是否允许 Esc / 点击遮罩（提交中通常要锁住）。 */
  dismissible?: boolean
  /** 面板宽度：sm 适合确认框，md 适合表单，lg 适合抽屉式详情 */
  size?: 'sm' | 'md' | 'lg'
  widthClass?: string
  flush?: boolean
}>(), {
  description: '',
  dismissible: true,
  size: 'sm',
  widthClass: '',
  flush: false,
})

const emit = defineEmits<{
  'update:open': [value: boolean]
}>()

const sizeClass = computed(() => {
  if (props.widthClass !== '')
    return props.widthClass
  return {
    sm: 'max-w-[400px]',
    md: 'max-w-lg',
    lg: 'max-w-3xl',
  }[props.size]
})

function onEscape(event: KeyboardEvent): void {
  if (!props.dismissible) {
    event.preventDefault()
  }
}

function onPointerOutside(event: Event): void {
  if (!props.dismissible) {
    event.preventDefault()
  }
}
</script>

<template>
  <DialogRoot
    :open="open"
    @update:open="(next: boolean) => emit('update:open', next)"
  >
    <DialogPortal>
      <DialogOverlay
        class="fixed inset-0 z-50 bg-black/45 duration-150 data-[state=open]:animate-in data-[state=closed]:animate-out data-[state=closed]:fade-out-0 data-[state=open]:fade-in-0"
        @click="onPointerOutside"
      />
      <DialogContent
        class="fixed left-1/2 top-1/2 z-50 w-[calc(100%-2rem)] -translate-x-1/2 -translate-y-1/2 rounded-[10px] border border-[var(--border-default)] bg-[var(--bg-surface)] shadow-[var(--shadow-dialog)] duration-150 data-[state=open]:animate-in data-[state=closed]:animate-out data-[state=closed]:fade-out-0 data-[state=open]:fade-in-0 data-[state=closed]:zoom-out-95 data-[state=open]:zoom-in-95 focus:outline-none"
        :class="[
          sizeClass,
          flush ? 'flex max-h-[85vh] flex-col overflow-hidden p-0' : 'max-h-[calc(100%-4rem)] overflow-y-auto p-5',
        ]"
        @escape-key-down="onEscape"
        @pointer-down-outside="onPointerOutside"
        @interact-outside="onPointerOutside"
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
          <div class="flex items-start justify-between gap-3">
            <div class="flex items-center gap-2">
              <slot name="icon" />
              <DialogTitle class="text-[15px] font-semibold tracking-[-0.015em] text-[var(--text-strong)]">
                {{ title }}
              </DialogTitle>
            </div>
            <DialogClose
              v-if="dismissible"
              type="button"
              class="-mr-1 -mt-1 inline-grid h-7 w-7 shrink-0 place-items-center rounded-[6px] text-[var(--text-faint)] transition-colors hover:bg-[var(--bg-subtle)] hover:text-[var(--text-primary)]"
              aria-label="关闭"
            >
              <X :size="15" aria-hidden="true" />
            </DialogClose>
          </div>
          <DialogDescription v-if="description" class="mt-1.5 text-[13px] leading-relaxed text-[var(--text-secondary)]">
            {{ description }}
          </DialogDescription>
          <DialogDescription v-else class="sr-only">
            {{ title }}
          </DialogDescription>
          <slot />
        </template>
      </DialogContent>
    </DialogPortal>
  </DialogRoot>
</template>
