import dayjs from 'dayjs'
import relativeTime from 'dayjs/plugin/relativeTime'
import 'dayjs/locale/zh-cn'

dayjs.extend(relativeTime)
dayjs.locale('zh-cn')

export const SECOND = 1000
export const MINUTE = 60 * SECOND
export const HOUR = 60 * MINUTE
export const DAY = 24 * HOUR

/** 小于该阈值的整数时间戳按“秒”解释（后端历史字段混用秒/毫秒）。 */
const MILLIS_THRESHOLD = 1e11

/**
 * 把后端可能返回的秒/毫秒时间戳、ISO 字符串或 Date 归一化为毫秒时间戳。
 * 无法解析时返回 null，调用方负责兜底展示。
 */
export function toMillis(input: unknown): number | null {
  if (input === null || input === undefined || input === '') {
    return null
  }
  if (input instanceof Date) {
    return Number.isNaN(input.getTime())
      ? null
      : input.getTime()
  }
  if (typeof input === 'number') {
    if (!Number.isFinite(input) || input <= 0) {
      return null
    }
    return input < MILLIS_THRESHOLD
      ? Math.round(input * SECOND)
      : Math.round(input)
  }
  if (typeof input === 'string') {
    const text = input.trim()
    if (text === '') {
      return null
    }
    if (/^\d+(?:\.\d+)?$/.test(text)) {
      return toMillis(Number(text))
    }
    const parsed = dayjs(text)
    return parsed.isValid()
      ? parsed.valueOf()
      : null
  }
  return null
}

export type NumberFormatKind = 'plain' | 'compact' | 'percent' | 'currency' | 'duration'

export interface FormatNumberOptions {
  kind?: NumberFormatKind
  digits?: number
  minDigits?: number
  fallback?: string
  locale?: string
}

function toFiniteNumber(input: unknown): number | null {
  if (typeof input === 'number') {
    return Number.isFinite(input)
      ? input
      : null
  }
  if (typeof input === 'string' && input.trim() !== '') {
    const parsed = Number(input)
    return Number.isFinite(parsed)
      ? parsed
      : null
  }
  return null
}

/** 数字格式化统一收口：默认 0 位小数，compact 走万/亿缩写。 */
export function formatNumber(input: unknown, options: FormatNumberOptions = {}): string {
  const { kind = 'plain', digits, minDigits, fallback = '—', locale = 'zh-CN' } = options
  const value = toFiniteNumber(input)
  if (value === null) {
    return fallback
  }
  if (kind === 'duration') {
    return formatDuration(value)
  }
  const maximumFractionDigits = digits ?? (kind === 'percent' || kind === 'currency'
    ? 2
    : 0)
  const minimumFractionDigits = minDigits !== undefined
    ? Math.min(minDigits, maximumFractionDigits)
    : 0
  const formatter = new Intl.NumberFormat(locale, {
    notation: kind === 'compact'
      ? 'compact'
      : 'standard',
    maximumFractionDigits,
    minimumFractionDigits,
    ...(kind === 'percent'
      ? { style: 'percent' }
      : {}),
    ...(kind === 'currency'
      ? { style: 'currency', currency: 'CNY' }
      : {}),
  })
  return formatter.format(kind === 'percent'
    ? value / 100
    : value)
}

/** 积分/额度统一保留两位小数（不取整）。 */
export function formatCredits(input: unknown, fallback = '—'): string {
  return formatNumber(input, { digits: 2, minDigits: 2, fallback })
}

/** 毫秒时长 → 人类可读（1.5 秒 / 3 分 20 秒 / 2 小时 5 分）。 */
export function formatDuration(input: unknown, fallback = '—'): string {
  const value = toFiniteNumber(input)
  if (value === null || value < 0) {
    return fallback
  }
  if (value < SECOND) {
    return `${Math.round(value)} 毫秒`
  }
  if (value < MINUTE) {
    return `${(value / SECOND).toFixed(value < 10 * SECOND
      ? 1
      : 0)} 秒`
  }
  if (value < HOUR) {
    const minutes = Math.floor(value / MINUTE)
    const seconds = Math.round((value % MINUTE) / SECOND)
    return seconds > 0
      ? `${minutes} 分 ${seconds} 秒`
      : `${minutes} 分`
  }
  if (value < DAY) {
    const hours = Math.floor(value / HOUR)
    const minutes = Math.round((value % HOUR) / MINUTE)
    return minutes > 0
      ? `${hours} 小时 ${minutes} 分`
      : `${hours} 小时`
  }
  const days = Math.floor(value / DAY)
  const hours = Math.round((value % DAY) / HOUR)
  return hours > 0
    ? `${days} 天 ${hours} 小时`
    : `${days} 天`
}

/** 字节数 → KB / MB / GB（1024 进制）。 */
export function formatBytes(input: unknown, fallback = '—'): string {
  const value = toFiniteNumber(input)
  if (value === null || value < 0) {
    return fallback
  }
  const units = ['B', 'KB', 'MB', 'GB', 'TB'] as const
  let size = value
  let unitIndex = 0
  while (size >= 1024 && unitIndex < units.length - 1) {
    size /= 1024
    unitIndex += 1
  }
  const digits = size >= 100 || unitIndex === 0
    ? 0
    : 1
  return `${size.toFixed(digits)} ${units[unitIndex]}`
}

/** 毫秒时间戳 → 本地日期时间（默认 YYYY-MM-DD HH:mm，秒级可配）。 */
export function formatDateTime(input: unknown, template = 'YYYY-MM-DD HH:mm', fallback = '—'): string {
  const millis = toMillis(input)
  if (millis === null) {
    return fallback
  }
  return dayjs(millis).format(template)
}

export function formatDate(input: unknown, fallback = '—'): string {
  return formatDateTime(input, 'YYYY-MM-DD', fallback)
}

/** 相对时间：统一走 dayjs relativeTime，与 zh-cn 语言包对齐。 */
export function formatRelative(input: unknown, fallback = '—'): string {
  const millis = toMillis(input)
  if (millis === null) {
    return fallback
  }
  return dayjs(millis).fromNow()
}

/** 距离给定时间点还剩多久；已过期返回“已过期”。 */
export function formatCountdown(input: unknown, now: number = Date.now(), fallback = '—'): string {
  const millis = toMillis(input)
  if (millis === null) {
    return fallback
  }
  const delta = millis - now
  if (delta <= 0) {
    return '已过期'
  }
  return formatDuration(delta)
}

export { dayjs }
