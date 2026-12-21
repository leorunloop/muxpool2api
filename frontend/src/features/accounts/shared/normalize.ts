import type { AccountStatus, NormalizedAccount, NormalizedQuota, QuotaPackage } from '../types'
import type { ChannelId } from '@/types/api'
import { asNumberOrNull, asStringOrNull } from '@/lib/coerce'
import { bucketOfDays } from './buckets'

export const asString = asStringOrNull
export const asNumber = asNumberOrNull

/** 后端/上游到处在字符串、数字、布尔之间横跳，统一在这里兜住 */

/** 时间戳归一：>1e11 视为毫秒，其余视为秒（与后端 toMillis 口径一致） */
export function asMilliseconds(value: unknown): number | null {
  const parsed = asNumber(value)
  if (parsed === null || parsed <= 0)
    return null
  return parsed > 1e11
    ? Math.round(parsed)
    : Math.round(parsed * 1000)
}

/** 秒数差归一：负数与非法值一律 0 */
export function asNonNegativeSeconds(value: unknown): number {
  const parsed = asNumber(value)
  if (parsed === null || parsed <= 0)
    return 0
  return Math.round(parsed)
}

const LOCAL_DATE = /^(\d{4})-(\d{2})-(\d{2})[ T](\d{2}):(\d{2})(?::(\d{2}))?$/

/**
 * 解析后端本地时间字符串（无时区）：codearts 用 `YYYY-MM-DDTHH:MM:SS`，
 * quwork/workbuddy 用 `YYYY-MM-DD HH:MM[:SS]`。一律按浏览器本地时区理解，
 * 不使用 `new Date(str)`（不同引擎对无时区串处理不一致）。
 */
export function parseLocalDateTime(value: unknown): number | null {
  const text = asString(value)
  if (text === null || text === '')
    return null
  const matched = LOCAL_DATE.exec(text)
  if (!matched)
    return asMilliseconds(value)
  const [, y, mo, d, h, mi, s] = matched
  const date = new Date(Number(y), Number(mo) - 1, Number(d), Number(h), Number(mi), Number(s ?? 0))
  const time = date.getTime()
  return Number.isFinite(time)
    ? time
    : null
}

export function asBoolean(value: unknown, fallback = false): boolean {
  if (typeof value === 'boolean')
    return value
  if (typeof value === 'number')
    return value !== 0
  if (typeof value === 'string') {
    const normalized = value.trim().toLowerCase()
    if (['1', 'true', 'yes', 'on', 'enabled'].includes(normalized))
      return true
    if ([
      '0',
      'false',
      'no',
      'off',
      'disabled',
      '',
    ].includes(normalized)) {
      return false
    }
  }
  return fallback
}

export function asPackages(value: unknown): QuotaPackage[] {
  if (!Array.isArray(value))
    return []
  const packages: QuotaPackage[] = []
  for (const item of value) {
    if (typeof item !== 'object' || item === null)
      continue
    const record = item as Record<string, unknown>
    const name = asString(record.name) ?? asString(record.title) ?? '未命名额度包'
    packages.push({
      name,
      limit: asNumber(record.limit) ?? asNumber(record.total),
      remain: asNumber(record.remain) ?? asNumber(record.remaining),
      expireAt: asMilliseconds(record.expire_at ?? record.expireAt),
    })
  }
  return packages
}

const SENSITIVE_KEY = /token|secret|password|passwd|cookie|api[-_]?key|authorization/i
const MASKED = '*** 已脱敏 ***'

/** 递归脱敏：导出/展示原文时用，避免把完整 token 打印到页面或剪贴板 */
export function maskSensitive(value: unknown, depth = 0): unknown {
  if (depth > 6 || value === null || value === undefined)
    return value ?? null
  if (Array.isArray(value))
    return value.slice(0, 200).map(item => maskSensitive(item, depth + 1))
  if (typeof value === 'object') {
    const result: Record<string, unknown> = {}
    for (const [key, item] of Object.entries(value as Record<string, unknown>)) {
      if (SENSITIVE_KEY.test(key) && typeof item === 'string' && item.length > 10) {
        result[key] = MASKED
        continue
      }
      result[key] = maskSensitive(item, depth + 1)
    }
    return result
  }
  return value
}

export interface AccountInput {
  uid: unknown
  channel: ChannelId
  label?: unknown
  email?: unknown
  nickname?: unknown
  enabled?: unknown
  status?: AccountStatus
  quota?: { remain?: unknown, limit?: unknown, used?: unknown, unit?: 'credits' | 'points' }
  packages?: unknown
  expiresAt?: unknown
  quotaExpiresAt?: unknown
  note?: unknown
  plan?: unknown
  checkedInToday?: unknown
  checkinCredits?: unknown
  cooldownSeconds?: unknown
  lastError?: unknown
  extra?: Record<string, unknown>
  raw?: unknown
  /** 用于计算 daysRemaining 的天数（渠道自算口径，如 traeQuotaExpiringCell） */
  daysRemaining?: number | null
}

/**
 * 所有渠道适配器的唯一出口：保证字段非空、数值合法、状态可枚举。
 * 任何渠道缺字段都不会把 UI 打穿，只会退化成 unknown / null。
 */
export function buildAccount(input: AccountInput): NormalizedAccount {
  const uid = asString(input.uid) ?? ''
  const nickname = asString(input.nickname)
  const email = asString(input.email)
  const label = asString(input.label) ?? nickname ?? email ?? uid ?? '未知账号'
  const quotaExpiresAt = asMilliseconds(input.quotaExpiresAt)
  const expiresAt = asMilliseconds(input.expiresAt)
  // 各渠道可以显式给天数；显式为 null 时退回按时间戳算（WorkBuddy 的额度包可能为空，
  // 但账号本身仍有 expiresAt，不能因此把「已过期」显示成「无期限」）
  const daysRemaining = input.daysRemaining ?? daysUntil(asMilliseconds(quotaExpiresAt ?? expiresAt))

  const packages = asPackages(input.packages)
  const quota: NormalizedQuota = {
    remain: normalizeNonNegative(asNumber(input.quota?.remain)),
    limit: normalizeNonNegative(asNumber(input.quota?.limit)),
    used: normalizeNonNegative(asNumber(input.quota?.used)),
    unit: input.quota?.unit === 'points'
      ? 'points'
      : 'credits',
  }

  return {
    uid,
    channel: input.channel,
    label,
    email,
    nickname,
    enabled: asBoolean(input.enabled, true),
    status: input.status ?? 'unknown',
    quota,
    packages,
    expiresAt,
    quotaExpiresAt,
    daysRemaining,
    expiryBucket: bucketOfDays(daysRemaining),
    note: asString(input.note),
    plan: asString(input.plan),
    checkedInToday: input.checkedInToday === undefined
      ? null
      : asBoolean(input.checkedInToday),
    checkinCredits: normalizeNonNegative(asNumber(input.checkinCredits)),
    cooldownSeconds: asNonNegativeSeconds(input.cooldownSeconds),
    lastError: asString(input.lastError),
    extra: input.extra ?? {},
    raw: maskSensitive(input.raw ?? null),
  }
}

function normalizeNonNegative(value: number | null): number | null {
  if (value === null)
    return null
  return value < 0
    ? 0
    : value
}

/** 距给定时刻的天数：向上取整，已过期返回负数 */
export function daysUntil(target: number | null, now = Date.now()): number | null {
  if (target === null)
    return null
  return Math.ceil((target - now) / 86_400_000)
}

/** 按 uid 去重，后者不覆盖前者（列表接口偶发重复行） */
export function dedupeByUid(list: NormalizedAccount[]): NormalizedAccount[] {
  const seen = new Set<string>()
  const result: NormalizedAccount[] = []
  for (const account of list) {
    const key = `${account.channel}:${account.uid}`
    if (seen.has(key))
      continue
    seen.add(key)
    result.push(account)
  }
  return result
}
