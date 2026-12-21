<script setup lang="ts">
import { computed } from 'vue'

/**
 * 可排序表头：文字 + 双实心三角图标始终同一行，aria-sort 与激活高亮由 active/direction 驱动。
 * 点击只抛 sort 事件，排序状态由调用方持有。
 */
const props = withDefaults(defineProps<{
  active?: boolean
  direction?: 'asc' | 'desc' | null
  align?: 'left' | 'right'
  ariaLabel?: string
  disabled?: boolean
}>(), {
  active: false,
  direction: null,
  align: 'left',
  ariaLabel: undefined,
  disabled: false,
})

const emit = defineEmits<{
  sort: []
}>()

const ariaSort = computed(() => {
  if (!props.active)
    return 'none' as const
  return props.direction === 'desc'
    ? 'descending' as const
    : 'ascending' as const
})

const isAsc = computed(() => props.active && props.direction !== 'desc')
const isDesc = computed(() => props.active && props.direction === 'desc')
</script>

<template>
  <th
    scope="col"
    class="mp-table-sort"
    :class="{ 'is-num': align === 'right', 'is-active': active }"
    :aria-sort="ariaSort"
  >
    <button
      type="button"
      class="mp-table-sort-btn"
      :aria-label="ariaLabel"
      :disabled="disabled"
      @click="emit('sort')"
    >
      <slot />
      <svg
        class="mp-sort-icon"
        viewBox="0 0 10 12"
        fill="currentColor"
        aria-hidden="true"
      >
        <path
          d="M5 1.5L8.5 5H1.5Z"
          :opacity="isAsc ? 1 : active ? 0.25 : 0.42"
        />
        <path
          d="M5 10.5L1.5 7H8.5Z"
          :opacity="isDesc ? 1 : active ? 0.25 : 0.42"
        />
      </svg>
    </button>
  </th>
</template>
