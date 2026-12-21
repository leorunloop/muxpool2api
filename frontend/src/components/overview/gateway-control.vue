<script setup lang="ts">
import type { RealmView } from '@/features/overview/model'
import { onClickOutside, useEventListener } from '@vueuse/core'
import { Check, ChevronDown } from 'lucide-vue-next'
import { computed, ref } from 'vue'

const props = defineProps<{
  views: RealmView[]
  current: string
  keyCount?: number
}>()

const emit = defineEmits<{
  select: [id: string]
}>()

const root = ref<HTMLElement | null>(null)
const open = ref(false)

onClickOutside(root, () => {
  open.value = false
})

useEventListener(document, 'keydown', (event: KeyboardEvent) => {
  if (event.key === 'Escape') {
    open.value = false
  }
})

const currentView = computed(() => props.views.find(view => view.id === props.current))
const selectedLabel = computed(() => {
  const view = currentView.value
  if (!view)
    return props.current
  return view.kind === 'auto'
    ? view.short
    : view.label
})

function optionLabel(view: RealmView): string {
  return view.kind === 'auto'
    ? view.short
    : view.label
}

function choose(id: string): void {
  open.value = false
  emit('select', id)
}
</script>

<template>
  <div ref="root" class="relative flex shrink-0 items-center gap-2.5">
    <span class="text-[12px] text-[var(--text-muted)]">{{ keyCount ?? 0 }} 个 Key 生效</span>
    <span class="h-3 w-px bg-[var(--border-default)]" />
    <span class="text-[12px] text-[var(--text-faint)]">默认出口</span>
    <button
      type="button"
      class="mp-btn gap-1.5 px-2.5 text-[12px]"
      :aria-expanded="open"
      aria-haspopup="menu"
      @click="open = !open"
    >
      <span class="text-[var(--text-primary)]">{{ selectedLabel }}</span>
      <ChevronDown :size="12" :stroke-width="1.8" class="text-[var(--text-faint)] transition-transform" :class="open ? 'rotate-180' : ''" />
    </button>

    <div
      v-if="open"
      class="absolute right-0 top-[32px] z-[var(--z-dropdown)] w-[148px] rounded-[8px] border border-[var(--border-default)] bg-[var(--bg-surface)] p-1 shadow-[var(--shadow-popover)]"
      role="menu"
    >
      <button
        v-for="view in views"
        :key="view.id"
        type="button"
        role="menuitem"
        class="flex h-[28px] w-full items-center justify-between gap-2 rounded-[4px] px-2 text-left text-[12px] transition-colors hover:bg-[var(--bg-hover)]"
        :class="view.id === current ? 'font-medium text-[var(--text-strong)]' : 'text-[var(--text-secondary)]'"
        :title="view.label"
        @click="choose(view.id)"
      >
        <span class="truncate">{{ optionLabel(view) }}</span>
        <Check v-if="view.id === current" :size="13" :stroke-width="2" class="shrink-0 text-[var(--text-primary)]" />
      </button>
    </div>
  </div>
</template>
