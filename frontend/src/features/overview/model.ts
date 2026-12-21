import type { AccountRow, AccountsPayload, ChannelOverview, UsagePerf, UsageSummary } from './types'

export type RealmKind = 'workbuddy' | 'channel' | 'auto'

export const AUTO_REALM = 'auto'

export interface RealmMeta {
  label: string
  short: string
  domain: string
  kind: RealmKind
  unit: string
}

export const REALM_META: Record<string, RealmMeta> = {
  auto: {
    label: '全局自动（临期优先）',
    short: '全局自动',
    domain: '跨通道自动调度',
    kind: 'auto',
    unit: '积分',
  },
  cn: {
    label: '国内版',
    short: '国内',
    domain: 'copilot.tencent.com',
    kind: 'workbuddy',
    unit: '积分',
  },
  intl: {
    label: '国际版',
    short: '国际',
    domain: 'www.workbuddy.ai',
    kind: 'workbuddy',
    unit: '积分',
  },
  codearts: {
    label: 'CodeArts',
    short: 'CodeArts',
    domain: 'snap-access.cn-north-4.myhuaweicloud.com',
    kind: 'channel',
    unit: '积分',
  },
  quwork: {
    label: 'QuWork',
    short: 'QuWork',
    domain: 'llm.quwork.cn',
    kind: 'channel',
    unit: '积分',
  },
  doubaowork: {
    label: '豆包工作',
    short: '豆包工作',
    domain: 'www.doubao.com',
    kind: 'channel',
    unit: '积分',
  },
  trae: {
    label: 'Trae',
    short: 'Trae',
    domain: 'trae.cn',
    kind: 'channel',
    unit: '额度',
  },
}

export const CHANNEL_REALMS = [
  'codearts',
  'quwork',
  'doubaowork',
  'trae',
] as const

export const DEFAULT_REALMS = [
  'cn',
  'codearts',
  'quwork',
  'doubaowork',
  'trae',
  'intl',
]

export interface RealmView {
  id: string
  label: string
  short: string
  domain: string
  kind: RealmKind
  unit: string
  configured: boolean
  tone: 'online' | 'partial' | 'offline'
}

function num(value: unknown): number {
  if (value === null || value === undefined || value === '') {
    return 0
  }
  const parsed = typeof value === 'number'
    ? value
    : Number(value)
  return Number.isFinite(parsed)
    ? parsed
    : 0
}

/** 与后端 is_acct_active 同一口径：启用且没有触发保留 / 限额护栏。 */
export function isAccountActive(row: AccountRow): boolean {
  return row.enabled === true
    && row.reserveBlocked !== true
    && row.dailyLimitBlocked !== true
    && row.creditLimitReached !== true
}

export function accountsOfRealm(payload: AccountsPayload | undefined, realm: string): AccountRow[] {
  return (payload?.accounts ?? []).filter(row => row.realm === realm)
}

export function activeAccountsOfRealm(payload: AccountsPayload | undefined, realm: string): AccountRow[] {
  return accountsOfRealm(payload, realm).filter(isAccountActive)
}

export function creditsSum(rows: AccountRow[], field: 'remain' | 'size'): number {
  return rows.reduce((total, row) => total + num(row.credits?.[field]), 0)
}

interface HealthChannelShape {
  configured?: boolean
  ok?: boolean
  accounts?: number
  healthy?: number
  ready?: number
  total?: number
}

function channelAvailable(healthChannel: HealthChannelShape | undefined): number {
  if (!healthChannel) {
    return 0
  }
  if (typeof healthChannel.healthy === 'number') {
    return healthChannel.healthy
  }
  if (typeof healthChannel.ready === 'number') {
    return healthChannel.ready
  }
  return 0
}

export interface BuildRealmViewsInput {
  current?: string
  options?: string[]
  accounts?: AccountsPayload
  health?: Record<string, unknown> | null
}

/** 侧栏之外的页面也用它：渠道标签的唯一推导，不在模板里散写。 */
export function buildRealmViews(input: BuildRealmViewsInput): RealmView[] {
  const options = ((input.options ?? []).length > 0
    ? (input.options ?? [])
    : DEFAULT_REALMS).filter(Boolean)
  const health = (input.health ?? {})

  const views = options.map((id) => {
    const meta = REALM_META[id] ?? {
      label: id,
      short: id,
      domain: '',
      kind: 'channel' as const,
      unit: '积分',
    }
    if (meta.kind === 'auto') {
      // 全局自动池不是真实通道：把 WorkBuddy 账号池与三个渠道的 health
      // 汇总起来判断是否可用（与后端 autoPoolReady 的候选口径一致）。
      const rows = input.accounts?.accounts ?? []
      let active = rows.filter(isAccountActive).length
      let total = rows.length
      for (const id of CHANNEL_REALMS) {
        const channel = health[id] as HealthChannelShape | undefined
        if (!channel) {
          continue
        }
        total += typeof channel.accounts === 'number'
          ? channel.accounts
          : typeof channel.total === 'number'
            ? channel.total
            : Number(channel.configured === true)
        active += channelAvailable(channel)
      }
      return {
        id,
        label: meta.label,
        short: meta.short,
        domain: meta.domain,
        kind: meta.kind,
        unit: meta.unit,
        configured: total > 0,
        tone: active > 0
          ? 'online'
          : total > 0
            ? 'partial'
            : 'offline',
      } satisfies RealmView
    }
    if (meta.kind === 'workbuddy') {
      const rows = accountsOfRealm(input.accounts, id)
      const active = rows.filter(isAccountActive).length
      return {
        id,
        label: meta.label,
        short: meta.short,
        domain: meta.domain,
        kind: meta.kind,
        unit: meta.unit,
        configured: rows.length > 0,
        tone: active > 0
          ? 'online'
          : rows.length > 0
            ? 'partial'
            : 'offline',
      } satisfies RealmView
    }
    const channel = health[id] as HealthChannelShape | undefined
    const hasGranularCounts = typeof channel?.healthy === 'number' || typeof channel?.ready === 'number'
    const available = channelAvailable(channel)
    const total = typeof channel?.accounts === 'number'
      ? channel.accounts
      : typeof channel?.total === 'number'
        ? channel.total
        : Number(channel?.configured === true)
    const tone: RealmView['tone'] = hasGranularCounts
      ? (available > 0
          ? 'online'
          : total > 0
            ? 'partial'
            : 'offline')
      : (channel?.configured === true && channel?.ok !== false
          ? 'online'
          : total > 0
            ? 'partial'
            : 'offline')
    return {
      id,
      label: meta.label,
      short: meta.short,
      domain: meta.domain,
      kind: meta.kind,
      unit: meta.unit,
      configured: total > 0,
      tone,
    } satisfies RealmView
  })

  // 全局自动在最前，国际版放最后；其余按已配置在前、未配置在后，同组保持后端 options 的稳定顺序
  return views.sort((a, b) => (Number(b.id === AUTO_REALM) - Number(a.id === AUTO_REALM))
    || (Number(a.id === 'intl') - Number(b.id === 'intl'))
    || (Number(b.configured) - Number(a.configured))
    || (options.indexOf(a.id) - options.indexOf(b.id)))
}

export interface CurrentModelInput {
  realm: string
  accounts?: AccountsPayload
  health?: unknown
  usage?: UsageSummary
  perf?: UsagePerf
  channel?: ChannelOverview
  keyCount?: number
}

export interface CurrentModel extends RealmMeta {
  realm: string
  isWorkbuddy: boolean
  credits: number
  creditsTotal: number
  accounts: number
  accountsTotal: number
  requests: number
  callCredit: number
  successRate: number
  hasSuccessRate: boolean
  sampled: number
  keys: number
  source: string
}

function pickNumber(...candidates: Array<number | string | null | undefined>): number {
  for (const candidate of candidates) {
    if (candidate === null || candidate === undefined || candidate === '') {
      continue
    }
    const parsed = typeof candidate === 'number'
      ? candidate
      : Number(candidate)
    if (Number.isFinite(parsed)) {
      return parsed
    }
  }
  return 0
}

/** 当前渠道 -> 四列指标 + 底部分页数据源的唯一换算入口。 */
export function buildCurrentModel(input: CurrentModelInput): CurrentModel {
  const realm = input.realm
  const meta = REALM_META[realm] ?? REALM_META.cn!
  const health = (input.health ?? {}) as Record<string, unknown>
  const requests = pickNumber(input.usage?.requests)
  const sampled = pickNumber(input.perf?.sampled, input.usage?.requests)
  const hasSuccessRate = typeof input.perf?.success_rate_pct === 'number'
    && Number.isFinite(input.perf.success_rate_pct)
    && sampled > 0
  const base = {
    realm,
    label: meta.label,
    short: meta.short,
    domain: meta.domain,
    kind: meta.kind,
    unit: meta.unit,
    isWorkbuddy: meta.kind === 'workbuddy',
    requests,
    callCredit: pickNumber(input.usage?.credit),
    successRate: hasSuccessRate ? input.perf!.success_rate_pct! : 0,
    hasSuccessRate,
    sampled,
    keys: input.keyCount ?? 0,
    source: input.usage?.log_file ?? '',
  }

  if (meta.kind === 'auto') {
    // 全局自动池：汇总全部真实通道的账号池（WorkBuddy 的 credits 字段 + 各
    // 渠道 health 的账号数），让概览四列在虚拟出口下仍有可读数字。
    const rows = input.accounts?.accounts ?? []
    const active = rows.filter(isAccountActive)
    let accounts = active.length
    let accountsTotal = rows.length
    const credits = creditsSum(active, 'remain')
    const creditsTotal = creditsSum(rows, 'size')
    for (const id of CHANNEL_REALMS) {
      const channel = health[id] as HealthChannelShape | undefined
      if (channel === undefined) {
        continue
      }
      accounts += channelAvailable(channel)
      accountsTotal += pickNumber(channel.accounts, channel.total)
    }
    return {
      ...base,
      credits,
      creditsTotal,
      accounts,
      accountsTotal,
    }
  }

  if (meta.kind === 'workbuddy') {
    const rows = accountsOfRealm(input.accounts, realm)
    const active = rows.filter(isAccountActive)
    return {
      ...base,
      credits: creditsSum(active, 'remain'),
      creditsTotal: creditsSum(rows, 'size'),
      accounts: active.length,
      accountsTotal: rows.length,
    }
  }

  const channelHealth = (health[realm] ?? {}) as HealthChannelShape
  const stats = input.channel?.stats ?? {}
  return {
    ...base,
    credits: pickNumber(stats.credits, stats.quota_remain, stats.total_remain),
    creditsTotal: pickNumber(stats.credits_total, stats.quota_limit),
    accounts: pickNumber(stats.healthy, stats.ready, channelHealth.healthy, channelHealth.ready),
    accountsTotal: pickNumber(stats.total, channelHealth.total, channelHealth.accounts),
  }
}
