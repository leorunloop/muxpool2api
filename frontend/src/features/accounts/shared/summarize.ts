import type { ChannelSummary, NormalizedAccount } from '../types'

/** 汇总口径统一在前端算：各渠道 stats 字段名不一致，不能信后端口径 */
export function summarizeAccounts(accounts: NormalizedAccount[]): ChannelSummary {
  const summary: ChannelSummary = {
    total: accounts.length,
    enabled: 0,
    healthy: 0,
    cooling: 0,
    expired: 0,
    attention: 0,
    quotaRemain: 0,
    quotaLimit: 0,
  }
  for (const account of accounts) {
    if (account.enabled)
      summary.enabled += 1
    if (account.status === 'ready')
      summary.healthy += 1
    if (account.status === 'cooling')
      summary.cooling += 1
    if (account.status === 'expired' || (account.daysRemaining !== null && account.daysRemaining <= 0))
      summary.expired += 1
    if (account.daysRemaining !== null && account.daysRemaining <= 7)
      summary.attention += 1
    summary.quotaRemain += account.quota.remain ?? 0
    summary.quotaLimit += account.quota.limit ?? 0
  }
  summary.quotaRemain = Math.round(summary.quotaRemain * 100) / 100
  summary.quotaLimit = Math.round(summary.quotaLimit * 100) / 100
  return summary
}

/** 跨渠道总汇总（概览卡片用） */
export function mergeSummaries(list: ChannelSummary[]): ChannelSummary {
  return list.reduce<ChannelSummary>(
    (acc, item) => ({
      total: acc.total + item.total,
      enabled: acc.enabled + item.enabled,
      healthy: acc.healthy + item.healthy,
      cooling: acc.cooling + item.cooling,
      expired: acc.expired + item.expired,
      attention: acc.attention + item.attention,
      quotaRemain: Math.round((acc.quotaRemain + item.quotaRemain) * 100) / 100,
      quotaLimit: Math.round((acc.quotaLimit + item.quotaLimit) * 100) / 100,
    }),
    {
      total: 0,
      enabled: 0,
      healthy: 0,
      cooling: 0,
      expired: 0,
      attention: 0,
      quotaRemain: 0,
      quotaLimit: 0,
    },
  )
}
