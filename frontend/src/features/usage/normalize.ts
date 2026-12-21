import type { ActivityHistoryRow, ActivityHistorySnapshot, CreditGrantRow, CreditGrantsSnapshot, CreditGrantStatus, UsageBreakdownItem, UsageByAccountRow, UsagePerf, UsagePerfModelRow, UsagePoint, UsageRemainingRow, UsageRow, UsageStatBlock, UsageSummary } from './types'
import { asCoercedNumberOrNull as asNullableNumber, asCoercedNumber as asNumber, asRecord, asRows, asLooseText as asText } from '@/lib/coerce'

/** 成本口径：字段缺失或显式 null 都算“未定价”；只有真实数字才是可展示金额。 */
export function normalizeCost(value: unknown): number | null {
  return asNullableNumber(value)
}

export function normalizeSummary(raw: unknown): UsageSummary {
  const record = asRecord(raw)
  const window = asRecord(record.window)
  // 后端有两种快照：/usage 顶层直接给计数，/usage/analytics 包一层 summary.window
  const source = Object.keys(window).length > 0
    ? window
    : record
  return {
    requests: asNumber(source.requests ?? source.request_count),
    promptTokens: asNumber(source.prompt_tokens),
    completionTokens: asNumber(source.completion_tokens),
    cachedTokens: asNumber(source.cached_tokens),
    totalTokens: asNumber(source.total_tokens),
    credit: asNumber(source.credit),
    costCny: normalizeCost(source.cost_cny),
    accounts: asNumber(record.accounts_count ?? source.accounts),
    models: asNumber(record.models_count ?? source.models),
  }
}

export function normalizeBreakdown(value: unknown): UsageBreakdownItem[] {
  return asRows(value).map((item, index) => {
    const row = asRecord(item)
    // 后端分布条目把窗口统计包在 window 里，账号还带 nickname
    const window = asRecord(row.window)
    return {
      name: asText(row.nickname ?? row.name ?? row.model ?? row.account ?? row.uid) || `#${index + 1}`,
      requests: asNumber(row.requests ?? row.request_count ?? row.count ?? window.requests),
      tokens: asNumber(row.total_tokens ?? row.tokens ?? window.total_tokens),
      credit: asNumber(row.credit ?? window.credit),
      costCny: normalizeCost(row.cost_cny ?? window.cost_cny),
    }
  })
}

export function normalizeAnalytics(raw: unknown): {
  summary: UsageSummary
  accounts: UsageBreakdownItem[]
  models: UsageBreakdownItem[]
} {
  const record = asRecord(raw)
  const accounts = normalizeBreakdown(record.accounts)
  const models = normalizeBreakdown(record.models)
  const summary = normalizeSummary(record.summary ?? record)
  // 后端只给分布数组、没给 *_count 时，用数组长度兜底
  if (record.accounts_count === undefined && summary.accounts === 0) {
    summary.accounts = accounts.length
  }
  if (record.models_count === undefined && summary.models === 0) {
    summary.models = models.length
  }
  return {
    summary,
    accounts,
    models,
  }
}

function toSeconds(value: unknown): number {
  const parsed = Number(value)
  if (!Number.isFinite(parsed) || parsed <= 0)
    return 0
  // 毫秒时间戳归一为秒，避免图表坐标轴跨度爆炸
  return parsed > 10_000_000_000
    ? Math.floor(parsed / 1000)
    : parsed
}

export function normalizeTimeseries(raw: unknown): UsagePoint[] {
  const record = asRecord(raw)
  const rows = asRows(record.series ?? record.points ?? record.rows)
  return rows
    .map((item) => {
      const row = asRecord(item)
      return {
        at: toSeconds(row.at ?? row.time ?? row.bucket),
        requests: asNumber(row.requests ?? row.count),
        tokens: asNumber(row.total_tokens ?? row.tokens),
        credit: asNumber(row.credit),
        costCny: normalizeCost(row.cost_cny),
      }
    })
    .filter(point => point.at > 0)
    .sort((a, b) => a.at - b.at)
}

export function normalizeRecentRow(input: unknown, index = 0): UsageRow | null {
  const record = asRecord(input)
  if (Object.keys(record).length === 0)
    return null
  const tokens = asNumber(record.total_tokens ?? record.tokens)
  return {
    id: asText(record.id ?? record.request_id ?? record.uid) || `row-${index}`,
    // 毫秒时间戳同样归一为秒，否则 formatDateTime / dayjs.unix 会显示成几万年之后
    at: toSeconds(record.at ?? record.time ?? record.created_at) || null,
    model: asText(record.model) || '—',
    realm: asText(record.realm ?? record.channel) || '—',
    outcome: asText(record.outcome ?? record.status ?? record.code) || '—',
    tokens,
    credit: asNumber(record.credit),
    creditEstimated: asText(record.credit_source) === 'estimated',
    costCny: normalizeCost(record.cost_cny),
    latencyMs: asNullableNumber(record.latency_ms ?? record.elapsed_ms ?? record.duration_ms),
  }
}

export function normalizeRecent(raw: unknown): { rows: UsageRow[], total: number } {
  const record = asRecord(raw)
  const rows = asRows(record.rows ?? record.items ?? record.data ?? raw)
  return {
    rows: rows
      .map((item, index) => normalizeRecentRow(item, index))
      .filter((row): row is UsageRow => row !== null),
    total: asNumber(record.total ?? rows.length),
  }
}

/** 费用展示唯一入口：null → 未定价，绝不给 ¥0。 */
export function formatCost(value: number | null, digits = 4): string {
  if (value === null)
    return '未定价'
  return `¥${value.toFixed(digits)}`
}

/** 积分展示统一入口：保留至多 2 位小数，明细表/分布表可选把 0 折叠成「—」。 */
export function formatCredit(value: number, options: { digits?: number, zeroDash?: boolean } = {}): string {
  const { digits = 2, zeroDash = false } = options
  if (!Number.isFinite(value) || value <= 0)
    return zeroDash ? '—' : '0'
  return new Intl.NumberFormat('zh-CN', {
    minimumFractionDigits: 0,
    maximumFractionDigits: digits,
  }).format(value)
}

// ------------------------------------------------------------ 性能与剩余

function hasOwn(record: Record<string, unknown>, key: string): boolean {
  return Object.hasOwn(record, key)
}

/** 分位块：字段全缺失或样本数为 0 时返回 null，UI 显示「—」。 */
export function normalizeStatBlock(value: unknown): UsageStatBlock | null {
  const record = asRecord(value)
  if (Object.keys(record).length === 0)
    return null
  const block: UsageStatBlock = {
    avg: asNumber(record.avg),
    p50: asNumber(record.p50),
    p90: asNumber(record.p90),
    p99: asNumber(record.p99),
    max: asNumber(record.max),
    samples: asNumber(record.samples ?? record.n),
  }
  // samples 明确为 0 且没有任何统计值时，整块视为「没有样本」
  if (block.samples === 0 && block.avg === 0 && block.p50 === 0 && block.p90 === 0 && block.p99 === 0)
    return null
  return block
}

/** ISO 字符串或秒/毫秒时间戳 → 秒级时间戳；认不出来返回 null。 */
function toEpochSeconds(value: unknown): number | null {
  if (typeof value === 'number' && Number.isFinite(value) && value > 0) {
    return value > 10_000_000_000
      ? Math.floor(value / 1000)
      : value
  }
  if (typeof value === 'string' && value !== '') {
    const parsed = Date.parse(value.replace(' ', 'T'))
    if (Number.isFinite(parsed))
      return Math.floor(parsed / 1000)
    const numeric = Number(value)
    if (Number.isFinite(numeric) && numeric > 0) {
      return numeric > 10_000_000_000
        ? Math.floor(numeric / 1000)
        : numeric
    }
  }
  return null
}

function normalizePerfModelRow(value: unknown, index: number): UsagePerfModelRow {
  const row = asRecord(value)
  const requests = asNumber(row.requests ?? row.total ?? row.count)
  const errors = asNumber(row.errors ?? row.error)
  const aborted = asNumber(row.client_aborted ?? row.clientAborted)
  const rate = asNullableNumber(row.success_rate_pct ?? row.successRatePct)
  return {
    model: asText(row.model) || `#${index + 1}`,
    requests,
    errors,
    clientAborted: aborted,
    successRatePct: rate ?? (requests > 0
      ? Number((((requests - errors) / requests) * 100).toFixed(1))
      : null),
    ttft: normalizeStatBlock(row.ttft_ms ?? row.ttft),
    generation: normalizeStatBlock(row.generation_ms ?? row.generation),
    wall: normalizeStatBlock(row.wall_ms ?? row.wall),
    tokensPerSec: normalizeStatBlock(row.tokens_per_sec ?? row.tokensPerSec),
    cacheHitPct: normalizeStatBlock(row.cache_hit_pct ?? row.cacheHitPct),
  }
}

/**
 * /usage/perf 归一：顶层统计块缺失必须保持 null（界面显示「—」），
 * 不能把「没采到」写成 0 ms / 0 tok/s。
 */
export function normalizePerf(raw: unknown): UsagePerf {
  const record = asRecord(raw)
  const byModel: Record<string, unknown> = asRecord(record.by_model ?? record.byModel)
  const models = Object.entries(byModel)
    .map(([model, item], index) => normalizePerfModelRow({
      model,
      ...asRecord(item),
    }, index))
    .sort((a, b) => (b.requests - a.requests) || a.model.localeCompare(b.model))
  const sampled = asNumber(record.sampled)
  const success = asNumber(record.success)
  const aborted = asNumber(record.client_aborted ?? record.clientAborted)
  const explicitRate = asNullableNumber(record.success_rate_pct ?? record.successRatePct)
  return {
    sampled,
    sampleFrom: toEpochSeconds(record.sample_from ?? record.sampleFrom),
    sampleCapped: record.sample_capped === true || record.sampleCapped === true,
    success,
    errors: asNumber(record.errors),
    clientAborted: aborted,
    // 后端偶尔不给 success_rate_pct（老版本或半截响应），按采样量兜底，
    // 但不能在没有样本时写成 0%，那会被读成「全部失败」。
    successRatePct: explicitRate ?? (sampled - aborted > 0
      ? Number(((success / (sampled - aborted)) * 100).toFixed(1))
      : null),
    ttft: normalizeStatBlock(record.ttft_ms ?? record.ttft),
    generation: normalizeStatBlock(record.generation_ms ?? record.generation),
    wall: normalizeStatBlock(record.wall_ms ?? record.wall),
    tokensPerSec: normalizeStatBlock(record.tokens_per_sec ?? record.tokensPerSec),
    cacheHitPct: normalizeStatBlock(record.cache_hit_pct ?? record.cacheHitPct),
    byModel: models,
  }
}

function normalizeUsedPct(value: unknown): number | null {
  const parsed = asNullableNumber(value)
  if (parsed === null)
    return null
  // 兼容 0-1 的 ratio 口径：大于 1 视为已经是百分比
  return parsed <= 1
    ? Number((parsed * 100).toFixed(1))
    : parsed
}

export function normalizeRemainingRow(input: unknown, index = 0): UsageRemainingRow | null {
  const row = asRecord(input)
  if (Object.keys(row).length === 0)
    return null
  const budget = asNullableNumber(row.budget)
  const used = asNullableNumber(row.used)
  let remaining = asNullableNumber(row.remaining)
  // 后端没给 remaining 但有预算与已用量时，按剩余 = 预算 − 已用计算（不为负）
  if (remaining === null && budget !== null && used !== null)
    remaining = Math.max(0, budget - used)
  return {
    uid: asText(row.uid ?? row.account) || `row-${index}`,
    nickname: asText(row.nickname ?? row.name),
    realm: asText(row.realm),
    model: asText(row.model) || '—',
    used,
    budget,
    remaining,
    usedPct: normalizeUsedPct(hasOwn(row, 'used_pct')
      ? row.used_pct
      : row.ratio),
    samples: asNumber(row.samples),
    cooling: row.cooling === true,
    estimated: row.estimated === true,
    windowIso: asText(row.window_iso ?? row.window ?? ''),
    resetIso: asText(row.reset_iso ?? ''),
  }
}

export function normalizeRemaining(raw: unknown): UsageRemainingRow[] {
  const record = asRecord(raw)
  const rows = asRows(record.rows ?? record.data ?? raw)
  return rows
    .map((item, index) => normalizeRemainingRow(item, index))
    .filter((row): row is UsageRemainingRow => row !== null)
}

/** 剩余占比（0-100）：预算未知返回 null，界面对 null 画灰条而不是 0%。 */
export function remainingPercent(row: UsageRemainingRow): number | null {
  if (row.budget === null || row.budget <= 0 || row.remaining === null)
    return null
  return Math.max(0, Math.min(100, (row.remaining / row.budget) * 100))
}

// ------------------------------------------------------------ 积分发放记录

export function normalizeGrantRow(input: unknown): CreditGrantRow | null {
  const row = asRecord(input)
  if (Object.keys(row).length === 0)
    return null
  return {
    uid: asText(row.uid),
    nickname: asText(row.nickname),
    realm: asText(row.realm),
    name: asText(row.name) || 'Package',
    product: asText(row.product),
    grantReason: asText(row.grant_reason ?? row.grantReason),
    size: asNumber(row.size),
    remain: asNumber(row.remain),
    used: asNumber(row.used),
    unit: asText(row.unit) || 'credit',
    createAt: toEpochSeconds(row.create_at ?? row.createAt),
    createIso: asText(row.create_iso ?? row.createIso),
    expireAt: toEpochSeconds(row.expire_at ?? row.expireAt),
    expireIso: asText(row.expire_iso ?? row.expireIso),
    noExpiry: row.no_expiry === true || row.noExpiry === true,
    daysLeft: asNullableNumber(row.days_left ?? row.daysLeft),
    // status 保持后端枚举直通（active/available/used_up/expired），未知值由 label 兜底
    status: (asText(row.status) || 'available'),
  }
}

export function normalizeGrants(raw: unknown): CreditGrantsSnapshot {
  const record = asRecord(raw)
  const rows = asRows(record.rows ?? raw)
    .map(item => normalizeGrantRow(item))
    .filter((row): row is CreditGrantRow => row !== null)
  const summary = asRecord(record.summary)
  return {
    rows,
    summary: {
      count: asNumber(summary.count) || rows.length,
      size: asNumber(summary.size),
      remain: asNumber(summary.remain),
      used: asNumber(summary.used),
      accounts: asNumber(summary.accounts),
    },
    generatedIso: asText(record.generated_iso ?? record.generatedIso),
    fetchedIso: asText(record.fetched_iso ?? record.fetchedIso) || null,
  }
}

const GRANT_STATUS_LABELS: Record<string, string> = {
  active: '使用中',
  available: '可用',
  used_up: '已用完',
  expired: '已过期',
}

export function grantStatusLabel(status: CreditGrantStatus): string {
  return GRANT_STATUS_LABELS[status] ?? status
}

// ------------------------------------------------------------ 按账号累计用量 & 活动历史

export function normalizeUsageByAccount(raw: unknown): UsageByAccountRow[] {
  const record = asRecord(raw)
  const rows = asRows(record.accounts ?? raw)
  return rows
    .map((item, index) => {
      const row = asRecord(item)
      const rawModels = asRows(row.models)
      const models: [string, number][] = rawModels
        .map((pair): [string, number] | null => {
          if (Array.isArray(pair) && pair.length >= 2) {
            const name = asText(pair[0])
            const count = asNumber(pair[1])
            return name
              ? [name, count]
              : null
          }
          return null
        })
        .filter((pair): pair is [string, number] => pair !== null)
      return {
        account: asText(row.account) || `#${index + 1}`,
        nickname: asText(row.nickname) || undefined,
        requests: asNumber(row.requests),
        promptTokens: asNumber(row.prompt_tokens),
        completionTokens: asNumber(row.completion_tokens),
        reasoningTokens: asNumber(row.reasoning_tokens),
        cachedTokens: asNumber(row.cached_tokens),
        totalTokens: asNumber(row.total_tokens),
        models,
      }
    })
    .sort((a, b) => b.totalTokens - a.totalTokens)
}

export function normalizeActivityHistory(raw: unknown): ActivityHistorySnapshot {
  const record = asRecord(raw)
  const rows: ActivityHistoryRow[] = asRows(record.rows ?? raw).map((item) => {
    const row = asRecord(item)
    return {
      ts: asText(row.ts),
      uid: asText(row.uid),
      nickname: asText(row.nickname),
      realm: asText(row.realm),
      task: asText(row.task),
      trigger: asText(row.trigger) || 'unknown',
      ok: row.ok === true,
      message: asText(row.message),
    }
  })
  return {
    rows,
    total: asNumber(record.total) || rows.length,
    limit: asNumber(record.limit) || 100,
    range: asText(record.range) || '7d',
  }
}
