import type { ExpiryBucket } from '../types'

/**
 * 纯函数模块：`bucketOfDays` 同时被 expiry（筛选/文案）与 normalize（归一化时落桶）使用。
 * 单独成文件是为了让 normalize → buckets 单向依赖，expiry ↔ normalize 不形成环。
 */
export function bucketOfDays(days: number | null): ExpiryBucket {
  if (days === null || Number.isNaN(days))
    return 'none'
  if (days <= 0)
    return 'expired'
  if (days <= 1)
    return 'd1'
  if (days <= 3)
    return 'd3'
  if (days <= 5)
    return 'd5'
  if (days <= 7)
    return 'd7'
  return 'later'
}
