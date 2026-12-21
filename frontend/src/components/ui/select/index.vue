<script setup lang="ts">
import type { HTMLAttributes } from 'vue'
import type { SelectOption } from './types'
import { Check, ChevronDown } from 'lucide-vue-next'
import {
  SelectContent,
  SelectItem,
  SelectItemIndicator,
  SelectItemText,
  SelectPortal,
  SelectRoot,
  SelectTrigger,
  SelectValue,
  SelectViewport,
} from 'reka-ui'
import { computed, ref } from 'vue'
import { cn } from '@/lib/cn'

const props = withDefaults(defineProps<{
  modelValue: string | number
  options: readonly SelectOption[]
  placeholder?: string
  disabled?: boolean
  ariaLabel?: string
  id?: string
  size?: 'default' | 'sm'
  align?: 'start' | 'center' | 'end'
  side?: 'bottom' | 'top'
  triggerClass?: HTMLAttributes['class']
  contentClass?: HTMLAttributes['class']
}>(), {
  placeholder: '',
  disabled: false,
  size: 'default',
  align: 'start',
  side: 'bottom',
})

const emit = defineEmits<{
  'update:modelValue': [value: string | number]
  'blur': [event: FocusEvent]
}>()

const EMPTY_SENTINEL = '__mp_select_empty__'

const TRIGGER_CLASS = 'group inline-flex items-center justify-between gap-2 rounded-[6px] border border-[var(--border-default)] bg-[var(--bg-surface)] text-[12px] text-[var(--text-primary)] outline-none transition-colors hover:border-[var(--border-strong)] hover:bg-[var(--bg-hover)] focus-visible:border-[var(--accent-ink)] focus-visible:ring-2 focus-visible:ring-[color-mix(in_srgb,var(--accent-ink)_18%,transparent)] disabled:cursor-not-allowed disabled:opacity-60'
const CONTENT_CLASS = 'z-[var(--z-popover)] min-w-[var(--reka-select-trigger-width)] max-h-[260px] overflow-hidden rounded-[8px] border border-[var(--border-default)] bg-[var(--bg-surface)] p-1 shadow-[var(--shadow-popover)]'
const ITEM_CLASS = 'relative flex h-[28px] w-full cursor-pointer select-none items-center justify-between gap-2 rounded-[4px] px-2 text-left text-[12px] text-[var(--text-secondary)] outline-none transition-colors data-[highlighted]:bg-[var(--bg-hover)] data-[highlighted]:text-[var(--text-primary)] data-[state=checked]:font-medium data-[state=checked]:text-[var(--text-strong)] data-[disabled]:pointer-events-none data-[disabled]:opacity-50'

function encodeValue(value: string | number): string {
  return value === ''
    ? EMPTY_SENTINEL
    : String(value)
}

const encodedModel = computed(() => props.modelValue === undefined
  ? undefined
  : encodeValue(props.modelValue))

function decodeValue(raw: string): string | number {
  const matched = props.options.find(option => encodeValue(option.value) === raw)
  if (matched !== undefined)
    return matched.value
  if (raw === EMPTY_SENTINEL)
    return ''
  return raw
}

const triggerRef = ref<{ $el?: HTMLElement } | HTMLElement | null>(null)
// 只有在“鼠标点开再选中”的情况下才主动移除焦点：键盘操作（Tab/回车）必须保留焦点框，
// 否则键盘用户会丢失当前所在控件。见下方 onModelUpdate。
let openedByPointer = false

function triggerElement(): HTMLElement | null {
  const raw = triggerRef.value as { $el?: HTMLElement } | HTMLElement | null
  if (!raw)
    return null
  return (raw as { $el?: HTMLElement }).$el ?? (raw as HTMLElement)
}

function onTriggerPointerDown(): void {
  openedByPointer = true
}

function onTriggerKeydown(): void {
  openedByPointer = false
}

function onModelUpdate(raw: string): void {
  emit('update:modelValue', decodeValue(raw))
  // 鼠标选中后仍会残留 focus-visible 焦点环（reka-ui 关闭时把焦点送回 trigger），
  // 鼠标离开也不会消失。这里在选择完成后主动 blur，让高亮随选择结束立即消失。
  if (!openedByPointer)
    return
  openedByPointer = false
  if (typeof window === 'undefined')
    return
  window.requestAnimationFrame(() => triggerElement()?.blur())
}

function isSelected(option: SelectOption): boolean {
  return encodeValue(option.value) === encodedModel.value
}
</script>

<template>
  <SelectRoot :model-value="encodedModel" @update:model-value="onModelUpdate">
    <SelectTrigger
      :id="props.id"
      ref="triggerRef"
      type="button"
      :aria-label="props.ariaLabel"
      :disabled="props.disabled"
      :class="cn(TRIGGER_CLASS, props.size === 'sm' ? 'h-[24px] px-2' : 'h-[28px] px-2.5', props.triggerClass)"
      @pointerdown="onTriggerPointerDown"
      @keydown="onTriggerKeydown"
      @blur="emit('blur', $event)"
    >
      <SelectValue
        class="truncate text-left data-[placeholder]:text-[var(--text-faint)]"
        :placeholder="props.placeholder"
      />
      <ChevronDown
        :size="12"
        :stroke-width="1.8"
        class="shrink-0 text-[var(--text-faint)] transition-transform duration-150 group-data-[state=open]:rotate-180"
        aria-hidden="true"
      />
    </SelectTrigger>

    <SelectPortal>
      <SelectContent
        position="popper"
        :side="props.side"
        :align="props.align"
        :side-offset="4"
        :avoid-collisions="true"
        :class="cn(CONTENT_CLASS, props.contentClass)"
      >
        <SelectViewport class="mp-scroll max-h-[250px] overflow-y-auto">
          <SelectItem
            v-for="(option, index) in props.options"
            :key="`${typeof option.value}:${option.value}:${index}`"
            :value="encodeValue(option.value)"
            :disabled="option.disabled"
            :class="ITEM_CLASS"
          >
            <SelectItemText class="min-w-0 flex-1 truncate">
              <slot name="option" :option="option" :selected="isSelected(option)">
                <span class="truncate">{{ option.label }}</span>
              </slot>
            </SelectItemText>
            <SelectItemIndicator class="inline-flex shrink-0 items-center">
              <Check :size="13" :stroke-width="2" class="text-[var(--text-primary)]" aria-hidden="true" />
            </SelectItemIndicator>
          </SelectItem>
        </SelectViewport>
      </SelectContent>
    </SelectPortal>
  </SelectRoot>
</template>
