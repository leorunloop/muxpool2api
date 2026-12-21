import type { ChatModel } from './types'

export type CreditTone = 'free' | 'low' | 'standard' | 'missing'
export type CatalogTone = 'live' | 'fallback' | 'muted'

export interface CatalogStatus {
  text: string
  tone: CatalogTone
}

/** 倍率字段可能是字符串（x0.03）或数字（0 / 1），统一取出有限数值。 */
export function creditValue(value: string | number | null | undefined): number | null {
  if (typeof value === 'number') {
    return Number.isFinite(value)
      ? value
      : null
  }
  if (typeof value !== 'string') {
    return null
  }
  const matched = value.match(/\d+(?:\.\d+)?/)
  if (matched === null) {
    return null
  }
  const parsed = Number(matched[0])
  return Number.isFinite(parsed)
    ? parsed
    : null
}

export function creditTone(value: string | number | null | undefined): CreditTone {
  const parsed = creditValue(value)
  if (parsed === null) {
    return 'missing'
  }
  if (parsed === 0) {
    return 'free'
  }
  return parsed < 0.5
    ? 'low'
    : 'standard'
}

export function creditLabel(value: string | number | null | undefined): string {
  const tone = creditTone(value)
  if (tone === 'missing') {
    return '—'
  }
  if (tone === 'free') {
    return '免费 x0'
  }
  const text = String(value).trim()
  return /^\d+(?:\.\d+)?$/.test(text)
    ? `x${text}`
    : text
}

export function isFree(value: string | number | null | undefined): boolean {
  return creditValue(value) === 0
}

export function vendorOf(model: ChatModel): string {
  return model.vendor.trim() || model.ownedBy.trim() || '未标厂商'
}

const CHANNEL_SHORT_LABELS: Record<string, string> = {
  'cn': 'WB 国内',
  'intl': 'WB 国际',
  'workbuddy-cn': 'WB 国内',
  'workbuddy-intl': 'WB 国际',
  'codearts': 'CodeArts',
  'quwork': 'QuWork',
  'doubaowork': '豆包工作',
  'trae': 'Trae',
  'auto': '全局自动',
}

/** 模型渠道徽章 / 自动路由候选的短标签。 */
export function channelShortLabel(channel: string): string {
  const key = channel.trim().toLowerCase()
  return CHANNEL_SHORT_LABELS[key] ?? channel.trim()
}

/** 当前渠道所有健康账号都禁用了该模型时，用告警色提示。 */
export function allHealthyAccountsDisabled(model: ChatModel, healthyAccounts: number): boolean {
  return model.disabledAccounts > 0 && healthyAccounts > 0 && model.disabledAccounts >= healthyAccounts
}

/** 200000 → 200K；1000000 → 1M；1500000 → 1.5M。0 / null 显示破折号。 */
export function formatTokenCount(value: number | null | undefined): string {
  if (value === null || value === undefined || !Number.isFinite(value) || value <= 0) {
    return '—'
  }
  if (value >= 1_000_000) {
    const millions = value / 1_000_000
    return `${Number.isInteger(millions)
      ? millions
      : millions.toFixed(1)}M`
  }
  if (value >= 1_000) {
    return `${Math.round(value / 1_000)}K`
  }
  return String(Math.round(value))
}

export function relativeTime(timestamp: number | null, now = Date.now()): string {
  if (timestamp === null || timestamp <= 0) {
    return ''
  }
  const diff = Math.max(0, now - timestamp)
  if (diff < 60_000) {
    return '刚刚'
  }
  if (diff < 3_600_000) {
    return `${Math.floor(diff / 60_000)} 分钟前`
  }
  if (diff < 86_400_000) {
    return `${Math.floor(diff / 3_600_000)} 小时前`
  }
  return `${Math.floor(diff / 86_400_000)} 天前`
}

export function catalogStatus(source: string, fetchedAt: number | null): CatalogStatus {
  const normalized = source.trim().toLowerCase()
  const relative = relativeTime(fetchedAt)
  const suffix = relative === ''
    ? ''
    : ` · ${relative}`
  if (normalized === 'remote') {
    return { text: `上游实时目录${suffix}`, tone: 'live' }
  }
  if (normalized === 'auto') {
    return { text: '自动池聚合目录', tone: 'live' }
  }
  if (normalized === 'builtin') {
    return { text: '内置静态目录', tone: 'muted' }
  }
  if (normalized === 'cache') {
    return { text: `本地缓存${suffix}`, tone: 'fallback' }
  }
  if (normalized === 'bundled' || normalized === 'legacy') {
    return { text: `静态回退目录${suffix}`, tone: 'fallback' }
  }
  if (normalized === '') {
    return { text: '目录来源未知', tone: 'muted' }
  }
  return { text: `${normalized}${suffix}`, tone: 'fallback' }
}
