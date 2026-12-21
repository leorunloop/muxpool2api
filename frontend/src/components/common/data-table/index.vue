<script setup lang="ts">
import { computed } from 'vue'

/**
 * 轻量组合式表格：只封装滚动容器、语义 table 与统一占位态，
 * 列结构/行内容/空态细节全部由调用方通过插槽提供，不做配置型大表格。
 */
const props = withDefaults(defineProps<{
  /** 表格最小宽度（px）：列多时横向滚动而不是挤压列宽 */
  minWidth?: number
  loading?: boolean
  error?: string | null
  empty?: boolean
  emptyText?: string
  density?: 'default' | 'compact'
  ariaLabel?: string
  /** 占位态是否铺满容器高度（默认 true） */
  fill?: boolean
}>(), {
  minWidth: 0,
  loading: false,
  error: null,
  empty: false,
  emptyText: '暂无数据',
  density: 'default',
  ariaLabel: undefined,
  fill: true,
})

const state = computed<'loading' | 'error' | 'empty' | null>(() => {
  if (props.loading)
    return 'loading'
  if (props.error)
    return 'error'
  if (props.empty)
    return 'empty'
  return null
})

const tableStyle = computed(() => (props.minWidth > 0
  ? { minWidth: `${props.minWidth}px` }
  : undefined))
</script>

<template>
  <div
    class="mp-table-scroll"
    :class="{ 'is-state': state !== null }"
    :aria-label="ariaLabel"
  >
    <table
      v-if="state === null"
      class="mp-table"
      :class="{ 'is-compact': density === 'compact' }"
      :style="tableStyle"
    >
      <colgroup v-if="$slots.colgroup">
        <slot name="colgroup" />
      </colgroup>
      <thead>
        <tr>
          <slot name="head" />
        </tr>
      </thead>
      <tbody>
        <slot />
      </tbody>
      <tfoot v-if="$slots.footer">
        <tr>
          <td colspan="99">
            <slot name="footer" />
          </td>
        </tr>
      </tfoot>
    </table>

    <div
      v-else
      class="mp-table-state"
      :class="[`is-${state}`, { 'is-fill': fill }]"
    >
      <slot
        v-if="state === 'loading'"
        name="loading"
      >
        <span>加载中…</span>
      </slot>
      <slot
        v-else-if="state === 'error'"
        name="error"
        :message="props.error"
      >
        <span>{{ props.error }}</span>
      </slot>
      <slot
        v-else
        name="empty"
      >
        <span>{{ emptyText }}</span>
      </slot>
    </div>
  </div>
</template>
