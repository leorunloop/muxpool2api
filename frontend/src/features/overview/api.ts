import type {
  AccountsPayload,
  ChannelOverview,
  RealmPayload,
  RecentPage,
  SchedulerState,
  UsagePerf,
  UsageSummary,
} from './types'
import { endpoints } from '@/api/endpoints'
import { apiGet, apiPost } from '@/api/http'

export type RealmId = 'intl' | 'cn' | 'codearts' | 'quwork' | 'doubaowork' | 'trae'

/** 虚拟出口：全局自动池（跨通道临期优先调度，不是真实通道）。 */
export function isAutoRealm(realm: string): boolean {
  return realm === 'auto'
}

const CHANNELS = {
  codearts: endpoints.channels.codearts.overview,
  quwork: endpoints.channels.quwork.overview,
  doubaowork: endpoints.channels.doubaowork.overview,
  trae: endpoints.channels.trae.overview,
} as const

export function isWorkbuddyRealm(realm: string): realm is 'cn' | 'intl' {
  return realm === 'cn' || realm === 'intl'
}

export function isChannelRealm(realm: string): realm is keyof typeof CHANNELS {
  return realm in CHANNELS
}

export async function fetchRealm(): Promise<RealmPayload> {
  return apiGet<RealmPayload>(endpoints.realm)
}

export async function updateRealm(realm: string): Promise<RealmPayload> {
  return apiPost<RealmPayload>(endpoints.realm, { realm })
}

/** 四个渠道的默认出口切换走同一个 /realm，返回 current 为准。 */
export async function fetchAccountRows(): Promise<AccountsPayload> {
  return apiGet<AccountsPayload>(endpoints.accounts.list, {
    params: { realm: 'all' },
  })
}

export async function fetchUsageSummary(realm: string): Promise<UsageSummary> {
  return apiGet<UsageSummary>(endpoints.usage.summary, {
    params: { realm },
  })
}

export async function fetchUsagePerf(realm: string): Promise<UsagePerf> {
  return apiGet<UsagePerf>(endpoints.usage.perf, {
    params: { realm },
  })
}

export interface RecentParams {
  realm: string
  page: number
  limit: number
}

export async function fetchRecentRequests({ realm, page, limit }: RecentParams): Promise<RecentPage> {
  return apiGet<RecentPage>(endpoints.usage.recent, {
    params: { realm, page, limit },
  })
}

export async function fetchChannelOverview(realm: RealmId): Promise<ChannelOverview> {
  if (!isChannelRealm(realm)) {
    return {}
  }
  return apiGet<ChannelOverview>(CHANNELS[realm])
}

export async function fetchSchedulerState(): Promise<SchedulerState> {
  return apiGet<SchedulerState>(endpoints.tasks.scheduler)
}

export async function triggerSchedulerNow(): Promise<unknown> {
  return apiPost<unknown>(endpoints.tasks.trigger, {})
}

export async function setSchedulerEnabled(enabled: boolean): Promise<SchedulerState> {
  return apiPost<SchedulerState>(endpoints.tasks.toggle, { enabled })
}

const CHANNEL_CREDITS_REFRESH = {
  codearts: endpoints.channels.codearts.creditsRefresh,
  quwork: endpoints.channels.quwork.creditsRefresh,
  doubaowork: endpoints.channels.doubaowork.creditsRefresh,
  trae: endpoints.channels.trae.creditsRefresh,
} as const

/** 按当前渠道向各上游真实拉取最新积分快照；auto 模式下并发刷新所有渠道并容错未配置项。 */
export async function refreshRealmCredits(realm: string): Promise<void> {
  if (isWorkbuddyRealm(realm)) {
    await apiPost<unknown>(endpoints.accounts.credits, { realm })
    return
  }
  if (realm in CHANNEL_CREDITS_REFRESH) {
    await apiPost<unknown>(CHANNEL_CREDITS_REFRESH[realm as keyof typeof CHANNEL_CREDITS_REFRESH], {})
    return
  }
  if (isAutoRealm(realm)) {
    await Promise.allSettled([
      apiPost<unknown>(endpoints.accounts.credits, { realm: 'cn' }),
      apiPost<unknown>(endpoints.accounts.credits, { realm: 'intl' }),
      apiPost<unknown>(CHANNEL_CREDITS_REFRESH.codearts, {}),
      apiPost<unknown>(CHANNEL_CREDITS_REFRESH.quwork, {}),
      apiPost<unknown>(CHANNEL_CREDITS_REFRESH.doubaowork, {}),
      apiPost<unknown>(CHANNEL_CREDITS_REFRESH.trae, {}),
    ])
  }
}
