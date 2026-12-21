import { endpoints } from '@/api/endpoints'
import { apiGet, apiPost } from '@/api/http'

export type UsageRange = 'today' | 'week' | 'month' | 'all'

export interface UsageFilter {
  range?: UsageRange
  realm?: string | null
}

function params(filter: UsageFilter): Record<string, string> {
  const output: Record<string, string> = {}
  if (filter.range !== undefined) {
    output.range = filter.range
  }
  if (typeof filter.realm === 'string' && filter.realm !== '') {
    output.realm = filter.realm
  }
  return output
}

export async function fetchUsageAnalytics(filter: UsageFilter = {}): Promise<unknown> {
  return apiGet<unknown>(endpoints.usage.analytics, {
    params: params(filter),
  })
}

export async function fetchUsageTimeseries(filter: UsageFilter = {}): Promise<unknown> {
  return apiGet<unknown>(endpoints.usage.timeseries, {
    params: params(filter),
  })
}

export interface RecentQuery extends UsageFilter {
  page: number
  limit: number
  keyword?: string
  model?: string
  outcome?: string
}

export async function fetchUsageRecent(query: RecentQuery): Promise<unknown> {
  const output = params(query)
  output.page = String(query.page)
  output.limit = String(query.limit)
  const keyword = query.keyword?.trim() ?? ''
  if (keyword !== '') {
    output.keyword = keyword
  }
  const model = query.model?.trim() ?? ''
  if (model !== '') {
    output.model = model
  }
  if (typeof query.outcome === 'string' && query.outcome !== '') {
    output.outcome = query.outcome
  }
  return apiGet<unknown>(endpoints.usage.recent, {
    params: output,
  })
}

export async function fetchUsageByAccount(): Promise<unknown> {
  return apiGet<unknown>(endpoints.usage.byAccount)
}

/** 成功率 / 时延分位 / 速度：只读采样窗口内的调用记录。 */
export async function fetchUsagePerf(filter: UsageFilter = {}): Promise<unknown> {
  return apiGet<unknown>(endpoints.usage.perf, {
    params: params(filter),
  })
}

/** 每个账号×模型的剩余额度预估（后端自带 15s 缓存，适合轮询）。 */
export async function fetchUsageRemaining(): Promise<unknown> {
  return apiGet<unknown>(endpoints.usage.remaining)
}

/** 积分获取历史：只读账号积分快照，不发上游请求。 */
export async function fetchCreditGrants(): Promise<unknown> {
  return apiGet<unknown>(endpoints.accounts.creditsGrants)
}

/** 一键刷新积分：会真的访问上游，按账号逐个拉取（耗时较长）。 */
export async function refreshCredits(): Promise<unknown> {
  return apiPost<unknown>(endpoints.accounts.credits, {})
}

export type ActivityRange = 'today' | '1d' | '7d' | '30d' | '90d' | 'all'
export type ActivityTask = '' | 'checkin' | 'daily_chat'
export type ActivityResult = '' | 'ok' | 'failed'

export interface ActivityHistoryQuery {
  range?: ActivityRange
  uid?: string
  task?: ActivityTask
  result?: ActivityResult
  limit?: number
}

/** GET /activity/history：账号签到与每日活跃结构化历史。 */
export async function fetchActivityHistory(query: ActivityHistoryQuery = {}): Promise<unknown> {
  const output: Record<string, string> = {}
  if (query.range != null) {
    output.range = query.range
  }
  if (query.uid != null && query.uid.trim() !== '') {
    output.uid = query.uid.trim()
  }
  if (query.task != null && query.task !== '') {
    output.task = query.task
  }
  if (query.result != null && query.result !== '') {
    output.result = query.result
  }
  if (typeof query.limit === 'number' && Number.isFinite(query.limit) && query.limit > 0) {
    output.limit = String(Math.floor(query.limit))
  }
  return apiGet<unknown>(endpoints.activity.history, {
    params: output,
  })
}
