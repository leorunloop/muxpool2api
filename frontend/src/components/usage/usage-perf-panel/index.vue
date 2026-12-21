<script setup lang="ts">
import type { UsagePerf, UsageRemainingRow, UsageStatBlock } from '@/features/usage/types'
import { computed } from 'vue'
import DataTable from '@/components/common/data-table/index.vue'
import EmptyState from '@/components/common/empty-state/index.vue'
import { remainingPercent } from '@/features/usage/normalize'
import { formatDateTime, formatNumber } from '@/lib/format'

const props = defineProps<{
  perf: UsagePerf | null
  remaining: UsageRemainingRow[]
  loading: boolean
  remainingLoading: boolean
  error: string | null
  remainingError: string | null
}>()

const emit = defineEmits<{
  retry: []
  retryRemaining: []
}>()

const REALM_LABELS: Record<string, string> = {
  intl: '国际',
  cn: '国内',
  codearts: 'CodeArts',
  quwork: 'QuWork',
  doubaowork: '豆包工作',
  trae: 'Trae',
}

const modelRows = computed(() => props.perf?.byModel ?? [])

function ms(block: UsageStatBlock | null, key: 'p50' | 'p90' | 'p99' | 'avg' = 'p50'): string {
  if (block === null)
    return '—'
  const value = block[key]
  if (!Number.isFinite(value) || value === 0)
    return '—'
  return value >= 1000
    ? `${(value / 1000).toFixed(2)} s`
    : `${Math.round(value)} ms`
}

function rate(block: UsageStatBlock | null): string {
  if (block === null)
    return '—'
  return `${block.avg.toFixed(1)}%`
}

function speed(block: UsageStatBlock | null): string {
  if (block === null)
    return '—'
  return block.avg.toFixed(1)
}

function successRate(value: number | null): string {
  if (value === null)
    return '—'
  return `${value.toFixed(1)}%`
}

function pct(value: number | null): string {
  if (value === null)
    return '—'
  return `${value.toFixed(1)}%`
}

function remainingTone(row: UsageRemainingRow): 'is-ok' | 'is-warn' | 'is-danger' | 'is-unknown' {
  const percent = remainingPercent(row)
  if (percent === null)
    return 'is-unknown'
  if (percent <= 5)
    return 'is-danger'
  if (percent <= 30)
    return 'is-warn'
  return 'is-ok'
}

function remainingWidth(row: UsageRemainingRow): string {
  const percent = remainingPercent(row)
  return `${percent === null
    ? 0
    : Math.max(0, Math.round(percent))}%`
}

function realLabel(value: string): string {
  return REALM_LABELS[value] ?? value
}
</script>

<template>
  <div class="ux-perf">
    <section class="ux-perf-stats" aria-label="性能概览">
      <article class="ux-perf-stat">
        <p class="ux-perf-stat-label">
          采样调用
        </p>
        <p class="ux-perf-stat-value">
          {{ formatNumber(perf?.sampled ?? 0) }}
        </p>
        <p class="ux-perf-stat-sub">
          成功 {{ formatNumber(perf?.success ?? 0) }} · 失败 {{ formatNumber(perf?.errors ?? 0) }}
          <template v-if="(perf?.clientAborted ?? 0) > 0">
            · 客户端中断 {{ formatNumber(perf?.clientAborted ?? 0) }}
          </template>
        </p>
      </article>
      <article class="ux-perf-stat">
        <p class="ux-perf-stat-label">
          成功率
        </p>
        <p class="ux-perf-stat-value">
          {{ successRate(perf?.successRatePct ?? null) }}
        </p>
        <p class="ux-perf-stat-sub">
          采样窗口 {{ perf?.sampleFrom ? formatDateTime(perf.sampleFrom * 1000) : '—' }}
        </p>
      </article>
      <article class="ux-perf-stat">
        <p class="ux-perf-stat-label">
          首字延迟 TTFT
        </p>
        <p class="ux-perf-stat-value">
          {{ ms(perf?.ttft ?? null) }}
        </p>
        <p class="ux-perf-stat-sub">
          P90 {{ ms(perf?.ttft ?? null, 'p90') }} · P99 {{ ms(perf?.ttft ?? null, 'p99') }}
        </p>
      </article>
      <article class="ux-perf-stat">
        <p class="ux-perf-stat-label">
          总耗时
        </p>
        <p class="ux-perf-stat-value">
          {{ ms(perf?.wall ?? null) }}
        </p>
        <p class="ux-perf-stat-sub">
          P90 {{ ms(perf?.wall ?? null, 'p90') }} · P99 {{ ms(perf?.wall ?? null, 'p99') }}
        </p>
      </article>
      <article class="ux-perf-stat">
        <p class="ux-perf-stat-label">
          生成速度
        </p>
        <p class="ux-perf-stat-value">
          {{ speed(perf?.tokensPerSec ?? null) }}
        </p>
        <p class="ux-perf-stat-sub">
          tok/s · 平均值
        </p>
      </article>
      <article class="ux-perf-stat">
        <p class="ux-perf-stat-label">
          缓存命中
        </p>
        <p class="ux-perf-stat-value">
          {{ rate(perf?.cacheHitPct ?? null) }}
        </p>
        <p class="ux-perf-stat-sub">
          {{ perf?.sampleCapped ? '采样窗口已截断' : '全量采样' }}
        </p>
      </article>
    </section>

    <section class="ux-perf-card" aria-label="按模型性能">
      <header class="ux-panel-head">
        <span class="ux-panel-title">按模型性能</span>
        <span class="ux-panel-hint">{{ modelRows.length }} 个模型</span>
      </header>
      <DataTable
        :loading="loading && modelRows.length === 0"
        :error="error"
        :empty="modelRows.length === 0"
        :min-width="640"
        aria-label="模型性能"
      >
        <template #loading>
          <div class="ux-skeleton" aria-busy="true">
            <div v-for="index in 4" :key="index" class="ux-skeleton-line" />
          </div>
        </template>
        <template #error="{ message }">
          <span>性能数据读取失败：{{ message }}</span>
          <button type="button" class="ux-btn" @click="emit('retry')">
            重试
          </button>
        </template>
        <template #empty>
          <EmptyState
            title="窗口内还没有可统计的调用"
            description="切换时间范围或渠道，或先发几次真实请求。"
          />
        </template>
        <template #colgroup>
          <col>
          <col style="width: 74px">
          <col style="width: 82px">
          <col style="width: 90px">
          <col style="width: 90px">
          <col style="width: 96px">
          <col style="width: 88px">
          <col style="width: 74px">
        </template>
        <template #head>
          <th scope="col">
            模型
          </th>
          <th scope="col" class="ux-num">
            请求
          </th>
          <th scope="col" class="ux-num">
            成功率
          </th>
          <th scope="col" class="ux-num">
            TTFT P50
          </th>
          <th scope="col" class="ux-num">
            TTFT P90
          </th>
          <th scope="col" class="ux-num">
            总耗时 P50
          </th>
          <th scope="col" class="ux-num">
            速度
          </th>
          <th scope="col" class="ux-num">
            缓存
          </th>
        </template>
        <tr v-for="row in modelRows" :key="row.model">
          <td>
            <span class="ux-cell-model" :title="row.model">{{ row.model }}</span>
          </td>
          <td class="ux-num">
            {{ formatNumber(row.requests) }}
          </td>
          <td class="ux-num" :class="{ 'is-bad': row.successRatePct !== null && row.successRatePct < 95 }">
            {{ successRate(row.successRatePct) }}
          </td>
          <td class="ux-num">
            {{ ms(row.ttft) }}
          </td>
          <td class="ux-num">
            {{ ms(row.ttft, 'p90') }}
          </td>
          <td class="ux-num">
            {{ ms(row.wall) }}
          </td>
          <td class="ux-num">
            {{ speed(row.tokensPerSec) }}
          </td>
          <td class="ux-num">
            {{ rate(row.cacheHitPct) }}
          </td>
        </tr>
      </DataTable>
    </section>

    <section class="ux-perf-card" aria-label="剩余额度预估">
      <header class="ux-panel-head">
        <span class="ux-panel-title">剩余额度预估</span>
        <span class="ux-panel-hint">
          {{ remaining.length }} 个账号×模型 · 按撞线历史估算
        </span>
      </header>
      <DataTable
        :loading="remainingLoading && remaining.length === 0"
        :error="remainingError"
        :empty="remaining.length === 0"
        :min-width="720"
        aria-label="剩余额度预估"
      >
        <template #loading>
          <div class="ux-skeleton" aria-busy="true">
            <div v-for="index in 4" :key="index" class="ux-skeleton-line" />
          </div>
        </template>
        <template #error="{ message }">
          <span>剩余额度读取失败：{{ message }}</span>
          <button type="button" class="ux-btn" @click="emit('retryRemaining')">
            重试
          </button>
        </template>
        <template #empty>
          <EmptyState
            title="还没有可估算的额度"
            description="需要先有撞线（额度用满）记录，预算才有依据。"
          />
        </template>
        <template #colgroup>
          <col style="width: 170px">
          <col>
          <col style="width: 70px">
          <col style="width: 76px">
          <col style="width: 70px">
          <col style="width: 120px">
          <col style="width: 130px">
        </template>
        <template #head>
          <th scope="col">
            账号
          </th>
          <th scope="col">
            模型
          </th>
          <th scope="col" class="ux-num">
            已用
          </th>
          <th scope="col" class="ux-num">
            预算
          </th>
          <th scope="col" class="ux-num">
            剩余
          </th>
          <th scope="col">
            占比
          </th>
          <th scope="col">
            恢复
          </th>
        </template>
        <tr v-for="row in remaining" :key="`${row.uid}:${row.model}`">
          <td>
            <span class="ux-perf-account" :title="row.uid">
              {{ row.nickname || row.uid.slice(0, 8) }}
              <span class="ux-perf-realm">{{ realLabel(row.realm) }}</span>
            </span>
          </td>
          <td>
            <span class="ux-cell-model" :title="row.model">{{ row.model }}</span>
          </td>
          <td class="ux-num">
            {{ row.used === null ? '—' : formatNumber(row.used) }}
          </td>
          <td class="ux-num">
            {{ row.budget === null ? '—' : formatNumber(row.budget) }}
          </td>
          <td class="ux-num">
            {{ row.remaining === null ? '未知' : formatNumber(row.remaining) }}
          </td>
          <td>
            <span class="ux-perf-bar-cell">
              <span class="ux-perf-bar" :class="remainingTone(row)" aria-hidden="true">
                <span :style="{ width: remainingWidth(row) }" />
              </span>
              <span class="ux-perf-bar-text">{{ pct(remainingPercent(row)) }}</span>
            </span>
          </td>
          <td>
            <span class="ux-perf-reset">
              <template v-if="row.cooling">冷却中 · {{ row.resetIso || '待恢复' }}</template>
              <template v-else-if="row.resetIso">{{ row.resetIso }}</template>
              <template v-else>—</template>
              <span v-if="row.estimated" class="ux-perf-tag">估算</span>
            </span>
          </td>
        </tr>
      </DataTable>
    </section>
  </div>
</template>

<style scoped>
/* ---------------------------------------------------------------- 性能与剩余 */
.ux-perf {
  display: flex;
  flex: 1;
  min-height: 0;
  flex-direction: column;
  gap: 12px;
  padding: 12px 16px;
  overflow-y: auto;
}

.ux-perf-stats {
  display: grid;
  flex-shrink: 0;
  grid-template-columns: repeat(3, minmax(0, 1fr));
  gap: 10px;
}

.ux-perf-stat {
  min-width: 0;
  padding: 10px 12px;
  border: 1px solid var(--border-subtle);
  border-radius: 8px;
  background: var(--bg-surface);
}

.ux-perf-stat-label {
  font-size: 12px;
  font-weight: 500;
  color: var(--text-faint);
}

.ux-perf-stat-value {
  margin-top: 3px;
  font-size: 20px;
  font-weight: 650;
  font-variant-numeric: tabular-nums;
  color: var(--text-strong);
  white-space: nowrap;
}

.ux-perf-stat-sub {
  margin-top: 2px;
  overflow: hidden;
  font-size: 11px;
  color: var(--text-muted);
  white-space: nowrap;
  text-overflow: ellipsis;
}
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
.ux-cell-model {
  overflow: hidden;
  font-family: var(--font-mono);
  font-size: 12px;
  color: var(--text-strong);
  white-space: nowrap;
  text-overflow: ellipsis;
}
.ux-num {
  font-variant-numeric: tabular-nums;
  text-align: right;
  white-space: nowrap;
}
.ux-panel-head {
  display: flex;
  flex-shrink: 0;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}
.ux-panel-hint {
  padding: 1px 7px;
  border: 1px solid var(--border-default);
  border-radius: 999px;
  background: var(--bg-subtle);
  font-size: 11px;
  color: var(--text-faint);
  white-space: nowrap;
}
.ux-panel-title {
  font-size: 13px;
  font-weight: 600;
  color: var(--text-primary);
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

/* 性能/剩余额度表格 */
.ux-perf-card {
  display: flex;
  flex-direction: column;
  flex-shrink: 0;
  border: 1px solid var(--border-subtle);
  border-radius: 8px;
  background: var(--bg-surface);
  overflow: hidden;
}

.ux-perf-card > .ux-panel-head {
  padding: 8px 12px;
  border-bottom: 1px solid var(--border-subtle);
}

.ux-perf-account {
  display: flex;
  align-items: baseline;
  gap: 5px;
  overflow: hidden;
  white-space: nowrap;
  text-overflow: ellipsis;
}

.ux-perf-realm {
  flex-shrink: 0;
  padding: 0 4px;
  border-radius: 4px;
  background: var(--bg-sunken);
  font-size: 10px;
  color: var(--text-faint);
}

.ux-perf-bar-cell {
  display: flex;
  align-items: center;
  gap: 6px;
}

.ux-perf-bar {
  position: relative;
  flex: 1;
  height: 5px;
  border-radius: 999px;
  background: var(--bg-sunken);
  overflow: hidden;
}

.ux-perf-bar > span {
  position: absolute;
  inset: 0 auto 0 0;
  border-radius: inherit;
  background: var(--accent-ink);
}

.ux-perf-bar.is-warn > span {
  background: var(--amber);
}

.ux-perf-bar.is-bad > span {
  background: var(--red);
}

.ux-perf-bar-text {
  flex-shrink: 0;
  font-size: 11px;
  font-variant-numeric: tabular-nums;
  color: var(--text-muted);
}

.ux-perf-reset {
  display: flex;
  align-items: center;
  gap: 5px;
  font-size: 11px;
  color: var(--text-muted);
  white-space: nowrap;
}

.ux-perf-tag {
  flex-shrink: 0;
  padding: 0 4px;
  border: 1px solid var(--border-default);
  border-radius: 4px;
  font-size: 10px;
  color: var(--text-faint);
}
</style>
