import type { Ref } from 'vue'
import type { ActivityRange, ActivityResult, ActivityTask } from '@/api/modules/usage'
import type { ChannelId } from '@/types/api'
import { useQuery } from '@tanstack/vue-query'
import { computed, ref } from 'vue'
import { toast } from 'vue-sonner'
import { exportAccountsDocument } from '@/api/channels/pool'
import { fetchActivityHistory } from '@/api/modules/usage'
import { queryKeys } from '@/api/queryKeys'
import { normalizeActivityHistory } from '@/features/usage/normalize'
import { downloadJson } from '@/lib/download'
import { dayjs } from '@/lib/format'

export function useAccountsInsights(ctx: {
  channel: Ref<ChannelId>
  selected: Ref<string[]>
  mode: Ref<'list' | 'disabled' | 'logs'>
  checkinFocus: Ref<string | null>
  query: { refetch: () => Promise<unknown> }
}) {
  const { channel, selected, mode, checkinFocus, query } = ctx

  const isWorkbuddyChannel = computed(() => channel.value === 'workbuddy-cn' || channel.value === 'workbuddy-intl')
  const exporting = ref(false)

  async function exportCurrentAccounts(): Promise<void> {
    if (!isWorkbuddyChannel.value || exporting.value)
      return
    const realm = channel.value === 'workbuddy-cn'
      ? 'cn'
      : 'intl'
    const uids = selected.value.length > 0
      ? [...selected.value]
      : undefined
    exporting.value = true
    try {
      const doc = await exportAccountsDocument({ realm, uids })
      const stamp = dayjs().toISOString().slice(0, 19).replace(/[:T]/g, '-')
      const suffix = uids
        ? `selected-${uids.length}`
        : realm
      downloadJson(doc, `muxpool2api-accounts-${suffix}-${stamp}.json`)
      toast.success(uids
        ? `已导出选中的 ${uids.length} 个账号`
        : `已导出 ${realm === 'cn'
          ? '国内版'
          : '国际版'} 账号`)
    }
    catch (error) {
      toast.error(error instanceof Error
        ? error.message
        : '导出账号失败')
    }
    finally {
      exporting.value = false
    }
  }

  const activityRange = ref<ActivityRange>('7d')
  const activityTask = ref<ActivityTask>('')
  const activityResult = ref<ActivityResult>('')

  const activityParams = computed(() => ({
    range: activityRange.value,
    task: activityTask.value,
    result: activityResult.value,
    uid: checkinFocus.value ?? '',
    limit: 100,
  }))

  const activityQuery = useQuery({
    queryKey: computed(() => queryKeys.activity.history(activityParams.value)),
    queryFn: async () => normalizeActivityHistory(await fetchActivityHistory(activityParams.value)),
    enabled: computed(() => mode.value === 'logs' && isWorkbuddyChannel.value),
  })

  const activityRows = computed(() => activityQuery.data.value?.rows ?? [])
  const activityTotal = computed(() => activityQuery.data.value?.total ?? 0)

  async function refreshNow(): Promise<void> {
    selected.value = []
    await query.refetch()
    if (mode.value === 'logs' && isWorkbuddyChannel.value) {
      await activityQuery.refetch()
    }
  }

  return {
    isWorkbuddyChannel,
    exporting,
    exportCurrentAccounts,
    activityRange,
    activityTask,
    activityResult,
    activityParams,
    activityQuery,
    activityRows,
    activityTotal,
    refreshNow,
  }
}
