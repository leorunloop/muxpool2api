import type { Ref } from 'vue'
import type { IntlDailyChatAccount, ProxySlot, SchedulerStatus, TaskRow, TasksSnapshot } from '@/features/tasks/types'
import { useMutation } from '@tanstack/vue-query'
import { computed, ref } from 'vue'
import { toast } from 'vue-sonner'
import { claimTask, discoverProxySlots, runCatTravel, runDailyChat, runDailyChatWeb, runStreakBonus, runTask, saveProxySlots, testProxySlot, toggleScheduler, triggerScheduler } from '@/api/modules/tasks'
import { queryKeys } from '@/api/queryKeys'
import { confirm } from '@/components/common/confirm-dialog/useConfirm'
import { pendingDailyChatUids } from '@/features/tasks/normalize'
import { dayjs } from '@/lib/format'

interface TasksActionContext {
  run: (key: string, action: () => Promise<void>) => Promise<void>
  queryClient: ReturnType<typeof import('@tanstack/vue-query').useQueryClient> | {
    invalidateQueries: (options: { queryKey: readonly unknown[] }) => Promise<void>
  }
  uid: Ref<string>
  snapshot: Ref<TasksSnapshot | null>
  scheduler: Ref<SchedulerStatus | null>
  slots: Ref<ProxySlot[]>
  dailyAccounts: Ref<IntlDailyChatAccount[]>
  dailyBusyUids: Ref<string[]>
  dailyRunning: Ref<boolean>
}

/** 后端 msg 可能缺失或为空串，统一回退到本地文案。 */
function replyText(value: string | undefined, fallback: string): string {
  return value !== undefined && value !== ''
    ? value
    : fallback
}

/** 任务页的动作层：调度器、成长福利、每日打卡与代理槽位。 */
export function useTasksActions(ctx: TasksActionContext) {
  const { run, queryClient, uid, snapshot, scheduler, slots, dailyAccounts, dailyBusyUids, dailyRunning } = ctx
  // ------------------------------------------------------------------ 调度器
  const toggleMutation = useMutation({
    mutationFn: async (enabled: boolean) => toggleScheduler(enabled),
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: queryKeys.tasks.scheduler })
      toast.success('调度器状态已更新')
    },
    onError: error => toast.error(error instanceof Error
      ? error.message
      : '切换失败'),
  })

  const triggerMutation = useMutation({
    mutationFn: async () => triggerScheduler(),
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: queryKeys.tasks.all })
      await queryClient.invalidateQueries({ queryKey: queryKeys.tasks.scheduler })
      toast.success('已触发一轮调度')
    },
    onError: error => toast.error(error instanceof Error
      ? error.message
      : '触发失败'),
  })

  async function executeScheduler(): Promise<void> {
    await run('scheduler', async () => {
      try {
        await triggerMutation.mutateAsync()
      }
      catch {
      // onError 已提示
      }
    })
  }

  function toggleSchedulerState(): void {
    if (toggleMutation.isPending.value)
      return
    toggleMutation.mutate(!(scheduler.value?.enabled ?? false))
  }

  interface TaskActionReply {
    ok?: boolean
    msg?: string
    credit?: number
    credit_added?: number
    accounts_count?: number
  }

  interface DailyChatResultItem {
    ok?: boolean
    msg?: string
    error?: string
  }

  function asActionReply(value: unknown): TaskActionReply {
    return typeof value === 'object' && value !== null && !Array.isArray(value)
      ? value
      : {}
  }

  async function executeTask(task: TaskRow): Promise<void> {
    await run(`task:${task.id}`, async () => {
      try {
        const reply = asActionReply(await runTask(task.id, uid.value))
        await queryClient.invalidateQueries({ queryKey: queryKeys.tasks.all })
        if (reply.ok === false) {
          toast.error(replyText(reply.msg, `${task.label} 执行失败`))
          return
        }
        toast.success(`${task.label} 已执行`)
      }
      catch (error) {
        toast.error(error instanceof Error
          ? error.message
          : '执行失败')
      }
    })
  }

  // ------------------------------------------------------------------ 成长福利
  const claimMutation = useMutation({
    mutationFn: async (task: TaskRow) => {
      const targetUid = uid.value !== ''
        ? uid.value
        : (snapshot.value?.accountUid ?? '')
      if (targetUid === '')
        throw new Error('请先选择一个国内版账号')
      return claimTask({
        uid: targetUid,
        code: task.code !== undefined && task.code !== ''
          ? task.code
          : task.id,
      })
    },
    onSuccess: async (raw) => {
      const reply = asActionReply(raw)
      if (reply.ok === false) {
        toast.error(replyText(reply.msg, '领取失败'))
        return
      }
      await queryClient.invalidateQueries({ queryKey: queryKeys.tasks.all })
      const credit = Number(reply.credit ?? 0)
      toast.success(credit > 0
        ? `奖励已领取：+${credit} 积分`
        : (replyText(reply.msg, '奖励已领取')))
    },
    onError: error => toast.error(error instanceof Error
      ? error.message
      : '领取失败'),
  })

  const travelMutation = useMutation({
    mutationFn: async () => runCatTravel(uid.value),
    onSuccess: async (raw) => {
      const reply = asActionReply(raw)
      if (reply.ok === false) {
        toast.error(replyText(reply.msg, '猫猫旅行处理失败'))
        return
      }
      await queryClient.invalidateQueries({ queryKey: queryKeys.tasks.all })
      toast.success(replyText(reply.msg, '猫猫旅行已处理'))
    },
    onError: error => toast.error(error instanceof Error
      ? error.message
      : '处理猫猫旅行失败'),
  })

  const streakMutation = useMutation({
    mutationFn: async () => runStreakBonus(uid.value),
    onSuccess: async (raw) => {
      const reply = asActionReply(raw)
      if (reply.ok === false) {
        toast.error(replyText(reply.msg, '连签福利处理失败'))
        return
      }
      await queryClient.invalidateQueries({ queryKey: queryKeys.tasks.all })
      toast.success(replyText(reply.msg, '连签福利已处理'))
    },
    onError: error => toast.error(error instanceof Error
      ? error.message
      : '连签福利处理失败'),
  })

  const growthRunMutation = useMutation({
    mutationFn: async () => runTask('', uid.value),
    onSuccess: async (raw) => {
      const reply = asActionReply(raw)
      if (reply.ok === false) {
        toast.error(replyText(reply.msg, '成长任务执行失败'))
        return
      }
      await queryClient.invalidateQueries({ queryKey: queryKeys.tasks.all })
      const added = Number(reply.credit_added ?? 0)
      const count = Number(reply.accounts_count ?? 0)
      if (added > 0) {
        toast.success(`成长任务执行完成：+${added} 积分`)
      }
      else if (count > 1) {
        toast.success(`已为 ${count} 个国内账号执行成长任务`)
      }
      else {
        toast.success('成长任务已执行')
      }
    },
    onError: error => toast.error(error instanceof Error
      ? error.message
      : '成长任务执行失败'),
  })

  const growthBusy = computed(() =>
    claimMutation.isPending.value
    || travelMutation.isPending.value
    || streakMutation.isPending.value
    || growthRunMutation.isPending.value,
  )

  async function executeGrowthAll(): Promise<void> {
    if (growthRunMutation.isPending.value)
      return
    growthRunMutation.mutate()
  }

  async function executeClaim(task: TaskRow): Promise<void> {
    await run(`claim:${task.code || task.id}`, async () => {
      try {
        await claimMutation.mutateAsync(task)
      }
      catch {
      // onError 已提示
      }
    })
  }

  async function executeTravel(): Promise<void> {
    if (travelMutation.isPending.value)
      return
    travelMutation.mutate()
  }

  async function executeStreak(): Promise<void> {
    if (streakMutation.isPending.value)
      return
    streakMutation.mutate()
  }

  // ------------------------------------------------------------------ 国际每日打卡
  const dailyChatMutation = useMutation({
    mutationFn: async (payload: { uid?: string, uids?: string[], web?: boolean }) => payload.web
      ? runDailyChatWeb(payload.uid)
      : runDailyChat(payload.uid !== undefined
          ? { uid: payload.uid }
          : Array.isArray(payload.uids)
            ? { uids: payload.uids }
            : {}),
    onSuccess: async (raw) => {
      await queryClient.invalidateQueries({ queryKey: queryKeys.tasks.dailyChatAccounts })
      const list = Array.isArray((raw as { results?: unknown } | undefined)?.results)
        ? (raw as { results: DailyChatResultItem[] }).results
        : []
      if (list.length === 0) {
        toast.success('每日打卡已执行')
        return
      }
      const okCount = list.filter(item => item.ok === true).length
      const failCount = list.length - okCount
      if (failCount === 0) {
        toast.success(`每日打卡完成：${okCount} 个账号成功`)
      }
      else if (okCount === 0) {
        const firstError = list.find(item => (item.error ?? '') !== '' || (item.msg ?? '') !== '')
        toast.error(replyText(firstError?.error, replyText(firstError?.msg, `每日打卡失败：${failCount} 个账号未通过`)))
      }
      else {
        toast.warning(`每日打卡完成：成功 ${okCount} 个，失败 ${failCount} 个`)
      }
    },
    onError: error => toast.error(error instanceof Error
      ? error.message
      : '每日打卡失败'),
  })

  async function runDailyOne(account: IntlDailyChatAccount, web = false): Promise<void> {
    dailyBusyUids.value = [...dailyBusyUids.value, account.uid]
    try {
      await dailyChatMutation.mutateAsync({ uid: account.uid, web })
    }
    catch {
    // onError 已提示
    }
    finally {
      dailyBusyUids.value = dailyBusyUids.value.filter(item => item !== account.uid)
    }
  }

  async function runDailyAll(): Promise<void> {
    if (dailyRunning.value || dailyAccounts.value.length === 0)
      return
    const pending = pendingDailyChatUids(dailyAccounts.value)
    if (pending.length === 0) {
      toast.info('今日启用任务的国际账号均已完成打卡')
      return
    }
    const ok = await confirm({
      title: `为 ${pending.length} 个待打卡国际账号执行每日打卡？`,
      description: '仅对今日未打卡且开启任务参与的账号发送精确名单，不会重复执行已打卡账号。',
      confirmText: '开始打卡',
    })
    if (!ok)
      return
    dailyRunning.value = true
    try {
      await dailyChatMutation.mutateAsync({ uids: pending })
    }
    catch {
    // onError 已提示
    }
    finally {
      dailyRunning.value = false
    }
  }

  // ------------------------------------------------------------------ 槽位
  const slotOpen = ref(false)
  const editingSlot = ref<ProxySlot | null>(null)

  function openSlot(slot?: ProxySlot): void {
    editingSlot.value = slot ?? null
    slotOpen.value = true
  }

  function toPayload(items: ProxySlot[]) {
    return items.map(item => ({
      id: item.id,
      name: item.name,
      url: item.url,
      enabled: item.enabled,
    }))
  }

  const saveSlotMutation = useMutation({
    mutationFn: async (value: { name: string, url: string, enabled: boolean }) => {
      const next = [...slots.value]
      const id = editingSlot.value?.id ?? `slot-${dayjs().valueOf()}`
      const input = {
        id,
        name: value.name.trim(),
        url: value.url.trim(),
        enabled: value.enabled,
      }
      if (editingSlot.value === null) {
        next.push({
          ...input,
          bound: 0,
          label: input.name,
          connected: null,
        })
      }
      else {
        const index = next.findIndex(item => item.id === id)
        if (index >= 0) {
          next[index] = {
            ...next[index]!,
            ...input,
          }
        }
      }
      return saveProxySlots(toPayload(next))
    },
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: queryKeys.proxySlots })
      slotOpen.value = false
      toast.success(editingSlot.value ? '槽位已更新' : '槽位已新增')
    },
    onError: error => toast.error(error instanceof Error
      ? error.message
      : '保存失败'),
  })

  function submitSlot(value: { name: string, url: string, enabled: boolean }): void {
    saveSlotMutation.mutate(value)
  }

  const testMutation = useMutation({
    mutationFn: async (id: string) => testProxySlot(id),
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: queryKeys.proxySlots })
      toast.success('连通性已回写')
    },
    onError: error => toast.error(error instanceof Error
      ? error.message
      : '测试失败'),
  })

  const discoverMutation = useMutation({
    mutationFn: async () => discoverProxySlots(),
    onSuccess: async (candidates) => {
      const reachable = candidates.filter(item => item.reachable)
      if (reachable.length === 0) {
        toast.info('未扫描到可连通的本地代理端口')
        return
      }
      const existingUrls = new Set(slots.value.map(slot => slot.url.trim().toLowerCase()))
      const fresh = reachable.filter(item => !existingUrls.has(item.url.trim().toLowerCase()))
      if (fresh.length === 0) {
        toast.info(`发现 ${reachable.length} 个可用代理，均已在槽位列表中`)
        return
      }
      const baseStamp = dayjs().valueOf()
      const merged = [
        ...toPayload(slots.value),
        ...fresh.map((item, idx) => ({
          id: `slot-${baseStamp + idx}`,
          name: (() => {
            const trimmed = (item.name ?? '').trim()
            if (trimmed !== '')
              return trimmed
            const region = [item.country, item.ip_type].filter(part => part !== undefined && part !== '').join(' ')
            return region !== ''
              ? region
              : item.url.replace(/^https?:\/\//, '')
          })(),
          url: item.url,
          enabled: true,
        })),
      ]
      await saveProxySlots(merged)
      await queryClient.invalidateQueries({ queryKey: queryKeys.proxySlots })
      toast.success(`已自动发现并添加 ${fresh.length} 个代理槽位`)
    },
    onError: error => toast.error(error instanceof Error
      ? error.message
      : '自动发现代理失败'),
  })

  async function testSlot(slot: ProxySlot): Promise<void> {
  // 行级锁：只锁当前槽位，其它槽位可以并行测试
    await run(`test:${slot.id}`, async () => {
      try {
        await testMutation.mutateAsync(slot.id)
      }
      catch {
      // onError 已提示
      }
    })
  }

  async function removeSlot(slot: ProxySlot): Promise<void> {
    const ok = await confirm({
      title: `删除代理槽位「${slot.name}」？`,
      description: slot.bound > 0
        ? `该槽位仍绑定 ${slot.bound} 个账号，删除后这些账号会变为直连。`
        : '删除后不可撤销。',
      danger: true,
      confirmText: '删除',
    })
    if (!ok)
      return
    await run(`slot:${slot.id}`, async () => {
      try {
        await saveProxySlots(toPayload(slots.value.filter(item => item.id !== slot.id)))
        await queryClient.invalidateQueries({ queryKey: queryKeys.proxySlots })
        toast.success('槽位已删除')
      }
      catch (error) {
        toast.error(error instanceof Error
          ? error.message
          : '删除失败')
      }
    })
  }

  function errorText(error: unknown): string {
    return error instanceof Error
      ? error.message
      : '未知错误'
  }

  return {
    toggleMutation,
    triggerMutation,
    executeScheduler,
    toggleSchedulerState,
    executeTask,
    claimMutation,
    travelMutation,
    streakMutation,
    growthBusy,
    executeGrowthAll,
    executeClaim,
    executeTravel,
    executeStreak,
    dailyChatMutation,
    runDailyOne,
    runDailyAll,
    slotOpen,
    editingSlot,
    openSlot,
    saveSlotMutation,
    submitSlot,
    testMutation,
    discoverMutation,
    testSlot,
    removeSlot,
    errorText,
  }
}
