import type { RealmPayload, RecentRow } from './types'
import { keepPreviousData, useQuery } from '@tanstack/vue-query'
import { computed, ref, watch } from 'vue'
import { fetchSettingsOverview } from '@/api/modules/settings'
import { queryKeys } from '@/api/queryKeys'
import { useHealthMonitor } from '@/composables/useHealthMonitor'
import {
  fetchAccountRows,
  fetchChannelOverview,
  fetchRealm,
  fetchRecentRequests,
  fetchSchedulerState,
  fetchUsagePerf,
  fetchUsageSummary,
  isChannelRealm,
  refreshRealmCredits,
  setSchedulerEnabled,
  triggerSchedulerNow,
  updateRealm,
} from './api'
import { buildCurrentModel, buildRealmViews, REALM_META } from './model'

export const OVERVIEW_INTERVAL = 5000
export const RECENT_LIMITS = [10, 20, 50, 100] as const

function safeNumber(value: unknown): number {
  const parsed = typeof value === 'number'
    ? value
    : Number(value)
  return Number.isFinite(parsed)
    ? parsed
    : 0
}

/** 总览的数据编排：一处串起后端 6 个只读接口 + 2 个动作，页面只消费模型。 */
export function useOverview() {
  const health = useHealthMonitor()

  const realmQuery = useQuery<RealmPayload>({
    queryKey: queryKeys.realm,
    queryFn: fetchRealm,
    refetchInterval: 15_000,
  })

  const accountsQuery = useQuery({
    queryKey: queryKeys.overview.accounts,
    queryFn: fetchAccountRows,
    refetchInterval: OVERVIEW_INTERVAL,
  })

  const settingsQuery = useQuery({
    queryKey: queryKeys.settings.overview,
    queryFn: fetchSettingsOverview,
    staleTime: 60_000,
  })

  const pinned = ref(false)
  const activeRealm = ref('cn')

  watch(
    () => realmQuery.data.value?.current,
    (current) => {
      if (typeof current === 'string' && current !== '' && (!pinned.value || activeRealm.value === '')) {
        activeRealm.value = current
      }
    },
    { immediate: true },
  )

  const realmLabels = computed(() => buildRealmViews({
    options: realmQuery.data.value?.options,
    accounts: accountsQuery.data.value,
    health: health.health.value as Record<string, unknown> | null | undefined,
  }))

  const activeMeta = computed(() => REALM_META[activeRealm.value] ?? REALM_META.cn!)

  function setRealm(realmId: string): void {
    pinned.value = true
    activeRealm.value = realmId
  }

  const defaultRealm = computed(() => realmQuery.data.value?.current ?? activeRealm.value)

  /**
   * 切换默认出口：POST /realm 后以后端 current 为准。
   * 只改“默认”，不强制跳视图——用户可能正停在渠道 A 查历史。
   */
  async function setDefaultRealm(realmId: string): Promise<string> {
    const result = await updateRealm(realmId)
    await realmQuery.refetch()
    return result.current ?? realmId
  }

  const recentPage = ref(1)
  const recentLimit = ref<number>(20)

  watch(activeRealm, () => {
    recentPage.value = 1
  })
  watch(recentLimit, () => {
    recentPage.value = 1
  })

  const usageQuery = useQuery({
    queryKey: computed(() => queryKeys.overview.usage(activeRealm.value)),
    queryFn: async () => fetchUsageSummary(activeRealm.value),
    refetchInterval: OVERVIEW_INTERVAL,
    placeholderData: keepPreviousData,
  })

  const perfQuery = useQuery({
    queryKey: computed(() => queryKeys.overview.perf(activeRealm.value)),
    queryFn: async () => fetchUsagePerf(activeRealm.value),
    refetchInterval: OVERVIEW_INTERVAL,
    placeholderData: keepPreviousData,
  })

  const channelQuery = useQuery({
    queryKey: computed(() => queryKeys.overview.channel(activeRealm.value)),
    queryFn: async () => fetchChannelOverview(activeRealm.value as Parameters<typeof fetchChannelOverview>[0]),
    enabled: computed(() => isChannelRealm(activeRealm.value)),
    refetchInterval: OVERVIEW_INTERVAL,
    placeholderData: keepPreviousData,
  })

  const recentQuery = useQuery({
    queryKey: computed(() => queryKeys.overview.recent(activeRealm.value, recentPage.value, recentLimit.value)),
    queryFn: async () => fetchRecentRequests({
      realm: activeRealm.value,
      page: recentPage.value,
      limit: recentLimit.value,
    }),
    refetchInterval: OVERVIEW_INTERVAL,
    placeholderData: keepPreviousData,
  })

  const schedulerQuery = useQuery({
    queryKey: queryKeys.overview.scheduler,
    queryFn: fetchSchedulerState,
    refetchInterval: 30_000,
  })

  const current = computed(() => buildCurrentModel({
    realm: activeRealm.value,
    accounts: accountsQuery.data.value,
    health: health.health.value,
    usage: usageQuery.data.value,
    perf: perfQuery.data.value,
    channel: channelQuery.data.value,
    keyCount: settingsQuery.data.value?.keyCount,
  }))

  const realmTabList = computed(() => realmLabels.value)
  const activeView = computed(() => realmTabList.value.find(view => view.id === activeRealm.value))

  const recentRows = computed<RecentRow[]>(() => recentQuery.data.value?.rows ?? [])
  const recentTotal = computed(() => safeNumber(recentQuery.data.value?.total))
  const recentTotalPages = computed(() => Math.max(1, safeNumber(recentQuery.data.value?.total_pages)))
  const recentPageSafe = computed(() => Math.min(Math.max(1, recentPage.value), recentTotalPages.value))

  watch(recentTotalPages, (max) => {
    if (recentPage.value > max) {
      recentPage.value = max
    }
  })

  const refreshing = ref(false)
  async function refreshAll(options: { syncUpstream?: boolean } = {}): Promise<void> {
    if (refreshing.value) {
      return
    }
    refreshing.value = true
    let upstreamError: unknown = null
    try {
      if (options.syncUpstream) {
        try {
          await refreshRealmCredits(activeRealm.value)
        }
        catch (error) {
          upstreamError = error
        }
      }
      const tasks: Array<Promise<unknown>> = [
        health.refetch(),
        realmQuery.refetch(),
        accountsQuery.refetch(),
        settingsQuery.refetch(),
        usageQuery.refetch(),
        perfQuery.refetch(),
        recentQuery.refetch(),
        schedulerQuery.refetch(),
      ]
      if (isChannelRealm(activeRealm.value)) {
        tasks.push(channelQuery.refetch())
      }
      await Promise.all(tasks)
      if (upstreamError !== null) {
        throw upstreamError
      }
    }
    finally {
      refreshing.value = false
    }
  }

  const schedulerBusy = ref(false)
  async function runSchedulerNow(): Promise<void> {
    if (schedulerBusy.value) {
      return
    }
    schedulerBusy.value = true
    try {
      await triggerSchedulerNow()
      await schedulerQuery.refetch()
      await refreshAll()
    }
    finally {
      schedulerBusy.value = false
    }
  }

  async function toggleScheduler(next: boolean): Promise<boolean> {
    if (schedulerBusy.value) {
      return schedulerQuery.data.value?.enabled !== false
    }
    schedulerBusy.value = true
    try {
      const result = await setSchedulerEnabled(next)
      const refreshed = await schedulerQuery.refetch()
      if (typeof result?.enabled === 'boolean') {
        return result.enabled
      }
      return refreshed.data?.enabled !== false
    }
    finally {
      schedulerBusy.value = false
    }
  }

  return {
    health,
    realmQuery,
    accountsQuery,
    settingsQuery,
    activeRealm,
    defaultRealm,
    activeMeta,
    activeView,
    realmLabels,
    setRealm,
    setDefaultRealm,
    recentPage: recentPageSafe,
    setRecentPage(value: number) {
      recentPage.value = Math.min(recentTotalPages.value, Math.max(1, value))
    },
    recentLimit,
    setRecentLimit(value: number) {
      recentLimit.value = value
    },
    totalPages: recentTotalPages,
    total: recentTotal,
    rows: recentRows,
    recentQuery,
    usageQuery,
    perfQuery,
    schedulerQuery,
    schedulerEnabled: computed(() => schedulerQuery.data.value?.enabled !== false),
    current,
    refreshing,
    refreshAll,
    schedulerBusy,
    runSchedulerNow,
    toggleScheduler,
  }
}
