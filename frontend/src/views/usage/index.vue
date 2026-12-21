<script setup lang="ts">
import type { CreditGrantsSnapshot, UsageBreakdownItem, UsageByAccountRow, UsagePerf, UsagePoint, UsageRange, UsageRemainingRow, UsageRow } from '@/features/usage/types'
import NumberFlow from '@number-flow/vue'
import { useMutation, useQuery, useQueryClient } from '@tanstack/vue-query'
import { Activity, Coins, Download, Flame, Search, TriangleAlert } from 'lucide-vue-next'
import { computed, onBeforeUnmount, ref, watch, watchEffect } from 'vue'
import { toast } from 'vue-sonner'
import { fetchCreditGrants, fetchUsageAnalytics, fetchUsageByAccount, fetchUsagePerf, fetchUsageRecent, fetchUsageRemaining, fetchUsageTimeseries, refreshCredits } from '@/api/modules/usage'
import { queryKeys } from '@/api/queryKeys'
import Select from '@/components/ui/select/index.vue'
import UsageAnalyticsPanel from '@/components/usage/usage-analytics-panel/index.vue'
import UsageGrantsPanel from '@/components/usage/usage-grants-panel/index.vue'
import UsagePerfPanel from '@/components/usage/usage-perf-panel/index.vue'
import UsageRecentTable from '@/components/usage/usage-recent-table/index.vue'
import { toCsv, toJson } from '@/features/usage/export'
import { formatCredit, normalizeAnalytics, normalizeGrants, normalizePerf, normalizeRecent, normalizeRemaining, normalizeTimeseries, normalizeUsageByAccount } from '@/features/usage/normalize'
import { downloadText } from '@/lib/download'
import { dayjs, formatNumber } from '@/lib/format'
import { readHashQuery } from '@/lib/hashQuery'
import { useTopbarStore } from '@/stores/topbar'

type ViewTab = 'recent' | 'analytics' | 'perf' | 'grants'
type OutcomeFilter = '' | 'ok' | 'error' | 'timeout'

const RANGES: { value: UsageRange, label: string }[] = [
  { value: 'today', label: '今天' },
  { value: 'week', label: '近 7 天' },
  { value: 'month', label: '近 30 天' },
  { value: 'all', label: '全部' },
]
const REALMS = [
  { value: '', label: '全部渠道' },
  { value: 'intl', label: 'WorkBuddy 国际' },
  { value: 'cn', label: 'WorkBuddy 国内' },
  { value: 'codearts', label: 'CodeArts' },
  { value: 'quwork', label: 'QuWork' },
  { value: 'doubaowork', label: '豆包工作' },
  { value: 'trae', label: 'Trae' },
]
const OUTCOMES: { value: OutcomeFilter, label: string }[] = [
  { value: '', label: '全部' },
  { value: 'ok', label: '成功' },
  { value: 'error', label: '失败' },
  { value: 'timeout', label: '超时' },
]

const topbar = useTopbarStore()
const queryClient = useQueryClient()

const range = ref<UsageRange>('today')
const realm = ref('')
const model = ref('')
const debouncedModel = ref('')
let modelTimer: ReturnType<typeof setTimeout> | null = null
watch(model, (value) => {
  if (modelTimer !== null) {
    clearTimeout(modelTimer)
  }
  const trimmed = value.trim()
  if (trimmed === '') {
    debouncedModel.value = ''
    modelTimer = null
    return
  }
  modelTimer = setTimeout(() => {
    debouncedModel.value = trimmed
    modelTimer = null
  }, 200)
})
const outcome = ref<OutcomeFilter>('')
/** Tab 支持 ?tab=perf 深链，截图与外部跳转都能直接落到对应面板。 */
function initialTab(): ViewTab {
  const value = readHashQuery('tab')
  return value === 'analytics' || value === 'perf' || value === 'grants'
    ? value
    : 'recent'
}
const tab = ref<ViewTab>(initialTab())

const rangeLabel = computed(() => RANGES.find(item => item.value === range.value)?.label ?? '今天')
const realmLabel = computed(() => REALMS.find(item => item.value === realm.value)?.label ?? '全部渠道')
const filter = computed(() => ({ range: range.value, realm: realm.value }))

const analytics = useQuery({
  queryKey: computed(() => [
    ...queryKeys.usage.all,
    'analytics',
    range.value,
    realm.value,
  ]),
  queryFn: async () => normalizeAnalytics(await fetchUsageAnalytics(filter.value)),
})
const timeseries = useQuery({
  queryKey: computed(() => [
    ...queryKeys.usage.all,
    'timeseries',
    range.value,
    realm.value,
  ]),
  queryFn: async () => normalizeTimeseries(await fetchUsageTimeseries(filter.value)),
})
const recent = useQuery({
  queryKey: computed(() => [
    ...queryKeys.usage.all,
    'recent',
    range.value,
    realm.value,
    debouncedModel.value,
    outcome.value,
  ]),
  queryFn: async () => normalizeRecent(await fetchUsageRecent({
    range: range.value,
    realm: realm.value,
    model: debouncedModel.value,
    outcome: outcome.value,
    page: 1,
    limit: 200,
  })),
})
/**
 * 性能与剩余只在对应 Tab 可见时才请求：/usage/perf 要扫采样窗口，
 * /usage/remaining 每次重建要过一遍用量缓冲，切页时不该为它们付出代价。
 */
const perf = useQuery({
  queryKey: computed(() => queryKeys.usage.perf(range.value, realm.value)),
  queryFn: async () => normalizePerf(await fetchUsagePerf(filter.value)),
  enabled: computed(() => tab.value === 'perf'),
})
const remaining = useQuery({
  queryKey: queryKeys.usage.remaining,
  queryFn: async () => normalizeRemaining(await fetchUsageRemaining()),
  enabled: computed(() => tab.value === 'perf'),
})
const grants = useQuery({
  queryKey: queryKeys.usage.grants,
  queryFn: async () => normalizeGrants(await fetchCreditGrants()),
  enabled: computed(() => tab.value === 'grants'),
})
const byAccount = useQuery({
  queryKey: queryKeys.usage.byAccount,
  queryFn: async () => normalizeUsageByAccount(await fetchUsageByAccount()),
  enabled: computed(() => tab.value === 'analytics'),
})

const summary = computed(() => analytics.data.value?.summary ?? {
  requests: 0,
  promptTokens: 0,
  completionTokens: 0,
  cachedTokens: 0,
  totalTokens: 0,
  credit: 0,
  costCny: null,
  accounts: 0,
  models: 0,
})
const avgCreditPerReq = computed(() =>
  summary.value.requests > 0
    ? summary.value.credit / summary.value.requests
    : 0,
)
const cacheHitPct = computed(() =>
  summary.value.promptTokens > 0 && summary.value.cachedTokens > 0
    ? (summary.value.cachedTokens / summary.value.promptTokens) * 100
    : null,
)
const points = computed<UsagePoint[]>(() => timeseries.data.value ?? [])
const models = computed<UsageBreakdownItem[]>(() => analytics.data.value?.models ?? [])
const accounts = computed<UsageBreakdownItem[]>(() => analytics.data.value?.accounts ?? [])
const byAccountRows = computed<UsageByAccountRow[]>(() => byAccount.data.value ?? [])
const rows = computed<UsageRow[]>(() => recent.data.value?.rows ?? [])
const total = computed(() => recent.data.value?.total ?? 0)
const ESTIMATED_CREDIT_REALMS = new Set([
  'codearts',
  'quwork',
  'doubaowork',
  'trae',
])
const hasUnpriced = computed(() => rows.value.some(row => row.costCny === null))
const showUnpricedHint = computed(() => summary.value.costCny === null || hasUnpriced.value)
const hasEstimatedCredit = computed(() => rows.value.some(row => row.creditEstimated) || ESTIMATED_CREDIT_REALMS.has(realm.value))
const usageNotice = computed(() => {
  if (hasEstimatedCredit.value && showUnpricedHint.value)
    return '部分积分按 Token 与渠道换算率估算，可能与平台实扣存在偏差；未定价模型费用按「未定价」展示'
  if (hasEstimatedCredit.value)
    return '积分按 Token 与渠道换算率估算，可能与平台实际扣费存在偏差'
  if (showUnpricedHint.value)
    return '存在未接入定价的模型，费用按「未定价」展示'
  return ''
})
/** 汇总费用为 0 但存在未定价调用时，同样按“未定价”展示，避免把未知成本写成 ¥0。 */
const costUnpriced = computed(() => summary.value.costCny === null || (summary.value.costCny === 0 && hasUnpriced.value))
const analyticsLoading = computed(() => timeseries.isPending.value || analytics.isPending.value)
const perfData = computed<UsagePerf | null>(() => perf.data.value ?? null)
const remainingRows = computed<UsageRemainingRow[]>(() => remaining.data.value ?? [])
const grantsData = computed<CreditGrantsSnapshot | null>(() => grants.data.value ?? null)
/** 一键刷新积分：现拉上游，慢是正常的，故按钮单独给 refreshing 态。 */
const creditMutation = useMutation({
  mutationFn: () => refreshCredits(),
  onSuccess: async () => {
    await queryClient.invalidateQueries({ queryKey: queryKeys.usage.grants })
    toast.success('积分快照已刷新')
  },
  onError: error => toast.error(error instanceof Error
    ? error.message
    : '刷新积分失败'),
})

const busy = computed(() =>
  analytics.isFetching.value
  || timeseries.isFetching.value
  || recent.isFetching.value
  || byAccount.isFetching.value
  || perf.isFetching.value
  || remaining.isFetching.value
  || grants.isFetching.value
  || creditMutation.isPending.value,
)

function errorText(error: unknown): string {
  return error instanceof Error
    ? error.message
    : '未知错误'
}

async function refreshAll(): Promise<void> {
  const jobs: Promise<unknown>[] = [
    analytics.refetch(),
    timeseries.refetch(),
    recent.refetch(),
  ]
  if (tab.value === 'analytics') {
    jobs.push(byAccount.refetch())
  }
  if (tab.value === 'perf') {
    jobs.push(perf.refetch(), remaining.refetch())
  }
  if (tab.value === 'grants') {
    jobs.push(grants.refetch())
  }
  await Promise.all(jobs)
}

function exportRows(format: 'csv' | 'json'): void {
  if (rows.value.length === 0) {
    toast.error('当前过滤条件下没有明细可导出')
    return
  }
  const stamp = dayjs().toISOString().slice(0, 19).replace(/[:T]/g, '-')
  if (format === 'csv') {
    downloadText(toCsv(rows.value), `muxpool2api-usage-${stamp}.csv`, 'text/csv;charset=utf-8')
  }
  else {
    downloadText(toJson(rows.value), `muxpool2api-usage-${stamp}.json`, 'application/json;charset=utf-8')
  }
}

watchEffect(() => {
  const baseText = `${rangeLabel.value} · ${realmLabel.value}`
  topbar.setActions({
    statusText: tab.value === 'perf'
      ? `${baseText} · 采样 ${formatNumber(perfData.value?.sampled ?? 0)} 次`
      : tab.value === 'grants'
        ? `${formatNumber(grantsData.value?.rows.length ?? 0)} 个积分包 · 剩余 ${formatNumber(grantsData.value?.summary.remain ?? 0)}`
        : `${rangeLabel.value} · ${formatNumber(summary.value.requests)} 次请求`,
    statusTone: (summary.value.requests > 0 || (perfData.value?.sampled ?? 0) > 0 || (grantsData.value?.rows.length ?? 0) > 0)
      ? 'live'
      : 'muted',
    refresh: refreshAll,
    busy,
  })
})

onBeforeUnmount(() => {
  if (modelTimer !== null) {
    clearTimeout(modelTimer)
    modelTimer = null
  }
  topbar.clearActions()
})
</script>

<template>
  <div class="ux-page">
    <!-- 全局筛选：作用于 KPI + 趋势 + 分布 + 明细 -->
    <div class="ux-filters">
      <div class="ux-filter-left">
        <div class="mp-seg" role="group" aria-label="时间窗口">
          <button
            v-for="item in RANGES"
            :key="item.value"
            type="button"
            class="mp-seg-btn"
            :class="{ 'is-active': range === item.value }"
            @click="range = item.value"
          >
            {{ item.label }}
          </button>
        </div>
        <Select
          :model-value="realm"
          :options="REALMS"
          aria-label="渠道"
          @update:model-value="(value) => { realm = String(value) }"
        />
      </div>
      <span v-if="usageNotice" class="ux-unpriced">
        <TriangleAlert class="size-3.5" aria-hidden="true" />
        {{ usageNotice }}
      </span>
    </div>

    <!-- KPI -->
    <div class="mp-metrics ux-metrics">
      <article class="mp-metric">
        <header class="mp-metric-head">
          <span>请求数</span>
          <Activity class="size-3.5" aria-hidden="true" />
        </header>
        <p v-if="analytics.isPending.value" class="mp-metric-skeleton" />
        <p v-else class="mp-metric-value">
          {{ formatNumber(summary.requests) }}
        </p>
        <p class="mp-metric-sub">
          {{ rangeLabel }} · {{ realmLabel }}
        </p>
      </article>

      <article class="mp-metric">
        <header class="mp-metric-head">
          <span>Token 消耗</span>
        </header>
        <p v-if="analytics.isPending.value" class="mp-metric-skeleton" />
        <p v-else class="mp-metric-value">
          {{ formatNumber(summary.totalTokens) }}
        </p>
        <p class="mp-metric-sub">
          输入 {{ formatNumber(summary.promptTokens) }} · 输出 {{ formatNumber(summary.completionTokens) }}<template v-if="cacheHitPct !== null">
            · 缓存 {{ cacheHitPct.toFixed(1) }}%
          </template>
        </p>
      </article>

      <article class="mp-metric">
        <header class="mp-metric-head">
          <span>积分消耗</span>
          <Flame class="size-3.5" aria-hidden="true" />
        </header>
        <p v-if="analytics.isPending.value" class="mp-metric-skeleton" />
        <p v-else class="mp-metric-value">
          {{ formatCredit(summary.credit) }}<span class="mp-metric-unit">积分</span>
        </p>
        <p class="mp-metric-sub">
          {{ summary.requests > 0 ? `${hasEstimatedCredit ? '含估算 · ' : ''}均耗 ${formatCredit(avgCreditPerReq, { digits: 3 })} / 次` : `${rangeLabel}累计积分消耗` }}
        </p>
      </article>

      <article class="mp-metric">
        <header class="mp-metric-head">
          <span>费用</span>
          <Coins class="size-3.5" aria-hidden="true" />
        </header>
        <p v-if="analytics.isPending.value" class="mp-metric-skeleton" />
        <p v-else-if="costUnpriced" class="mp-metric-value is-warn">
          <TriangleAlert class="size-4" aria-hidden="true" />
          未定价
        </p>
        <NumberFlow
          v-else
          :value="summary.costCny ?? 0"
          :format="{ style: 'currency', currency: 'CNY', maximumFractionDigits: 4 }"
          class="mp-metric-value"
        />
        <p class="mp-metric-sub">
          未接入定价的模型会计为未定价
        </p>
      </article>

      <article class="mp-metric">
        <header class="mp-metric-head">
          <span>活跃账号 / 模型</span>
        </header>
        <p v-if="analytics.isPending.value" class="mp-metric-skeleton" />
        <p v-else class="mp-metric-value">
          {{ summary.accounts }} / {{ summary.models }}
        </p>
        <p class="mp-metric-sub">
          当前窗口内产生调用的维度
        </p>
      </article>
    </div>

    <!-- 主卡片 -->
    <section class="mp-panel mp-panel-col">
      <div class="mp-toolbar">
        <div class="mp-tabs" role="tablist" aria-label="用量视图">
          <button
            type="button"
            class="mp-tab"
            :class="{ 'is-active': tab === 'recent' }"
            role="tab"
            :aria-selected="tab === 'recent'"
            @click="tab = 'recent'"
          >
            请求明细
          </button>
          <button
            type="button"
            class="mp-tab"
            :class="{ 'is-active': tab === 'analytics' }"
            role="tab"
            :aria-selected="tab === 'analytics'"
            @click="tab = 'analytics'"
          >
            趋势与分布
          </button>
          <button
            type="button"
            class="mp-tab"
            :class="{ 'is-active': tab === 'perf' }"
            role="tab"
            :aria-selected="tab === 'perf'"
            @click="tab = 'perf'"
          >
            性能与剩余
          </button>
          <button
            type="button"
            class="mp-tab"
            :class="{ 'is-active': tab === 'grants' }"
            role="tab"
            :aria-selected="tab === 'grants'"
            @click="tab = 'grants'"
          >
            积分发放
          </button>
        </div>

        <div v-if="tab === 'recent'" class="ux-controls">
          <div class="ux-search">
            <Search aria-hidden="true" />
            <input
              v-model="model"
              class="mp-input"
              type="search"
              placeholder="按模型过滤"
              aria-label="按模型过滤"
            >
          </div>
          <div class="mp-seg" role="group" aria-label="结果筛选">
            <button
              v-for="item in OUTCOMES"
              :key="item.value"
              type="button"
              class="mp-seg-btn"
              :class="{ 'is-active': outcome === item.value }"
              @click="outcome = item.value"
            >
              {{ item.label }}
            </button>
          </div>
          <button type="button" class="mp-btn is-compact" @click="exportRows('csv')">
            <Download class="size-3.5" aria-hidden="true" />
            CSV
          </button>
          <button type="button" class="mp-btn is-compact" @click="exportRows('json')">
            <Download class="size-3.5" aria-hidden="true" />
            JSON
          </button>
        </div>
        <div v-else-if="tab === 'perf'" class="ux-controls">
          <span class="ux-window-hint">
            失败 {{ formatNumber(perfData?.errors ?? 0) }} · 客户端中断 {{ formatNumber(perfData?.clientAborted ?? 0) }}
          </span>
        </div>
        <div v-else-if="tab === 'grants'" class="ux-controls">
          <span class="ux-window-hint">
            快照 {{ grantsData?.fetchedIso ?? '从未刷新' }}
          </span>
        </div>
      </div>

      <UsageRecentTable
        v-if="tab === 'recent'"
        :rows="rows"
        :loading="recent.isPending.value"
        :error="recent.isError.value ? errorText(recent.error.value) : null"
        @retry="recent.refetch()"
      />
      <UsageAnalyticsPanel
        v-else-if="tab === 'analytics'"
        :points="points"
        :models="models"
        :accounts="accounts"
        :by-account="byAccountRows"
        :by-account-loading="byAccount.isPending.value"
        :by-account-error="byAccount.isError.value ? errorText(byAccount.error.value) : null"
        :unpriced="costUnpriced"
        :loading="analyticsLoading"
        :error="timeseries.isError.value ? errorText(timeseries.error.value) : null"
        @retry="timeseries.refetch()"
        @retry-by-account="byAccount.refetch()"
      />
      <UsagePerfPanel
        v-else-if="tab === 'perf'"
        :perf="perfData"
        :remaining="remainingRows"
        :loading="perf.isPending.value"
        :remaining-loading="remaining.isPending.value"
        :error="perf.isError.value ? errorText(perf.error.value) : null"
        :remaining-error="remaining.isError.value ? errorText(remaining.error.value) : null"
        @retry="perf.refetch()"
        @retry-remaining="remaining.refetch()"
      />
      <UsageGrantsPanel
        v-else
        :snapshot="grantsData"
        :loading="grants.isPending.value"
        :refreshing="creditMutation.isPending.value"
        :error="grants.isError.value ? errorText(grants.error.value) : null"
        @retry="grants.refetch()"
        @refresh="creditMutation.mutate()"
      />

      <footer class="mp-footer">
        <template v-if="tab === 'recent'">
          <span>
            共 <span class="mp-footer-mono">{{ formatNumber(total) }}</span> 条请求
          </span>
          <span class="mp-footer-right">单页 200 条</span>
        </template>
        <template v-else-if="tab === 'analytics'">
          <span>
            <span class="mp-footer-mono">{{ points.length }}</span> 个时间桶
          </span>
          <span class="mp-footer-right">
            模型 {{ models.length }} · 账号 {{ accounts.length }}
          </span>
        </template>
        <template v-else-if="tab === 'perf'">
          <span>
            <span class="mp-footer-mono">{{ formatNumber(perfData?.sampled ?? 0) }}</span> 次采样 ·
            成功率 {{ perfData?.successRatePct === null || perfData?.successRatePct === undefined ? '—' : `${perfData.successRatePct.toFixed(1)}%` }}
          </span>
          <span class="mp-footer-right">
            {{ perfData?.byModel.length ?? 0 }} 个模型 · {{ remainingRows.length }} 组剩余额度
          </span>
        </template>
        <template v-else>
          <span>
            共 <span class="mp-footer-mono">{{ grantsData?.rows.length ?? 0 }}</span> 个积分包 ·
            剩余 <span class="mp-footer-mono">{{ formatNumber(grantsData?.summary.remain ?? 0) }}</span>
          </span>
          <span class="mp-footer-right">
            生成于 {{ grantsData?.generatedIso || '—' }}
          </span>
        </template>
      </footer>
    </section>
  </div>
</template>

<style scoped src="./usage.css"></style>
