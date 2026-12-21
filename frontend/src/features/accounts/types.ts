import type { ChannelId } from '@/types/api'

/** 账号状态枚举：各渠道适配器必须归一到这 7 种，UI 只认它 */
export type AccountStatus = 'ready' | 'cooling' | 'exhausted' | 'expired' | 'disabled' | 'error' | 'unknown'

/** 额度包（渠道差异只体现在字段来源） */
export interface QuotaPackage {
  name: string
  limit: number | null
  remain: number | null
  /** epoch 毫秒 */
  expireAt: number | null
}

/** 临期分组：已过期 / ≤1 天 / ≤3 天 / ≤5 天 / ≤7 天 / 更远 / 无期限 */
export type ExpiryBucket = 'expired' | 'd1' | 'd3' | 'd5' | 'd7' | 'later' | 'none'

export interface NormalizedQuota {
  remain: number | null
  limit: number | null
  used: number | null
  unit: 'credits' | 'points'
}

/**
 * 前端统一领域模型。所有页面、组件、筛选、导出都只依赖它，
 * 不再直接触碰各渠道原始 JSON。
 */
export interface NormalizedAccount {
  /** 渠道内唯一主键，动作接口靠它寻址 */
  uid: string
  channel: ChannelId
  /** 主展示名：昵称 > 邮箱 > uid */
  label: string
  email: string | null
  nickname: string | null
  enabled: boolean
  status: AccountStatus
  quota: NormalizedQuota
  packages: QuotaPackage[]
  /** 凭证过期时间（epoch 毫秒） */
  expiresAt: number | null
  /** 额度最近过期时间（epoch 毫秒） */
  quotaExpiresAt: number | null
  /** 距最近临期还有多少天（负数=已过期，null=无期限） */
  daysRemaining: number | null
  expiryBucket: ExpiryBucket
  note: string | null
  plan: string | null
  checkedInToday: boolean | null
  checkinCredits: number | null
  /** 冷却剩余秒数，0 表示未冷却 */
  cooldownSeconds: number
  lastError: string | null
  /** 渠道特异性信息（如 trae 的 quota_packs 名称、workbuddy 的产品状态） */
  extra: Record<string, unknown>
  /** 脱敏后的原始视图，供额度抽屉「查看原文/导出」使用 */
  raw: unknown
}

export interface ChannelSummary {
  total: number
  enabled: number
  healthy: number
  cooling: number
  expired: number
  attention: number
  quotaRemain: number
  quotaLimit: number
}

export interface AccountsFetchResult {
  accounts: NormalizedAccount[]
  summary: ChannelSummary
  /** 渠道是否启用；未启用时 accounts 为空且 disabledReason 有值 */
  enabled: boolean
  disabledReason: string | null
  /** 渠道健康检查信息（workbuddy 有，trae 有 health，codearts/quwork 无） */
  health: { ok: boolean, message: string } | null
  fetchedAt: number
}

/** 渠道切换用的轻量摘要（计数来自各渠道自己的查询） */
export interface ChannelTab {
  id: ChannelId
  label: string
  count: number
  disabledReason: string | null
}
