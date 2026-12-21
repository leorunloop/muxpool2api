import type { Ref } from 'vue'
import type { ChannelId } from '@/types/api'
import { useQuery } from '@tanstack/vue-query'
import { computed } from 'vue'
import { queryKeys } from '@/api/queryKeys'
import { getChannelAdapter } from '@/features/accounts/adapters/registry'

const POLL_INTERVAL_MS = 5000

/**
 * 渠道数据入口：5s 轮询只替换数据，不清选择、不动抽屉，
 * 行锁（在途动作）由 useAccountActions 独立管理，二者互不干扰。
 */
export function useChannelAccounts(channel: Ref<ChannelId>) {
  const adapter = computed(() => getChannelAdapter(channel.value))

  const query = useQuery({
    queryKey: computed(() => queryKeys.accounts.byChannel(channel.value)),
    queryFn: async () => {
      if (!adapter.value)
        throw new Error(`未知渠道：${channel.value}`)
      return adapter.value.fetch()
    },
    staleTime: POLL_INTERVAL_MS - 1000,
    refetchInterval: POLL_INTERVAL_MS,
    refetchIntervalInBackground: false,
    placeholderData: previous => previous,
  })

  const accounts = computed(() => query.data.value?.accounts ?? [])
  const summary = computed(() => query.data.value?.summary ?? null)
  const disabledReason = computed(() => query.data.value?.disabledReason ?? null)
  const health = computed(() => query.data.value?.health ?? null)

  return {
    adapter,
    query,
    accounts,
    summary,
    disabledReason,
    health,
  }
}
