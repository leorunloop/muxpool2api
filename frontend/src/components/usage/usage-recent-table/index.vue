<script setup lang="ts">
import type { UsageRow } from '@/features/usage/types'
import DataTable from '@/components/common/data-table/index.vue'
import EmptyState from '@/components/common/empty-state/index.vue'
import { formatCost, formatCredit } from '@/features/usage/normalize'
import { formatDateTime, formatNumber } from '@/lib/format'

defineProps<{
  rows: UsageRow[]
  loading: boolean
  error: string | null
}>()

const emit = defineEmits<{
  retry: []
}>()

const OUTCOME_LABEL: Record<string, string> = {
  ok: '成功',
  success: '成功',
  completed: '成功',
  error: '失败',
  fail: '失败',
  failed: '失败',
  timeout: '超时',
}

function outcomeLabel(value: string): string {
  return OUTCOME_LABEL[value] ?? (value === '' || value === '—'
    ? '未知'
    : value)
}

function outcomeClass(value: string): string {
  if (value === 'ok' || value === 'success' || value === 'completed')
    return 'is-ok'
  if (value === 'error' || value === 'fail' || value === 'failed')
    return 'is-error'
  if (value === 'timeout')
    return 'is-timeout'
  return ''
}

function timeText(value: number | null): string {
  return value === null
    ? '—'
    : formatDateTime(value)
}

function latencyText(value: number | null): string {
  return value === null
    ? '—'
    : `${formatNumber(value)} ms`
}
</script>

<template>
  <DataTable
    :loading="loading"
    :error="error"
    :empty="rows.length === 0"
    :min-width="840"
    aria-label="请求明细"
  >
    <template #loading>
      <div class="ux-skeleton" aria-busy="true">
        <div v-for="index in 8" :key="index" class="ux-skeleton-line" />
      </div>
    </template>
    <template #error="{ message }">
      <span>明细读取失败：{{ message }}</span>
      <button type="button" class="ux-btn" @click="emit('retry')">
        重试
      </button>
    </template>
    <template #empty>
      <EmptyState
        title="没有匹配的请求"
        description="调整时间窗口、渠道、模型或结果筛选后再试。"
      />
    </template>
    <template #colgroup>
      <col style="width: 148px">
      <col>
      <col style="width: 96px">
      <col style="width: 96px">
      <col style="width: 104px">
      <col style="width: 82px">
      <col style="width: 88px">
    </template>
    <template #head>
      <th scope="col">
        时间
      </th>
      <th scope="col">
        模型
      </th>
      <th scope="col">
        结果
      </th>
      <th scope="col" class="ux-num">
        耗时
      </th>
      <th scope="col" class="ux-num">
        Token
      </th>
      <th scope="col" class="ux-num">
        积分
      </th>
      <th scope="col" class="ux-num">
        费用
      </th>
    </template>
    <tr v-for="(row, index) in rows" :key="`${row.at}:${row.model}:${index}`">
      <td class="ux-cell-time">
        {{ timeText(row.at) }}
      </td>
      <td>
        <span class="ux-cell-model" :title="row.model">
          {{ row.model }}
          <span v-if="row.realm && row.realm !== '—'" class="ux-cell-realm">{{ row.realm }}</span>
        </span>
      </td>
      <td>
        <span class="ux-status" :class="outcomeClass(row.outcome)">
          <span class="ux-status-dot" aria-hidden="true" />
          {{ outcomeLabel(row.outcome) }}
        </span>
      </td>
      <td class="ux-num ux-latency">
        {{ latencyText(row.latencyMs) }}
      </td>
      <td class="ux-num">
        {{ formatNumber(row.tokens) }}
      </td>
      <td
        class="ux-num ux-credit"
        :class="{ 'is-empty': row.credit <= 0 }"
        :title="row.creditEstimated ? '上游未返回积分，按 Token 与渠道换算率估算，可能与平台实扣存在偏差' : undefined"
      >
        <span v-if="row.creditEstimated && row.credit > 0" class="ux-credit-approx" aria-hidden="true">~</span>{{ formatCredit(row.credit, { zeroDash: true }) }}
      </td>
      <td class="ux-num ux-cost" :class="{ 'is-unpriced': row.costCny === null }">
        {{ formatCost(row.costCny) }}
      </td>
    </tr>
  </DataTable>
</template>

<style scoped>
.ux-btn {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  height: 28px;
  padding: 0 10px;
  border: 1px solid var(--border-default);
  border-radius: 6px;
  background: var(--bg-surface);
  font-family: inherit;
  font-size: 12px;
  font-weight: 500;
  color: var(--text-secondary);
  white-space: nowrap;
  cursor: pointer;
}

.ux-btn:hover:not(:disabled) {
  border-color: var(--border-strong);
  background: var(--bg-row-hover);
  color: var(--text-primary);
}

.ux-btn:disabled {
  opacity: 0.55;
  cursor: default;
}

/* ---------------------------------------------------------------- 明细表 */

.ux-cell-time {
  font-family: var(--font-mono);
  font-size: 12px;
  color: var(--text-muted);
  white-space: nowrap;
}

.ux-cell-model {
  overflow: hidden;
  font-family: var(--font-mono);
  font-size: 12px;
  color: var(--text-strong);
  white-space: nowrap;
  text-overflow: ellipsis;
}

.ux-cell-realm {
  display: inline-block;
  margin-left: 6px;
  padding: 0 4px;
  border: 1px solid var(--border-subtle);
  border-radius: 4px;
  font-family: var(--font-sans, inherit);
  font-size: 10px;
  line-height: 15px;
  color: var(--text-faint);
  vertical-align: 1px;
}

.ux-num {
  font-variant-numeric: tabular-nums;
  text-align: right;
  white-space: nowrap;
}

.ux-credit {
  font-weight: 500;
  color: var(--text-strong);
}

.ux-credit.is-empty {
  font-weight: 400;
  color: var(--text-faint);
}

.ux-credit-approx {
  margin-right: 1px;
  font-weight: 400;
  color: var(--text-faint);
}

.ux-cost.is-unpriced {
  font-size: 11px;
  font-weight: 500;
  color: var(--amber);
}

.ux-latency {
  font-size: 12px;
  color: var(--text-faint);
}

.ux-status {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  padding: 1px 7px;
  border: 1px solid var(--border-default);
  border-radius: 999px;
  background: var(--bg-subtle);
  font-size: 11px;
  font-weight: 500;
  color: var(--text-secondary);
  white-space: nowrap;
}

.ux-status-dot {
  width: 5px;
  height: 5px;
  flex-shrink: 0;
  border-radius: 999px;
  background: var(--text-faint);
}

.ux-status.is-ok {
  border-color: color-mix(in srgb, var(--emerald) 30%, transparent);
  background: color-mix(in srgb, var(--emerald) 10%, transparent);
  color: var(--emerald);
}

.ux-status.is-ok .ux-status-dot {
  background: var(--emerald);
}

.ux-status.is-error {
  border-color: color-mix(in srgb, var(--red) 30%, transparent);
  background: color-mix(in srgb, var(--red) 10%, transparent);
  color: var(--red);
}

.ux-status.is-error .ux-status-dot {
  background: var(--red);
}

.ux-status.is-timeout {
  border-color: color-mix(in srgb, var(--amber) 32%, transparent);
  background: color-mix(in srgb, var(--amber) 10%, transparent);
  color: var(--amber);
}

.ux-status.is-timeout .ux-status-dot {
  background: var(--amber);
}

/* ---------------------------------------------------------------- 状态块 */
.ux-state {
  display: flex;
  flex: 1;
  min-height: 0;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 8px;
  padding: 24px;
  font-size: 12px;
  color: var(--text-muted);
  text-align: center;
}

.ux-state.is-error {
  color: var(--red);
}

.ux-skeleton {
  display: flex;
  flex: 1;
  min-height: 0;
  flex-direction: column;
  gap: 8px;
  padding: 12px 16px;
  overflow: hidden;
}

.ux-skeleton-line {
  height: 24px;
  border-radius: 4px;
  background: var(--bg-sunken);
}

.ux-num.is-bad {
  font-weight: 600;
  color: var(--amber);
}

.ux-btn.is-primary {
  border-color: var(--accent-ink);
  background: var(--accent-ink);
  color: var(--accent-ink-fg);
}

.ux-btn.is-primary:hover:not(:disabled) {
  opacity: 0.9;
}

.ux-num.is-remain {
  font-weight: 600;
  color: var(--text-strong);
}
</style>
