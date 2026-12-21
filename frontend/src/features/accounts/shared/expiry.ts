import type { ExpiryBucket, NormalizedAccount } from '../types'

export { bucketOfDays } from './buckets'

export interface ExpiryBucketMeta {
  id: ExpiryBucket
  label: string
  /** 窗口上限（天）；null 表示无窗口概念 */
  windowDays: number | null
}

export const EXPIRY_BUCKETS: ExpiryBucketMeta[] = [
  { id: 'expired', label: '已过期', windowDays: null },
  { id: 'd1', label: '≤1 天', windowDays: 1 },
  { id: 'd3', label: '≤3 天', windowDays: 3 },
  { id: 'd5', label: '≤5 天', windowDays: 5 },
  { id: 'd7', label: '≤7 天', windowDays: 7 },
  { id: 'later', label: '7 天以上', windowDays: null },
  { id: 'none', label: '无期限', windowDays: null },
]

const BUCKET_LABEL = new Map(EXPIRY_BUCKETS.map(item => [item.id, item.label]))

export function expiryBucketLabel(bucket: ExpiryBucket): string {
  return BUCKET_LABEL.get(bucket) ?? '未知'
}

export type ExpiryFilter = ExpiryBucket | 'attention' | 'all'

/**
 * 「需关注」= 已过期或 7 天内到期，与旧看板 attention 口径一致。
 * 其余选项按累计窗口过滤：选 ≤3 天即含 ≤1 天，选 ≤7 天即含 7 天内全部。
 */
export function matchesExpiryFilter(account: NormalizedAccount, filter: ExpiryFilter): boolean {
  const days = account.daysRemaining
  if (filter === 'all')
    return true
  if (filter === 'attention')
    return days !== null && days <= 7
  if (filter === 'none')
    return days === null
  if (filter === 'later')
    return days !== null && days > 7
  if (filter === 'expired')
    return days !== null && days <= 0
  const window = EXPIRY_BUCKETS.find(item => item.id === filter)?.windowDays
  if (window === null || window === undefined)
    return true
  return days !== null && days > 0 && days <= window
}

/** 多选分组 → 单次过滤（任一命中即保留；空数组=不过滤） */
export function filterByExpiry(accounts: NormalizedAccount[], filters: ExpiryFilter[]): NormalizedAccount[] {
  if (!filters.length)
    return accounts
  return accounts.filter(account => filters.some(filter => matchesExpiryFilter(account, filter)))
}

/** 展示用剩余天数文案 */
export function formatRemainingDays(days: number | null): string {
  if (days === null)
    return '无期限'
  if (days <= 0)
    return `已过期 ${Math.abs(days)} 天`
  if (days === 1)
    return '剩 1 天'
  return `剩 ${days} 天`
}

/** 工具栏下拉项（顺序：全部 → 需关注 → 各窗口） */
export const EXPIRY_FILTER_OPTIONS: { value: ExpiryFilter, label: string }[] = [
  { value: 'all', label: '全部临期状态' },
  { value: 'attention', label: '需关注（≤7 天）' },
  ...EXPIRY_BUCKETS.map(item => ({ value: item.id, label: item.label })),
]
