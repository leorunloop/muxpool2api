import type { IntlDailyChatAccount, ProxySlot, SchedulerStatus, TaskAccountOption, TaskGrowthSummary, TaskRow, TasksSnapshot } from '@/features/tasks/types'
import { useQuery } from '@tanstack/vue-query'
import { computed, ref, watch } from 'vue'
import { fetchIntlDailyChatAccounts, fetchProxySlots, fetchScheduler, fetchTasks } from '@/api/modules/tasks'
import { queryKeys } from '@/api/queryKeys'
import { normalizeIntlDailyChatAccounts, normalizeProxySlots, normalizeScheduler, normalizeTasksSnapshot } from '@/features/tasks/normalize'
import { readHashQuery } from '@/lib/hashQuery'

export type ViewTab = 'tasks' | 'slots' | 'daily'
export type StateFilter = 'all' | 'enabled' | 'disabled'
export type GrowthFilter = 'all' | 'pending' | 'done'

/**
 * 任务页的数据层：查询、派生状态与筛选全部收敛在这里，
 * 视图只保留调度器/成长福利/打卡这些「动作」逻辑，避免单文件继续膨胀。
 */
export function useTasksData() {
// ------------------------------------------------------------------ 查询
  const uidInput = ref('')
  const uid = ref('')
  let uidTimer: ReturnType<typeof setTimeout> | null = null

  function clearUidTimer(): void {
    if (uidTimer !== null) {
      clearTimeout(uidTimer)
      uidTimer = null
    }
  }

  watch(uidInput, (value) => {
    clearUidTimer()
    const next = value.trim()
    if (next === '') {
    // 清空立即生效，避免还要等 200ms 才回到默认账号
      uid.value = ''
      return
    }
    uidTimer = setTimeout(() => {
      uid.value = next
      uidTimer = null
    }, 200)
  })

  type ViewTab = 'tasks' | 'slots' | 'daily'
  function initialTab(): ViewTab {
    const value = readHashQuery('tab')
    return value === 'tasks' || value === 'slots' || value === 'daily'
      ? value
      : 'tasks'
  }
  const tab = ref<ViewTab>(initialTab())

  const tasksQuery = useQuery({
    queryKey: computed(() => [...queryKeys.tasks.all, uid.value]),
    queryFn: async () => normalizeTasksSnapshot(await fetchTasks(uid.value)),
  })

  /** 国际每日打卡：只在「每日打卡」Tab 可见时才拉，避免每次进任务页都多两跳。 */
  const dailyQuery = useQuery({
    queryKey: queryKeys.tasks.dailyChatAccounts,
    queryFn: async () => normalizeIntlDailyChatAccounts(await fetchIntlDailyChatAccounts()),
    enabled: computed(() => tab.value === 'daily'),
  })

  const schedulerQuery = useQuery({
    queryKey: queryKeys.tasks.scheduler,
    queryFn: async () => normalizeScheduler(await fetchScheduler()),
  })

  const slotsQuery = useQuery({
    queryKey: queryKeys.proxySlots,
    queryFn: async () => normalizeProxySlots(await fetchProxySlots()),
  })

  const snapshot = computed<TasksSnapshot | null>(() => tasksQuery.data.value ?? null)
  const tasks = computed<TaskRow[]>(() => snapshot.value?.tasks ?? [])
  const growth = computed<TaskGrowthSummary | null>(() => snapshot.value?.summary ?? null)
  const taskAccounts = computed<TaskAccountOption[]>(() => snapshot.value?.accounts ?? [])
  const tasksMessage = computed(() => snapshot.value?.message ?? '')
  const scheduler = computed<SchedulerStatus | null>(() => schedulerQuery.data.value ?? null)
  const slots = computed<ProxySlot[]>(() => slotsQuery.data.value ?? [])

  const dailyAccounts = computed<IntlDailyChatAccount[]>(() => dailyQuery.data.value ?? [])
  const dailyBusyUids = ref<string[]>([])
  const dailyRunning = ref(false)

  const busy = computed(() =>
    tasksQuery.isFetching.value
    || schedulerQuery.isFetching.value
    || slotsQuery.isFetching.value
    || dailyQuery.isFetching.value,
  )

  function refreshAll(): void {
    const jobs: Promise<unknown>[] = [
      tasksQuery.refetch(),
      schedulerQuery.refetch(),
      slotsQuery.refetch(),
    ]
    if (tab.value === 'daily')
      jobs.push(dailyQuery.refetch())
    void Promise.all(jobs)
  }

  // ------------------------------------------------------------------ 指标
  const isGrowthTasks = computed(() =>
    tasks.value.some(task => task.target > 0 || task.status !== '' || task.rewardCredit > 0 || task.rewardEnergy > 0),
  )
  const enabledTasks = computed(() => tasks.value.filter(task => task.enabled).length)
  const completedTasks = computed(() => tasks.value.filter(task => task.status.toLowerCase() === 'claimed').length)
  const pendingTasks = computed(() => tasks.value.length - completedTasks.value)
  const enabledSlots = computed(() => slots.value.filter(slot => slot.enabled).length)
  const totalBound = computed(() => slots.value.reduce((sum, slot) => sum + slot.bound, 0))
  const testedCount = computed(() => slots.value.filter(slot => slot.connected !== null).length)
  const connectedCount = computed(() => slots.value.filter(slot => slot.connected === true).length)

  const selectedAccount = computed(() => taskAccounts.value.find(item => item.uid === uid.value) ?? null)
  const taskScope = computed(() => {
    if (uid.value === '')
      return '默认账号'
    const nickname = selectedAccount.value?.nickname ?? ''
    return nickname === ''
      ? `UID: ${uid.value}`
      : nickname
  })

  // ------------------------------------------------------------------ 筛选
  const taskFilter = ref<StateFilter>('all')
  const growthFilter = ref<GrowthFilter>('all')
  const slotFilter = ref<StateFilter>('all')
  const slotKeyword = ref('')

  function matchFilter(enabled: boolean, filter: StateFilter): boolean {
    if (filter === 'enabled')
      return enabled
    if (filter === 'disabled')
      return !enabled
    return true
  }

  const filteredTasks = computed(() => {
    if (isGrowthTasks.value) {
      if (growthFilter.value === 'done')
        return tasks.value.filter(task => task.status.toLowerCase() === 'claimed')
      if (growthFilter.value === 'pending')
        return tasks.value.filter(task => task.status.toLowerCase() !== 'claimed')
      return tasks.value
    }
    return tasks.value.filter(task => matchFilter(task.enabled, taskFilter.value))
  })
  const filteredSlots = computed(() => slots.value.filter((slot) => {
    if (!matchFilter(slot.enabled, slotFilter.value))
      return false
    const keyword = slotKeyword.value.trim().toLowerCase()
    if (keyword === '')
      return true
    return `${slot.name} ${slot.url}`.toLowerCase().includes(keyword)
  }))

  const disabledTasks = computed(() => tasks.value.length - enabledTasks.value)

  return {
    uidInput,
    uid,
    tab,
    tasksQuery,
    dailyQuery,
    schedulerQuery,
    slotsQuery,
    snapshot,
    tasks,
    growth,
    taskAccounts,
    tasksMessage,
    scheduler,
    slots,
    dailyAccounts,
    dailyBusyUids,
    dailyRunning,
    busy,
    refreshAll,
    isGrowthTasks,
    enabledTasks,
    completedTasks,
    pendingTasks,
    enabledSlots,
    totalBound,
    testedCount,
    connectedCount,
    selectedAccount,
    taskScope,
    taskFilter,
    growthFilter,
    slotFilter,
    slotKeyword,
    filteredTasks,
    filteredSlots,
    disabledTasks,
    clearUidTimer,
  }
}
