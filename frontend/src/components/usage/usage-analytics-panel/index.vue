<script setup lang="ts">
import type { UsageBreakdownItem, UsageByAccountRow, UsagePoint } from '@/features/usage/types'
import { computed, defineAsyncComponent, ref } from 'vue'
import DataTable from '@/components/common/data-table/index.vue'
import EmptyState from '@/components/common/empty-state/index.vue'
import ErrorBoundary from '@/components/common/error-boundary/index.vue'
import { formatCost, formatCredit } from '@/features/usage/normalize'
import { formatNumber } from '@/lib/format'

const props = defineProps<{
  points: UsagePoint[]
  models: UsageBreakdownItem[]
  accounts: UsageBreakdownItem[]
  byAccount?: UsageByAccountRow[]
  byAccountLoading?: boolean
  byAccountError?: string | null
  loading: boolean
  error: string | null
  /** 汇总费用不可信（未定价）时，0 也按“未定价”展示。 */
  unpriced?: boolean
}>()

const emit = defineEmits<{
  retry: []
  retryByAccount: []
}>()

const UsageTrend = defineAsyncComponent(() => import('@/components/charts/usage-trend/index.vue'))

const trendMode = ref<'tokens' | 'credit'>('tokens')
const trendLoading = computed(() => props.loading && props.points.length === 0)
const byAccountRows = computed(() => props.byAccount ?? [])
const activeModels = computed(() => props.models.filter(item => item.requests > 0 || item.tokens > 0))
const activeAccounts = computed(() => props.accounts.filter(item => item.requests > 0 || item.tokens > 0))

function maxRequests(items: UsageBreakdownItem[]): number {
  return items.reduce((max, item) => Math.max(max, item.requests), 0)
}

function isUnpriced(item: UsageBreakdownItem): boolean {
  if (item.costCny === null)
    return true
  return props.unpriced === true && item.costCny === 0
}

function barWidth(item: UsageBreakdownItem, items: UsageBreakdownItem[]): string {
  const max = maxRequests(items)
  if (max <= 0)
    return '0%'
  return `${Math.max(2, Math.round((item.requests / max) * 100))}%`
}
</script>

<template>
  <div class="ux-analytics">
    <section class="ux-trend" aria-label="请求趋势">
      <header class="ux-panel-head">
        <span class="ux-panel-title">请求趋势</span>
        <div class="ux-trend-tools">
          <div class="mp-seg" role="group" aria-label="趋势指标">
            <button
              type="button"
              class="mp-seg-btn"
              :class="{ 'is-active': trendMode === 'tokens' }"
              @click="trendMode = 'tokens'"
            >
              Token
            </button>
            <button
              type="button"
              class="mp-seg-btn"
              :class="{ 'is-active': trendMode === 'credit' }"
              @click="trendMode = 'credit'"
            >
              积分
            </button>
          </div>
          <span class="ux-panel-hint">
            {{ points.length }} 个时间桶 · 双轴（左请求数 / 右{{ trendMode === 'credit' ? '积分' : ' Token' }}）
          </span>
        </div>
      </header>
      <div class="ux-trend-body">
        <ErrorBoundary>
          <div v-if="trendLoading" class="ux-skeleton" aria-busy="true">
            <div class="ux-skeleton-line" style="height: 190px" />
          </div>
          <div v-else-if="error" class="ux-state is-error" role="alert">
            <span>趋势读取失败：{{ error }}</span>
            <button type="button" class="ux-btn" @click="emit('retry')">
              重试
            </button>
          </div>
          <EmptyState
            v-else-if="points.length === 0"
            title="这个窗口还没有请求"
            description="切换时间窗口或渠道后再看。"
          />
          <UsageTrend v-else :points="points" :mode="trendMode" class="h-full" />
        </ErrorBoundary>
      </div>
    </section>

    <div class="ux-dist-grid">
      <section class="ux-dist-card" aria-label="模型用量分布">
        <header class="ux-panel-head">
          <span class="ux-panel-title">模型用量分布</span>
          <span class="ux-panel-hint">{{ activeModels.length }} 个活跃模型</span>
        </header>
        <template v-if="activeModels.length > 0">
          <div class="ux-dist-row is-head">
            <span>模型</span>
            <span class="ux-num">请求</span>
            <span class="ux-num">Token</span>
            <span class="ux-num">积分</span>
            <span class="ux-num">费用</span>
          </div>
          <div class="ux-dist-list">
            <div v-for="item in activeModels" :key="item.name" class="ux-dist-row">
              <span class="ux-dist-name" :title="item.name">{{ item.name }}</span>
              <span class="ux-num">{{ formatNumber(item.requests) }}</span>
              <span class="ux-num">{{ formatNumber(item.tokens) }}</span>
              <span class="ux-num ux-credit" :class="{ 'is-empty': item.credit <= 0 }">
                {{ formatCredit(item.credit, { zeroDash: true }) }}
              </span>
              <span class="ux-num ux-cost" :class="{ 'is-unpriced': isUnpriced(item) }">
                {{ formatCost(isUnpriced(item) ? null : item.costCny) }}
              </span>
              <span class="ux-dist-bar" aria-hidden="true">
                <span :style="{ width: barWidth(item, activeModels) }" />
              </span>
            </div>
          </div>
        </template>
        <p v-else class="ux-dist-empty">
          当前窗口没有模型维度数据
        </p>
      </section>

      <section class="ux-dist-card" aria-label="账号用量分布">
        <header class="ux-panel-head">
          <span class="ux-panel-title">账号用量分布</span>
          <span class="ux-panel-hint">{{ activeAccounts.length }} 个活跃账号</span>
        </header>
        <template v-if="activeAccounts.length > 0">
          <div class="ux-dist-row is-head">
            <span>账号</span>
            <span class="ux-num">请求</span>
            <span class="ux-num">Token</span>
            <span class="ux-num">积分</span>
            <span class="ux-num">费用</span>
          </div>
          <div class="ux-dist-list">
            <div v-for="item in activeAccounts" :key="item.name" class="ux-dist-row">
              <span class="ux-dist-name" :title="item.name">{{ item.name }}</span>
              <span class="ux-num">{{ formatNumber(item.requests) }}</span>
              <span class="ux-num">{{ formatNumber(item.tokens) }}</span>
              <span class="ux-num ux-credit" :class="{ 'is-empty': item.credit <= 0 }">
                {{ formatCredit(item.credit, { zeroDash: true }) }}
              </span>
              <span class="ux-num ux-cost" :class="{ 'is-unpriced': isUnpriced(item) }">
                {{ formatCost(isUnpriced(item) ? null : item.costCny) }}
              </span>
              <span class="ux-dist-bar" aria-hidden="true">
                <span :style="{ width: barWidth(item, activeAccounts) }" />
              </span>
            </div>
          </div>
        </template>
        <p v-else class="ux-dist-empty">
          当前窗口没有账号维度数据
        </p>
      </section>
    </div>

    <section class="ux-dist-card" aria-label="按账号累计用量明细">
      <header class="ux-panel-head">
        <span class="ux-panel-title">按账号累计用量明细（全量日志）</span>
        <span class="ux-panel-hint">{{ byAccountRows.length }} 个账号 · 含推理与缓存 Token</span>
      </header>
      <div v-if="byAccountLoading && byAccountRows.length === 0" class="ux-skeleton" aria-busy="true">
        <div class="ux-skeleton-line" style="height: 84px" />
      </div>
      <div v-else-if="byAccountError" class="ux-state is-error" role="alert">
        <span>按账号用量读取失败：{{ byAccountError }}</span>
        <button type="button" class="ux-btn" @click="emit('retryByAccount')">
          重试
        </button>
      </div>
      <DataTable
        v-else-if="byAccountRows.length > 0"
        :min-width="1060"
        density="compact"
        aria-label="按账号累计用量明细"
      >
        <template #colgroup>
          <col style="width: 210px">
          <col style="width: 76px">
          <col style="width: 118px">
          <col style="width: 104px">
          <col style="width: 196px">
          <col style="width: 124px">
          <col>
        </template>
        <template #head>
          <th scope="col">
            账号
          </th>
          <th scope="col" class="ux-num">
            请求
          </th>
          <th scope="col" class="ux-num">
            输入
          </th>
          <th scope="col" class="ux-num">
            输出
          </th>
          <th scope="col" class="ux-num">
            推理 / 缓存
          </th>
          <th scope="col" class="ux-num">
            总 Token
          </th>
          <th scope="col">
            常用模型
          </th>
        </template>
        <tr v-for="row in byAccountRows" :key="row.account">
          <td
            class="mp-cell-ellipsis"
            :title="row.nickname ? `${row.nickname} (${row.account})` : row.account"
          >
            {{ row.nickname || row.account }}
          </td>
          <td class="ux-num">
            {{ formatNumber(row.requests) }}
          </td>
          <td class="ux-num ux-muted">
            {{ formatNumber(row.promptTokens) }}
          </td>
          <td class="ux-num ux-muted">
            {{ formatNumber(row.completionTokens) }}
          </td>
          <td class="ux-num ux-muted">
            {{ formatNumber(row.reasoningTokens) }} / {{ formatNumber(row.cachedTokens) }}
          </td>
          <td class="ux-num is-remain">
            {{ formatNumber(row.totalTokens) }}
          </td>
          <td class="ux-muted">
            {{ row.models.length ? row.models.slice(0, 3).map(([m, n]) => `${m}(${n})`).join('、') : '—' }}
          </td>
        </tr>
      </DataTable>
      <p v-else class="ux-dist-empty">
        暂无全量账号累计用量记录
      </p>
    </section>
  </div>
</template>

<style scoped>
.ux-muted {
  color: var(--text-muted);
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

.ux-btn:hover:not(:disabled) {
  border-color: var(--border-strong);
  background: var(--bg-row-hover);
  color: var(--text-primary);
}

.ux-btn:disabled {
  opacity: 0.55;
  cursor: default;
}

.ux-num {
  font-variant-numeric: tabular-nums;
  text-align: right;
  white-space: nowrap;
}

.ux-cost.is-unpriced {
  font-size: 11px;
  font-weight: 500;
  color: var(--amber);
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

/* ---------------------------------------------------------------- 趋势与分布 */
.ux-analytics {
  display: flex;
  flex: 1;
  min-height: 0;
  flex-direction: column;
  gap: 12px;
  padding: 12px 16px;
  overflow-y: auto;
}

.ux-trend {
  display: flex;
  flex-shrink: 0;
  flex-direction: column;
  gap: 8px;
  padding: 12px;
  overflow: hidden;
  border: 1px solid var(--border-subtle);
  border-radius: 8px;
  background: var(--bg-surface);
}

.ux-panel-head {
  display: flex;
  flex-shrink: 0;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.ux-panel-title {
  font-size: 13px;
  font-weight: 600;
  color: var(--text-primary);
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

.ux-trend-body {
  height: 224px;
  min-height: 224px;
}

.ux-dist-grid {
  display: grid;
  flex-shrink: 0;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 12px;
}

.ux-dist-card {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 12px;
  border: 1px solid var(--border-subtle);
  border-radius: 8px;
  background: var(--bg-surface);
}

.ux-dist-list {
  max-height: 280px;
  overflow-y: auto;
  padding-right: 2px;
}

.ux-trend-tools {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
}

.ux-dist-row {
  display: grid;
  grid-template-columns: minmax(90px, 1fr) 54px 76px 68px 74px;
  align-items: center;
  gap: 8px;
  padding: 5px 0;
  border-bottom: 1px solid var(--border-subtle);
  font-size: 12px;
  color: var(--text-secondary);
}

.ux-dist-row.is-head {
  padding: 2px 0 4px;
  font-size: 11px;
  font-weight: 500;
  color: var(--text-faint);
}

.ux-credit {
  font-weight: 500;
  color: var(--text-strong);
}

.ux-credit.is-empty {
  font-weight: 400;
  color: var(--text-faint);
}

.ux-dist-row:last-child {
  border-bottom: 0;
}

.ux-dist-name {
  overflow: hidden;
  font-family: var(--font-mono);
  font-size: 12px;
  color: var(--text-strong);
  white-space: nowrap;
  text-overflow: ellipsis;
}

.ux-dist-bar {
  grid-column: 1 / -1;
  height: 3px;
  margin-top: 2px;
  overflow: hidden;
  border-radius: 999px;
  background: var(--bg-sunken);
}

.ux-dist-bar > span {
  display: block;
  height: 100%;
  border-radius: 999px;
  background: var(--accent-ink);
  opacity: 0.55;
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

.ux-dist-empty {
  padding: 14px 0;
  font-size: 12px;
  color: var(--text-faint);
  text-align: center;
}
</style>
