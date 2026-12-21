export type UsageRange = 'today' | 'week' | 'month' | 'all'

export interface UsageSummary {
  requests: number
  promptTokens: number
  completionTokens: number
  cachedTokens: number
  totalTokens: number
  credit: number
  /** null 表示后端没有该口径的定价，UI 必须显示“未定价”，不能折算成 0。 */
  costCny: number | null
  accounts: number
  models: number
}

export interface UsagePoint {
  at: number
  requests: number
  tokens: number
  credit: number
  costCny: number | null
}

export interface UsageRow {
  id: string
  at: number | null
  model: string
  realm: string
  outcome: string
  tokens: number
  credit: number
  /** true 表示 credit 是按本地价目表估算的（上游没回 credit），仅用于 tooltip 说明。 */
  creditEstimated: boolean
  costCny: number | null
  latencyMs: number | null
}

/** 分布排行条目：模型 / 账号两种维度共用，字段名按后端常见写法归一。 */
export interface UsageBreakdownItem {
  name: string
  requests: number
  tokens: number
  credit: number
  costCny: number | null
}

/** 分位数统计块：后端没采到样本时整块为 null，UI 必须显示「—」而不是 0。 */
export interface UsageStatBlock {
  avg: number
  p50: number
  p90: number
  p99: number
  max: number
  samples: number
}

/** 按模型的性能行：统计块为 null 表示该模型没有样本。 */
export interface UsagePerfModelRow {
  model: string
  requests: number
  errors: number
  clientAborted: number
  successRatePct: number | null
  ttft: UsageStatBlock | null
  generation: UsageStatBlock | null
  wall: UsageStatBlock | null
  tokensPerSec: UsageStatBlock | null
  cacheHitPct: UsageStatBlock | null
}

/** GET /usage/perf：采样窗口内的成功率、时延、速度与缓存命中。 */
export interface UsagePerf {
  sampled: number
  /** 采样窗口起点（秒级时间戳），null 表示后端没给。 */
  sampleFrom: number | null
  sampleCapped: boolean
  success: number
  errors: number
  clientAborted: number
  successRatePct: number | null
  ttft: UsageStatBlock | null
  generation: UsageStatBlock | null
  wall: UsageStatBlock | null
  tokensPerSec: UsageStatBlock | null
  cacheHitPct: UsageStatBlock | null
  byModel: UsagePerfModelRow[]
}

/** GET /usage/remaining 的一行：一个账号在一个模型上的剩余额度预估。 */
export interface UsageRemainingRow {
  uid: string
  nickname: string
  realm: string
  model: string
  used: number | null
  budget: number | null
  remaining: number | null
  /** 已用百分比（0-100）；预算未知时为 null，绝不按 0 渲染。 */
  usedPct: number | null
  samples: number
  /** 窗口已用满、正在冷却：剩余记 0，等 resetIso 恢复。 */
  cooling: boolean
  /** 预算/窗口起点是估算值：UI 用「估算」标记，避免当成精确值。 */
  estimated: boolean
  windowIso: string
  resetIso: string
}

/** 积分包状态：与后端 credit_grants() 的枚举保持一致。 */
export type CreditGrantStatus = 'active' | 'available' | 'used_up' | 'expired' | string

/** GET /accounts/credits/grants 的一行：一个积分包（新的在前）。 */
export interface CreditGrantRow {
  uid: string
  nickname: string
  realm: string
  name: string
  product: string
  grantReason: string
  size: number
  remain: number
  used: number
  unit: string
  createAt: number | null
  createIso: string
  expireAt: number | null
  expireIso: string
  noExpiry: boolean
  daysLeft: number | null
  status: CreditGrantStatus
}

export interface CreditGrantsSummary {
  count: number
  size: number
  remain: number
  used: number
  accounts: number
}

export interface CreditGrantsSnapshot {
  rows: CreditGrantRow[]
  summary: CreditGrantsSummary
  generatedIso: string
  /** 最近一次积分快照的时刻；null 表示从未拉过积分。 */
  fetchedIso: string | null
}

/** GET /usage/by-account 的一行：全量日志按账号累计用量。 */
export interface UsageByAccountRow {
  account: string
  nickname?: string
  requests: number
  promptTokens: number
  completionTokens: number
  reasoningTokens: number
  cachedTokens: number
  totalTokens: number
  models: [string, number][]
}

/** GET /activity/history 的一行：账号签到或每日活跃的结构化记录。 */
export interface ActivityHistoryRow {
  ts: string
  uid: string
  nickname: string
  realm: string
  task: string
  trigger: string
  ok: boolean
  message: string
}

export interface ActivityHistorySnapshot {
  rows: ActivityHistoryRow[]
  total: number
  limit: number
  range: string
}
