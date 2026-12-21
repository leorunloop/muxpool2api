import type { ActionSpec } from '@/features/accounts/actions'
import type { ExpiryFilter } from '@/features/accounts/shared/expiry'
import type { ChannelTab } from '@/features/accounts/types'
import type { ChannelId } from '@/types/api'
import { debounce } from 'es-toolkit'
import { computed, reactive, ref, watch } from 'vue'
import { useAccountActions } from '@/composables/useAccountActions'
import { useChannelAccounts } from '@/composables/useChannelAccounts'
import { CHANNEL_ADAPTERS } from '@/features/accounts/adapters/registry'
import { cooldownItems, usageMeta } from '@/features/accounts/shared/display'
import { filterByExpiry } from '@/features/accounts/shared/expiry'
import { formatCredits, formatNumber } from '@/lib/format'
import { useTopbarStore } from '@/stores/topbar'

export type SubMode = 'list' | 'disabled' | 'logs'

export function useAccountsData() {
  const topbar = useTopbarStore()

  const channel = ref<ChannelId>(CHANNEL_ADAPTERS[0]!.id)
  const { adapter, query, accounts, summary, disabledReason, health } = useChannelAccounts(channel)
  const {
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
  } = useAccountActions()

  const mode = ref<SubMode>('list')
  const searchInput = ref('')
  const search = ref('')
  const updateSearch = debounce((value: string) => {
    search.value = value.trim().toLowerCase()
  }, 250)
  watch(searchInput, value => updateSearch(value))

  const status = ref<'all' | 'enabled' | 'disabled'>('all')
  const expiry = ref<ExpiryFilter>('all')
  const selected = ref<string[]>([])
  const drawerUid = ref<string | null>(null)
  const importOpen = ref(false)
  const checkinFocus = ref<string | null>(null)

  /** 渠道 Tab 的计数缓存：只有访问过的渠道才有数字，避免为了角标轮询 5 个接口 */
  const tabStats = reactive<Partial<Record<ChannelId, { count: number, reason: string | null }>>>({})

  watch([
    () => accounts.value.length,
    disabledReason,
  ], () => {
    tabStats[channel.value] = { count: accounts.value.length, reason: disabledReason.value }
  }, { immediate: true })

  const TAB_LABELS: Partial<Record<ChannelId, string>> = {
    'workbuddy-cn': '国内版',
    'workbuddy-intl': '国际版',
  }

  const tabs = computed<ChannelTab[]>(() => CHANNEL_ADAPTERS.map(item => ({
    id: item.id,
    label: TAB_LABELS[item.id] ?? item.shortLabel,
    count: tabStats[item.id]?.count ?? 0,
    disabledReason: tabStats[item.id]?.reason ?? null,
  })))

  const filtered = computed(() => {
    const keyword = search.value
    const matched = keyword
      ? accounts.value.filter((account) => {
          const haystack = [
            account.label,
            account.uid,
            account.note,
            account.plan,
            account.email,
          ]
            .filter(Boolean)
            .join(' ')
            .toLowerCase()
          return haystack.includes(keyword)
        })
      : accounts.value
    const byStatus = status.value === 'all'
      ? matched
      : matched.filter(account => (status.value === 'enabled'
          ? account.enabled
          : !account.enabled))
    return filterByExpiry(byStatus, [expiry.value])
  })

  const disabledRows = computed(() => accounts.value.filter(account => account.status === 'disabled'
    || (account.cooldownSeconds ?? 0) > 0
    || cooldownItems(account).length > 0))

  const logRows = computed(() => accounts.value.filter(account => account.checkedInToday !== null
    || Boolean(account.extra.checkinDate)
    || Boolean(account.extra.lastCheckin)))

  const focusedLogs = computed(() => {
    if (checkinFocus.value === null)
      return accounts.value
    return accounts.value.filter(account => account.uid === checkinFocus.value)
  })

  const counts = computed(() => ({
    list: accounts.value.length,
    disabled: disabledRows.value.length,
    logs: logRows.value.length,
  }))

  const tableAccounts = computed(() => {
    if (mode.value === 'list')
      return filtered.value
    if (mode.value === 'disabled')
      return disabledRows.value
    return focusedLogs.value
  })

  const drawerAccount = computed(() => accounts.value.find(item => item.uid === drawerUid.value) ?? null)
  const BATCH_ACTION_ORDER = ['test', 'enable', 'disable', 'delete'] as const
  const batchActions = computed<ActionSpec[]>(() => {
    const list = adapter.value?.actions ?? []
    return BATCH_ACTION_ORDER
      .map(id => list.find(action => action.id === id))
      .filter((item): item is ActionSpec => item !== undefined)
  })

  const metrics = computed(() => {
    const data = summary.value
    const requests = accounts.value.reduce((total, account) => total + (usageMeta(account).requests ?? 0), 0)
    const tokens = accounts.value.reduce((total, account) => total + (usageMeta(account).tokens ?? 0), 0)
    const cacheSamples = accounts.value.map(account => usageMeta(account).cachePct).filter((value): value is number => value !== null)
    const cache = cacheSamples.length
      ? Math.round(cacheSamples.reduce((total, value) => total + value, 0) / cacheSamples.length)
      : null
    const limitNum = data?.quotaLimit ?? 0
    const remainNum = data?.quotaRemain ?? 0
    const remainPct = limitNum > 0
      ? Math.round((remainNum / limitNum) * 100)
      : 0
    return {
      remain: formatCredits(remainNum),
      limit: formatCredits(limitNum),
      remainPct,
      total: data?.total ?? 0,
      enabled: data?.enabled ?? 0,
      disabled: (data?.total ?? 0) - (data?.enabled ?? 0),
      attention: data?.attention ?? 0,
      cooling: data?.cooling ?? 0,
      expired: data?.expired ?? 0,
      requests,
      tokens: formatNumber(tokens),
      cache,
      sampled: requests > 0 || tokens > 0 || cache !== null,
    }
  })

  const warning = computed<string | null>(() => {
    if (disabledReason.value !== null && disabledReason.value !== '')
      return disabledReason.value
    if (health.value?.ok === false) {
      const message = health.value.message ?? ''
      return `渠道健康检查失败：${message !== ''
        ? message
        : '上游不可达'}`
    }
    return null
  })

  const footerLeft = computed(() => {
    if (checkinFocus.value !== null) {
      const account = accounts.value.find(item => item.uid === checkinFocus.value)
      return `仅显示 ${account?.label ?? checkinFocus.value} 的签到`
    }
    if (mode.value === 'list')
      return `共 ${filtered.value.length} / ${accounts.value.length} 条账号`
    return `共 ${tableAccounts.value.length} 条记录`
  })
  return {
    topbar,
    channel,
    adapter,
    query,
    accounts,
    summary,
    disabledReason,
    health,
    mode,
    searchInput,
    search,
    updateSearch,
    status,
    expiry,
    selected,
    drawerUid,
    importOpen,
    checkinFocus,
    tabStats,
    tabs,
    filtered,
    disabledRows,
    logRows,
    focusedLogs,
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
  }
}
