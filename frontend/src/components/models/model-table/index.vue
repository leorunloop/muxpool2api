<script setup lang="ts">
import type { ChatModel } from '@/features/models/types'
import { Check, Copy, MessageSquareText } from 'lucide-vue-next'
import { computed } from 'vue'
import DataTable from '@/components/common/data-table/index.vue'
import DataTableSortTh from '@/components/common/data-table/sort-th.vue'
import {
  allHealthyAccountsDisabled,
  channelShortLabel,
  creditLabel,
  creditTone,
  formatTokenCount,
  vendorOf,
} from '@/features/models/display'

type SortKey = 'credits' | 'context'

const props = withDefaults(defineProps<{
  models: ChatModel[]
  sortKey: SortKey | null
  sortDir: 'asc' | 'desc'
  copiedId?: string | null
  healthyAccounts?: number
  hasCredits?: boolean
  hasEfforts?: boolean
  hasTemperature?: boolean
  hasContext?: boolean
}>(), {
  copiedId: null,
  healthyAccounts: 0,
  hasCredits: true,
  hasEfforts: true,
  hasTemperature: true,
  hasContext: true,
})

const emit = defineEmits<{
  sort: [key: SortKey]
  copy: [id: string]
  test: [model: ChatModel]
}>()

const COLUMN_WIDTHS = {
  model: 260,
  credits: 84,
  caps: 120,
  window: 130,
  efforts: 150,
  temperature: 72,
  ops: 104,
} as const

type ColumnKey = keyof typeof COLUMN_WIDTHS

/** 隐藏列后按剩余列基础宽度重新分配 100%，并同步缩小表格最小宽度。 */
const columnLayout = computed(() => {
  const visible = new Set<ColumnKey>(['model', 'caps', 'window', 'ops'])
  if (props.hasCredits)
    visible.add('credits')
  if (props.hasEfforts)
    visible.add('efforts')
  if (props.hasTemperature)
    visible.add('temperature')
  let total = 0
  for (const key of visible)
    total += COLUMN_WIDTHS[key]
  const percent: Record<string, string> = {}
  for (const key of visible)
    percent[key] = `${((COLUMN_WIDTHS[key] / total) * 100).toFixed(2)}%`
  return { minWidth: total, percent }
})
</script>

<template>
  <DataTable class="mx-table-root" :min-width="columnLayout.minWidth" aria-label="模型列表">
    <template #colgroup>
      <col :style="{ width: columnLayout.percent.model }">
      <col v-if="hasCredits" :style="{ width: columnLayout.percent.credits }">
      <col :style="{ width: columnLayout.percent.caps }">
      <col :style="{ width: columnLayout.percent.window }">
      <col v-if="hasEfforts" :style="{ width: columnLayout.percent.efforts }">
      <col v-if="hasTemperature" :style="{ width: columnLayout.percent.temperature }">
      <col :style="{ width: columnLayout.percent.ops }">
    </template>
    <template #head>
      <th scope="col">
        模型
      </th>
      <DataTableSortTh
        v-if="hasCredits"
        :active="sortKey === 'credits'"
        :direction="sortKey === 'credits' ? (sortDir === 'asc' ? 'asc' : 'desc') : null"
        @sort="emit('sort', 'credits')"
      >
        倍率
      </DataTableSortTh>
      <th scope="col">
        能力
      </th>
      <DataTableSortTh
        align="right"
        :disabled="!hasContext"
        :active="sortKey === 'context'"
        :direction="sortKey === 'context' ? (sortDir === 'asc' ? 'asc' : 'desc') : null"
        @sort="emit('sort', 'context')"
      >
        上下文 / 输出
      </DataTableSortTh>
      <th v-if="hasEfforts" scope="col">
        思考档位
      </th>
      <th v-if="hasTemperature" class="is-num" scope="col">
        默认采样
      </th>
      <th scope="col" aria-label="操作" />
    </template>
    <tr v-for="model in models" :key="model.id" :title="model.description">
      <td>
        <div class="mx-model-main">
          <span class="mx-model-id" role="button" tabindex="0" @click="emit('copy', model.id)" @keydown.enter.prevent="emit('copy', model.id)">{{ model.id }}</span>
          <button
            type="button"
            class="mx-copy"
            :class="{ 'is-copied': copiedId === model.id }"
            :title="copiedId === model.id ? '已复制' : '复制模型 ID'"
            :aria-label="copiedId === model.id ? '已复制模型 ID' : '复制模型 ID'"
            @click.stop="emit('copy', model.id)"
          >
            <Check v-if="copiedId === model.id" :size="12" :stroke-width="2" aria-hidden="true" />
            <Copy v-else :size="12" :stroke-width="1.8" aria-hidden="true" />
          </button>
        </div>
        <div class="mx-model-sub">
          {{ model.name }}<span class="mx-sep">·</span>{{ vendorOf(model) }}
        </div>
        <div v-if="model.channels.length > 0 || model.disabledAccounts > 0" class="mx-model-badges">
          <span
            v-for="channel in model.channels"
            :key="channel"
            class="mx-channel-badge"
            :data-channel="channel"
          >
            {{ channelShortLabel(channel) }}
          </span>
          <span
            v-if="model.disabledAccounts > 0"
            class="mx-disabled-accounts"
            :class="{ 'is-warning': allHealthyAccountsDisabled(model, healthyAccounts) }"
          >
            已禁用 {{ model.disabledAccounts }} 账号
          </span>
        </div>
      </td>
      <td v-if="hasCredits">
        <span class="mx-credit" :class="`is-${creditTone(model.credits)}`">{{ creditLabel(model.credits) }}</span>
      </td>
      <td>
        <div class="mx-caps">
          <span v-if="model.supportsReasoning" class="mx-cap is-reasoning">推理</span>
          <span v-if="model.supportsVision" class="mx-cap is-vision">视觉</span>
          <span v-if="model.supportsToolCalls" class="mx-cap">工具</span>
          <span v-if="!model.supportsReasoning && !model.supportsVision && !model.supportsToolCalls" class="mx-cap">文本</span>
        </div>
      </td>
      <td class="is-num">
        <div class="mx-window-main">
          {{ formatTokenCount(model.contextLength) }}
        </div>
        <div class="mx-window-sub">
          输出 {{ formatTokenCount(model.maxOutputTokens) }}
        </div>
      </td>
      <td v-if="hasEfforts">
        <div v-if="model.reasoningEfforts.length > 0" class="mx-efforts">
          <span v-for="effort in model.reasoningEfforts" :key="effort" class="mx-effort">{{ effort }}</span>
        </div>
        <span v-else class="mx-muted">—</span>
      </td>
      <td v-if="hasTemperature" class="is-num">
        <span v-if="model.temperature !== null" class="mx-temp">T={{ model.temperature.toFixed(1) }}</span>
        <span v-else class="mx-muted">—</span>
      </td>
      <td>
        <div class="mx-ops">
          <button type="button" class="mx-btn" @click="emit('test', model)">
            <MessageSquareText :size="12" :stroke-width="1.8" />
            测对话
          </button>
        </div>
      </td>
    </tr>
  </DataTable>
</template>

<style scoped src="../shared.css"></style>

<style scoped>
/* 表格 */
.mx-table-root {
  flex: 1;
  min-height: 0;
}

.mx-table-root thead th {
  position: sticky;
  top: 0;
  z-index: 4;
  height: 32px;
  padding: 7px 12px;
  border-bottom: 1px solid var(--border-default);
  background: var(--bg-subtle);
  color: var(--text-faint);
  font-size: 11px;
  font-weight: 500;
  text-align: left;
  white-space: nowrap;
  user-select: none;
}

.mx-table-root thead th.is-num {
  text-align: right;
}

.mx-table-root tbody td {
  padding: 6.5px 12px;
  border-bottom: 1px solid var(--border-subtle);
  background: var(--bg-surface);
  font-size: 12px;
  line-height: 18px;
  vertical-align: middle;
  transition: background 0.1s ease;
}

.mx-table-root tbody tr:hover td {
  background: var(--bg-row-hover);
}

.mx-table-root tbody tr:hover .mx-copy,
.mx-table-root tbody tr:focus-within .mx-copy {
  opacity: 1;
}

.mx-table-root tbody tr:last-child td {
  border-bottom: 0;
}

.mx-table-root td.is-num {
  text-align: right;
}

.mx-window-main {
  color: var(--text-strong);
  font-family: var(--font-mono);
  font-size: 13px;
  font-weight: 500;
}

.mx-window-sub {
  margin-top: 2px;
  color: var(--text-faint);
  font-family: var(--font-mono);
  font-size: 11px;
}

.mx-temp {
  color: var(--text-secondary);
  font-family: var(--font-mono);
  font-size: 12px;
}

.mx-muted {
  color: var(--text-faint);
  font-size: 12px;
}

.mx-ops {
  display: flex;
  justify-content: flex-end;
}
</style>
