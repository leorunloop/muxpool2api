/** 总览页只依赖后端既有字段，全部可缺省：老版本后端少字段不得让整页白屏。 */

export interface RealmPayload {
  current?: string
  options?: string[]
}

export interface AccountCredits {
  remain?: number | string | null
  size?: number | string | null
}

/** /accounts 的账户行，这里只取与总览指标相关的一小撮。 */
export interface AccountRow {
  uid?: string
  nickname?: string
  realm?: string
  enabled?: boolean
  reserveBlocked?: boolean
  dailyLimitBlocked?: boolean
  creditLimitReached?: boolean
  credits?: AccountCredits | null
}

export interface AccountsPayload {
  accounts?: AccountRow[]
  usable?: number
}

export interface UsageSummary {
  requests?: number
  errors?: number
  credit?: number | string
  log_file?: string
  realm?: string
}

export interface UsagePerf {
  success_rate_pct?: number
  errors?: number
  sampled?: number
  success?: number
}

export interface ChannelStats {
  total?: number
  healthy?: number
  healthy_?: number
  cooling?: number
  disabled?: number
  ready?: number
  expired?: number
  credits?: number
  credits_total?: number
  total_remain?: number
  quota_remain?: number
  quota_limit?: number
}

export interface ChannelOverview {
  online?: boolean
  stats?: ChannelStats
  health?: { accounts?: number, healthy?: number }
}

export interface RecentRow {
  at?: number
  iso?: string
  model?: string
  reasoning_effort?: string
  account?: string
  account_name?: string
  key?: string
  key_name?: string
  stream?: boolean
  outcome?: string
  error?: boolean | string | object
  status?: number
  message?: string
  elapsed_ms?: number
  ttft_ms?: number
  tokens_per_sec?: number
  prompt_tokens?: number
  completion_tokens?: number
  reasoning_tokens?: number
  cache_hit_pct?: number
  cached_tokens?: number
  total_tokens?: number
  credit?: number
  /** 后端标记：estimated 表示 credit 是本地估算值。 */
  credit_source?: string
  realm?: string
}

export interface RecentPage {
  rows?: RecentRow[]
  total?: number
  page?: number
  limit?: number
  total_pages?: number
}

export interface SchedulerState {
  enabled?: boolean
  mode?: string
  mode_cn?: string
  last_run_time?: string
  next_run_time?: string
}

export type RecentOutcome = '' | 'completed' | 'failed' | 'client_aborted' | 'upstream_aborted'
