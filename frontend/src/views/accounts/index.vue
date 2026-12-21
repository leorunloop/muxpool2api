<script setup lang="ts">
import type { ActivityRange, ActivityResult, ActivityTask } from '@/api/modules/usage'
import type { ExpiryFilter } from '@/features/accounts/shared/expiry'
import type { NormalizedAccount } from '@/features/accounts/types'
import type { ChannelId } from '@/types/api'
import { Activity, AlertCircle, Boxes, CircleAlert, Download, Gauge, History, Plus, RefreshCw, Users, X } from 'lucide-vue-next'
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { toast } from 'vue-sonner'
import AccountTable from '@/components/account-pool/account-table/index.vue'
import AccountToolbar from '@/components/account-pool/account-toolbar/index.vue'
import ChannelTabs from '@/components/account-pool/channel-tabs/index.vue'
import ImportDialog from '@/components/account-pool/import-dialog/index.vue'
import PolicyDialog from '@/components/account-pool/policy-dialog/index.vue'
import QuotaDrawer from '@/components/account-pool/quota-drawer/index.vue'
import ErrorBoundary from '@/components/common/error-boundary/index.vue'
import Button from '@/components/ui/button/index.vue'
import Select from '@/components/ui/select/index.vue'
import { checkinMeta } from '@/features/accounts/shared/display'
import { useAccountsData } from './useAccountsData'
import { useAccountsInsights } from './useAccountsInsights'
import { useAccountsOperations } from './useAccountsOperations'

type SubMode = 'list' | 'disabled' | 'logs'
type StatusFilter = 'all' | 'enabled' | 'disabled'

const {
  topbar,
  channel,
  adapter,
  query,
  accounts,

  disabledReason,
  health,
  mode,
  searchInput,
  updateSearch,

  status,
  expiry,
  selected,
  drawerUid,
  importOpen,
  checkinFocus,

  tabs,

  counts,
  tableAccounts,
  drawerAccount,
  batchActions,
  metrics,
  warning,
  footerLeft,
  pending,
  busyBatch,
  isAccountBusy,
  runAction,
  runBatch,
  runToolbar,
  runRaw,
  testResults,
  testBatch,
  runTestBatch,
  stopTestBatch,
  retryFailedTests,
  clearTestSummary,
} = useAccountsData()

const {
  isWorkbuddyChannel,
  exporting,
  exportCurrentAccounts,
  activityRange,
  activityTask,
  activityResult,
  activityQuery,
  activityRows,
  activityTotal,
  refreshNow,
} = useAccountsInsights({
  channel,
  selected,
  mode,
  checkinFocus,
  query,
})

const { onRunAction, onRunToolbar, onSaveField, onRunBatch } = useAccountsOperations({
  adapter,
  accounts,
  selected,
  runAction,
  runToolbar,
  runRaw,
  runBatch,
  runTestBatch,
})

const channelTestBatch = computed(() => (testBatch.value?.channel === channel.value
  ? testBatch.value
  : null))
const isTesting = computed(() => testBatch.value?.running === true)
const isCurrentChannelTesting = computed(() => channelTestBatch.value?.running === true)
const isOtherChannelTesting = computed(() => isTesting.value && !isCurrentChannelTesting.value)
const testProgress = computed(() => (
  channelTestBatch.value?.running
    ? { completed: channelTestBatch.value.completed, total: channelTestBatch.value.total }
    : null
))

const policyUid = ref<string | null>(null)
const policyAccount = computed(() => (policyUid.value === null
  ? null
  : accounts.value.find(item => item.uid === policyUid.value) ?? null))
let policyOpenTimer: ReturnType<typeof setTimeout> | null = null

function openPolicyDialog(account: NormalizedAccount): void {
  if (policyOpenTimer !== null)
    clearTimeout(policyOpenTimer)
  // 错开更多操作菜单的同拍 click 与离场焦点回收，避免 Dialog 被 DismissableLayer 误关。
  policyOpenTimer = setTimeout(() => {
    policyOpenTimer = null
    policyUid.value = account.uid
  }, 0)
}

function switchChannel(next: ChannelId): void {
  if (policyOpenTimer !== null) {
    clearTimeout(policyOpenTimer)
    policyOpenTimer = null
  }
  channel.value = next
  selected.value = []
  drawerUid.value = null
  policyUid.value = null
  expiry.value = 'all'
  status.value = 'all'
  mode.value = 'list'
  checkinFocus.value = null
}

function onStatusFilter(value: string): void {
  status.value = value as StatusFilter
}

function onExpiryFilter(value: string): void {
  expiry.value = value as ExpiryFilter
}

const ACTIVITY_RANGE_OPTIONS = [
  { value: 'today', label: '今天' },
  { value: '1d', label: '近 24 小时' },
  { value: '7d', label: '近 7 天' },
  { value: '30d', label: '近 30 天' },
  { value: 'all', label: '全部' },
] as const

const ACTIVITY_TASK_OPTIONS = [
  { value: '', label: '全部任务' },
  { value: 'checkin', label: '国内签到' },
  { value: 'daily_chat', label: '每日活跃' },
] as const

const ACTIVITY_RESULT_OPTIONS = [
  { value: '', label: '全部结果' },
  { value: 'ok', label: '成功' },
  { value: 'failed', label: '失败' },
] as const

function onActivityRange(value: string | number): void {
  activityRange.value = String(value) as ActivityRange
}

function onActivityTask(value: string | number): void {
  activityTask.value = String(value) as ActivityTask
}

function onActivityResult(value: string | number): void {
  activityResult.value = String(value) as ActivityResult
}

function switchMode(next: SubMode): void {
  mode.value = next
  selected.value = []
  checkinFocus.value = null
}

function openCheckin(account: NormalizedAccount): void {
  checkinFocus.value = account.uid
  mode.value = 'logs'
  selected.value = []
  if (checkinMeta(account).main === 'none')
    toast.info('该渠道账号暂无签到任务')
}

function syncTopbar(): void {
  topbar.setActions({
    syncLabel: '实时 · 5s',
    refresh: refreshNow,
    busy: computed(() => query.isFetching.value || busyBatch.value !== null),
  })
}

watch(() => [accounts.value.length, disabledReason.value, busyBatch.value], syncTopbar)
onMounted(syncTopbar)
onBeforeUnmount(() => {
  if (policyOpenTimer !== null) {
    clearTimeout(policyOpenTimer)
    policyOpenTimer = null
  }
  stopTestBatch()
  topbar.clearActions()
})
</script>

<template>
  <div class="ap-page" data-testid="accounts-page">
    <ErrorBoundary>
      <section class="mp-panel mp-panel-col ap-upper-panel">
        <header class="mp-panel-head ap-summary-header">
          <div class="-ml-2.5 flex min-w-0 flex-1 items-center">
            <ChannelTabs :tabs="tabs" :model-value="channel" @update:model-value="switchChannel" />
          </div>
          <div class="flex items-center gap-1.5">
            <button
              v-if="isWorkbuddyChannel"
              type="button"
              class="mp-btn"
              :disabled="exporting || accounts.length === 0"
              @click="exportCurrentAccounts"
            >
              <Download :size="14" :stroke-width="1.8" />
              {{ exporting ? '导出中…' : (selected.length > 0 ? `导出已选 (${selected.length})` : '导出账号') }}
            </button>
            <button
              type="button"
              class="mp-btn"
              @click="importOpen = true"
            >
              <Plus :size="14" :stroke-width="1.8" />
              导入账号
            </button>
          </div>
        </header>

        <div class="mp-metrics is-flush ap-metrics">
          <div class="mp-metric is-cell ap-metric">
            <div class="mp-metric-head">
              <Gauge :size="13" class="mp-metric-ic" />
              <span>额度余量</span>
            </div>
            <div class="mp-metric-value mp-mono">
              {{ metrics.remain }}<span class="mp-metric-unit">/ {{ metrics.limit }}</span>
            </div>
            <span class="mp-metric-sub">剩余 {{ metrics.remainPct }}% · 已启用 {{ metrics.enabled }} / {{ metrics.total }}</span>
          </div>

          <div class="mp-metric is-cell ap-metric">
            <div class="mp-metric-head">
              <Users :size="13" class="mp-metric-ic" />
              <span>账号总数</span>
            </div>
            <div class="mp-metric-value mp-mono">
              {{ metrics.total }}<span class="mp-metric-unit">个</span>
            </div>
            <span class="mp-metric-sub">启用 {{ metrics.enabled }} · 停用 {{ metrics.disabled }}</span>
          </div>

          <div class="mp-metric is-cell ap-metric">
            <div class="mp-metric-head">
              <AlertCircle :size="13" class="mp-metric-ic" />
              <span>临期预警</span>
            </div>
            <div class="mp-metric-value mp-mono" :class="{ 'is-warn': metrics.attention > 0 }">
              {{ metrics.attention }}<span class="mp-metric-unit">个</span>
            </div>
            <span class="mp-metric-sub">冷却 {{ metrics.cooling }} · 失效 {{ metrics.expired }}</span>
          </div>

          <div class="mp-metric is-cell ap-metric">
            <div class="mp-metric-head">
              <Activity :size="13" class="mp-metric-ic" />
              <span>今日请求</span>
            </div>
            <div class="mp-metric-value mp-mono" :class="{ 'is-faint': !metrics.sampled }">
              <template v-if="metrics.sampled">
                {{ metrics.requests }}<span class="mp-metric-unit">次</span>
              </template>
              <template v-else>
                —
              </template>
            </div>
            <span class="mp-metric-sub">
              <template v-if="metrics.tokens !== '0'">{{ metrics.tokens }} tokens</template>
              <template v-else>暂无用量采样</template>
              <template v-if="metrics.cache !== null"> · 缓存率 {{ metrics.cache }}%</template>
            </span>
          </div>
        </div>
      </section>

      <div v-if="warning !== null || (health && !health.ok)" class="ap-warn-strip">
        <span class="inline-flex items-center gap-1.5">
          <i class="mp-dot mp-dot-partial" />
          {{ warning ?? `渠道健康检查失败：${health?.message || '上游不可达'}` }}
        </span>
        <Button variant="outline" size="sm" as="a" href="#/settings">
          去设置页开启
        </Button>
      </div>

      <section class="mp-panel mp-panel-col ap-panel">
        <AccountToolbar
          :mode="mode"
          :counts="counts"
          :selected-count="selected.length"
          :search="searchInput"
          :status="status"
          :expiry="expiry"
          :toolbar="adapter?.toolbar ?? []"
          :batch-actions="batchActions"
          :busy-batch="busyBatch"
          :disabled-reason="disabledReason"
          :test-running="isCurrentChannelTesting"
          :test-other-running="isOtherChannelTesting"
          :test-cancelling="testBatch?.cancelled === true"
          :test-progress="testProgress"
          @update:mode="switchMode"
          @update:search="updateSearch"
          @update:status="onStatusFilter"
          @update:expiry="onExpiryFilter"
          @run-toolbar="onRunToolbar"
          @run-batch="onRunBatch"
          @stop-test="stopTestBatch"
          @open-import="importOpen = true"
          @clear-selection="selected = []"
        />

        <AccountTable
          v-if="adapter"
          v-model:selected="selected"
          :accounts="tableAccounts"
          :adapter="adapter ?? null"
          :pending="pending"
          :mode="mode"
          :test-results="testResults"
          @run-action="onRunAction"
          @save="onSaveField"
          @open-drawer="drawerUid = $event.uid"
          @open-policy="openPolicyDialog"
          @open-checkin="openCheckin"
        >
          <template #empty>
            <div class="flex flex-col items-center gap-2 py-6">
              <Boxes :size="20" class="text-[var(--text-faint)]" />
              <span>{{ query.isPending.value ? '正在加载账号…' : '没有匹配的账号' }}</span>
              <span v-if="query.isError.value" class="text-[var(--red)]">{{ query.error.value?.message ?? '未知错误' }}</span>
            </div>
          </template>
        </AccountTable>

        <section v-if="mode === 'logs' && isWorkbuddyChannel" class="border-t border-border bg-muted/20 px-4 py-3" aria-label="签到与活跃历史">
          <div class="mb-2 flex flex-wrap items-center justify-between gap-2">
            <div class="inline-flex items-center gap-1.5 text-xs font-medium text-foreground">
              <History :size="13" aria-hidden="true" />
              <span>签到与活跃历史</span>
              <span class="text-[11px] font-normal text-muted-foreground">（共 {{ activityTotal }} 条）</span>
            </div>
            <div class="flex flex-wrap items-center gap-1.5 text-xs">
              <Select
                :model-value="activityRange"
                :options="ACTIVITY_RANGE_OPTIONS"
                aria-label="历史时间范围"
                @update:model-value="onActivityRange"
              />
              <Select
                :model-value="activityTask"
                :options="ACTIVITY_TASK_OPTIONS"
                aria-label="任务类型"
                @update:model-value="onActivityTask"
              />
              <Select
                :model-value="activityResult"
                :options="ACTIVITY_RESULT_OPTIONS"
                aria-label="执行结果"
                @update:model-value="onActivityResult"
              />
              <Button variant="outline" size="sm" class="h-7 px-2 text-[11px]" :disabled="activityQuery.isFetching.value" @click="activityQuery.refetch()">
                <RefreshCw :size="12" :class="{ 'animate-spin': activityQuery.isFetching.value }" aria-hidden="true" />
                刷新
              </Button>
            </div>
          </div>

          <p v-if="activityQuery.isPending.value" class="py-3 text-xs text-muted-foreground">
            正在加载活动历史…
          </p>
          <p v-else-if="activityQuery.isError.value" class="py-3 text-xs text-destructive">
            读取活动历史失败：{{ activityQuery.error.value?.message ?? '未知错误' }}
          </p>
          <div v-else-if="activityRows.length > 0" class="max-h-48 overflow-auto rounded border border-border/70 bg-card">
            <table class="w-full text-left text-xs">
              <thead>
                <tr class="border-b border-border/60 text-muted-foreground">
                  <th class="px-2.5 py-1.5 font-medium">
                    时间
                  </th>
                  <th class="px-2.5 py-1.5 font-medium">
                    账号
                  </th>
                  <th class="px-2.5 py-1.5 font-medium">
                    任务
                  </th>
                  <th class="px-2.5 py-1.5 font-medium">
                    来源
                  </th>
                  <th class="px-2.5 py-1.5 font-medium">
                    结果
                  </th>
                  <th class="px-2.5 py-1.5 font-medium">
                    说明
                  </th>
                </tr>
              </thead>
              <tbody class="divide-y divide-border/50">
                <tr v-for="(item, index) in activityRows" :key="`${item.ts}-${item.uid}-${index}`">
                  <td class="whitespace-nowrap px-2.5 py-1.5 font-mono text-[11px] text-muted-foreground">
                    {{ item.ts || '—' }}
                  </td>
                  <td class="whitespace-nowrap px-2.5 py-1.5">
                    {{ item.nickname || item.uid || '—' }}
                  </td>
                  <td class="whitespace-nowrap px-2.5 py-1.5">
                    {{ item.task === 'checkin' ? '国内签到' : item.task === 'daily_chat' ? '每日活跃' : (item.task || '—') }}
                  </td>
                  <td class="whitespace-nowrap px-2.5 py-1.5 text-muted-foreground">
                    {{ item.trigger }}
                  </td>
                  <td class="whitespace-nowrap px-2.5 py-1.5" :class="item.ok ? 'text-emerald-600 dark:text-emerald-400' : 'text-destructive'">
                    {{ item.ok ? '成功' : '失败' }}
                  </td>
                  <td class="px-2.5 py-1.5 text-muted-foreground">
                    {{ item.message || '—' }}
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
          <p v-else class="py-3 text-xs text-muted-foreground">
            当前筛选条件下暂无签到或每日活跃历史记录
          </p>
        </section>
        <footer class="mp-footer ap-foot">
          <div class="mp-footer-side ap-foot-left">
            <span>{{ footerLeft }}</span>
            <button v-if="checkinFocus !== null" type="button" class="ap-clear-focus" @click="checkinFocus = null">
              <X :size="11" />
              清除筛选
            </button>
            <template v-if="channelTestBatch && !channelTestBatch.running">
              <span class="ap-foot-sep">·</span>
              <span class="ap-foot-test">
                测试完成：通过 <strong class="is-ok">{{ channelTestBatch.passed }}</strong> · 失败 <strong :class="{ 'is-fail': channelTestBatch.failed > 0 }">{{ channelTestBatch.failed }}</strong>
              </span>
              <button v-if="channelTestBatch.failed > 0" type="button" class="ap-foot-link" @click="retryFailedTests">
                重试失败
              </button>
              <button type="button" class="ap-foot-link is-muted" @click="clearTestSummary(channel)">
                清除
              </button>
            </template>
          </div>
          <div class="mp-footer-side ap-foot-right">
            <span>启用 {{ metrics.enabled }} · 停用 {{ metrics.disabled }}</span>
            <span v-if="query.isError.value" class="mp-footer-alert ap-foot-error" role="alert">
              <CircleAlert :size="11" />
              加载失败
            </span>
            <span v-else-if="query.isPending.value" class="mp-footer-note ap-foot-muted">
              <RefreshCw :size="11" />
              同步中
            </span>
          </div>
        </footer>
      </section>
    </ErrorBoundary>

    <QuotaDrawer
      :open="drawerUid !== null"
      :account="drawerAccount"
      :adapter="adapter ?? null"
      :busy="drawerAccount !== null && isAccountBusy(drawerAccount.channel, drawerAccount.uid)"
      @update:open="value => { if (!value) drawerUid = null }"
      @run-action="onRunAction"
    />

    <PolicyDialog
      :open="policyAccount !== null"
      :account="policyAccount"
      :adapter="adapter ?? null"
      :busy="policyAccount !== null && isAccountBusy(policyAccount.channel, policyAccount.uid)"
      @update:open="value => { if (!value) policyUid = null }"
      @save="onSaveField"
    />

    <ImportDialog
      :open="importOpen"
      :adapter="adapter ?? null"
      @update:open="importOpen = $event"
      @done="message => { toast.success(message); refreshNow() }"
    />
  </div>
</template>

<style scoped src="./accounts.css"></style>
