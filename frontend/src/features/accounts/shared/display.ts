import type { NormalizedAccount } from '../types'
import { dayjs, formatCredits } from '@/lib/format'

/**
 * 账号池表格的纯展示派生：状态胶囊、头像色调、临期/凭证文案、签到、用量、调度。
 * 全部只读入寄存器（NormalizedAccount），不发起任何请求，便于表格与检查器共用。
 */

type Json = Record<string, unknown>

/** 两个 WorkBuddy realm 共用一套渠道语义（列、入口、产品线） */
export function isWorkbuddyChannel(channel: string): boolean {
  return channel === 'workbuddy-cn' || channel === 'workbuddy-intl'
}

export type PillTone = 'ok' | 'warn' | 'danger' | 'muted' | 'info'

export interface StatusMeta {
  label: string
  tone: PillTone
  /** 副行文案：仅非默认状态才有 */
  sub: string
}

const AVATAR_TONES = [
  'blue',
  'indigo',
  'emerald',
  'amber',
  'rose',
  'slate',
] as const

export function avatarTone(account: NormalizedAccount, index: number): string {
  if (account.status === 'disabled')
    return 'slate'
  if (account.status === 'expired')
    return 'rose'
  return AVATAR_TONES[index % AVATAR_TONES.length] ?? 'blue'
}

export interface AccountDisplayMeta {
  /** 主标题：可读昵称 / 脱敏手机号 / 机器 ID 提权后的备注 / 紧凑短 ID（不含省略号） */
  title: string
  /** 悬停完整标识（包含原始名称、UID、邮箱） */
  fullTitle: string
  /** 是否已将 note 提权为主标题（为 true 时主行不再重复渲染 note 胶囊） */
  notePromoted: boolean
  /** 头像文案（2 位数字 / 2 位短标识末位 / 跳过装饰符号的首字） */
  avatar: string
  /** 副行第 1 段：套餐或端类型（保证 6 渠道永远稳定双行） */
  planText: string
  /** 副行第 2 段：按需展示的短 UID 标识（备注提权或同名昵称时补出） */
  identityTag: string
  /** 副行完整文本 */
  subline: string
}

export interface AccountDisplayOptions {
  /** 同列表存在多个相同主标题时，副行自动补出短 UID 区分 */
  duplicateLabel?: boolean
}

const RAW_PHONE_RE = /^1[3-9]\d{9}$/
const MASKED_PHONE_RE = /^\d{3}\*+\d{2,}$/
const HEX_HASH_RE = /^[0-9a-f]{16,}$/i
const UUID_RE = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i
const PREFIXED_ID_RE = /^(?:dw|db|qw|trae|ca|wb|doubao)-[\w-]{4,}$/i
const LONG_DIGITS_RE = /^\d{12,}$/

export function isRawPhone(value: string): boolean {
  return RAW_PHONE_RE.test(value.trim())
}

export function isMaskedPhone(value: string): boolean {
  return MASKED_PHONE_RE.test(value.trim())
}

export function maskPhone(value: string): string {
  const trimmed = value.trim()
  if (RAW_PHONE_RE.test(trimmed))
    return `${trimmed.slice(0, 3)}****${trimmed.slice(-4)}`
  return trimmed
}

export function isMachineId(value: string): boolean {
  const trimmed = value.trim()
  if (!trimmed)
    return false
  return HEX_HASH_RE.test(trimmed)
    || UUID_RE.test(trimmed)
    || PREFIXED_ID_RE.test(trimmed)
    || LONG_DIGITS_RE.test(trimmed)
}

/**
 * 将长机器 ID / 哈希规整为紧凑且不含省略号的短标识（如 `#7c389a`、`db-654321`）。
 */
export function shortUid(value: string): string {
  const trimmed = value.trim()
  if (!trimmed)
    return ''
  if (PREFIXED_ID_RE.test(trimmed) && trimmed.length <= 12)
    return trimmed
  const alnum = trimmed.replace(/[^0-9a-z]/gi, '')
  if (alnum.length > 6)
    return `#${alnum.slice(-6)}`
  return `#${alnum || trimmed}`
}

function extractAvatar(text: string, machine: boolean): string {
  const trimmed = text.trim()
  if (!trimmed)
    return '?'
  if (MASKED_PHONE_RE.test(trimmed) || RAW_PHONE_RE.test(trimmed))
    return trimmed.slice(-2)
  if (/^\d{2,}$/.test(trimmed))
    return trimmed.slice(-2)
  if (machine || trimmed.startsWith('#') || PREFIXED_ID_RE.test(trimmed)) {
    const alnum = trimmed.replace(/[^0-9a-z]/gi, '')
    if (alnum.length >= 2)
      return alnum.slice(-2).toUpperCase()
    if (alnum.length === 1)
      return alnum.toUpperCase()
  }
  // 跳过前导标点/符号，以及中文昵称前的装饰性单字母（如 o若木扶光o → 若）
  let cleaned = trimmed.replace(/^[\s\p{P}\p{S}]+/u, '')
  if (/^[ox][\u4E00-\u9FFF]/i.test(cleaned))
    cleaned = cleaned.slice(1)
  return Array.from(cleaned || trimmed).slice(0, 1).join('').toUpperCase()
}

function resolvePlanText(account: NormalizedAccount): string {
  const extra = (account.extra ?? {}) as Json
  const parts: string[] = []
  const rawPlan = typeof account.plan === 'string'
    ? account.plan.trim()
    : ''
  if (rawPlan) {
    parts.push(rawPlan)
  }
  else if (account.channel === 'trae') {
    const source = typeof extra.source === 'string'
      ? extra.source.trim().toLowerCase()
      : ''
    if (source === 'oauth')
      parts.push('OAuth')
    else if (source === 'local' || source === 'desktop')
      parts.push('本地导入')
    else
      parts.push('待刷新')
  }
  else if (account.channel === 'doubaowork') {
    const appId = typeof extra.localAppId === 'string'
      ? extra.localAppId.trim()
      : ''
    parts.push(appId === '497858'
      ? '网页版'
      : appId === '582478'
        ? '桌面版'
        : 'Cookie 版')
  }
  else if (isWorkbuddyChannel(account.channel)) {
    parts.push('WorkBuddy')
  }
  else {
    parts.push('待刷新')
  }

  if (extra.apiKey === true)
    parts.push('API Key')
  return parts.join(' · ')
}

/**
 * 方案 A（智能提权）：
 * - 可读昵称 / 脱敏或明文手机号：主行保留原名（明文手机号自动脱敏），note 仍作标签；
 * - 机器 ID / 哈希：有 note 时只展示 note，彻底隐藏机器码；仅在无昵称且无 note 时展示紧凑短 ID；
 * - 全程不产生 `...` / `…` 截断符。
 */
export function accountDisplay(
  account: NormalizedAccount,
  options: AccountDisplayOptions = {},
): AccountDisplayMeta {
  const rawLabel = [account.label, account.nickname, account.uid]
    .find(value => typeof value === 'string' && value.trim() !== '')
    ?.trim() ?? '未知账号'
  const note = (account.note ?? '').trim()
  const machine = isMachineId(rawLabel)

  let title: string
  let notePromoted = false
  let identityTag = ''

  if (machine && note !== '') {
    title = note
    notePromoted = true
  }
  else if (machine) {
    title = shortUid(rawLabel)
  }
  else {
    title = maskPhone(rawLabel)
    if (options.duplicateLabel && note === '' && account.uid)
      identityTag = shortUid(account.uid)
  }

  const avatar = extractAvatar(title, machine && !notePromoted)
  const planText = resolvePlanText(account)
  const subline = identityTag
    ? `${planText} · ${identityTag}`
    : planText

  const fullParts = [rawLabel]
  if (account.uid && account.uid !== rawLabel)
    fullParts.push(account.uid)
  if (account.email !== null && account.email !== '')
    fullParts.push(account.email)

  return {
    title,
    fullTitle: fullParts.join(' · '),
    notePromoted,
    avatar,
    planText,
    identityTag,
    subline,
  }
}

export function avatarText(account: NormalizedAccount): string {
  return accountDisplay(account).avatar
}

function extraOf(account: NormalizedAccount): Json {
  return (account.extra ?? {})
}

function num(value: unknown): number | null {
  const parsed = typeof value === 'number'
    ? value
    : Number(value)
  return Number.isFinite(parsed)
    ? parsed
    : null
}

export function disabledModelCount(account: NormalizedAccount): number {
  const list = extraOf(account).disabledModels
  return Array.isArray(list)
    ? list.length
    : 0
}

export function statusMeta(account: NormalizedAccount): StatusMeta {
  const extra = extraOf(account)
  if ((num(extra.restrictedFor) ?? 0) > 0)
    return { label: '风控限制', tone: 'danger', sub: '需官方申诉' }

  switch (account.status) {
    case 'ready':
      return {
        label: '可用',
        tone: 'ok',
        sub: defaultSub(account),
      }
    case 'cooling': {
      const minutes = Math.max(1, Math.round((account.cooldownSeconds ?? 0) / 60))
      return { label: '冷却中', tone: 'warn', sub: `冷却 ${minutes} 分钟` }
    }
    case 'exhausted':
      return {
        label: '额度用尽',
        tone: 'warn',
        sub: defaultSub(account),
      }
    case 'expired':
      return { label: '凭证失效', tone: 'danger', sub: '需重新登录' }
    case 'disabled':
      return { label: '停用', tone: 'muted', sub: '' }
    case 'error':
      return { label: '异常', tone: 'danger', sub: account.lastError ?? '需检查' }
    case 'unknown':
    default:
      return { label: '未知', tone: 'muted', sub: '' }
  }
}

function defaultSub(account: NormalizedAccount): string {
  const extra = extraOf(account)
  if (extra.apiKey === true)
    return 'API Key'
  if (extra.tasksEnabled === false)
    return '任务关'
  return ''
}

export interface ExpiryMeta {
  text: string
  tone: 'ok' | 'warn' | 'danger' | 'muted'
}

export function quotaExpiry(account: NormalizedAccount): ExpiryMeta {
  const days = account.daysRemaining
  if (days === null || days === undefined)
    return { text: '长期', tone: 'muted' }
  if (days <= 0)
    return { text: '已过期', tone: 'danger' }
  return {
    text: `剩 ${days} 天`,
    tone: days <= 3
      ? 'danger'
      : days <= 7
        ? 'warn'
        : 'ok',
  }
}

export function credentialExpiry(account: NormalizedAccount): string {
  const at = account.expiresAt
  if (at === null || at === undefined)
    return '长期'
  // 兼容秒/毫秒两种时间戳：只有小于 1e12 才按秒处理
  const millis = at < 1e12
    ? at * 1000
    : at
  const days = Math.ceil((millis - Date.now()) / 86_400_000)
  if (!Number.isFinite(days) || days <= 0)
    return '已过期'
  if (days > 3650)
    return '长期'
  return `${days} 天`
}

/**
 * 积分上限文案：满额（remain === limit）或上限未知时返回空串，
 * 避免表格里出现「2,570 / 2,570」这种同值重复。
 */
export function quotaLimit(account: NormalizedAccount): number | null {
  const { remain, limit } = account.quota
  if (limit === null || limit === undefined || limit <= 0)
    return null
  if (remain !== null && remain !== undefined && Number(remain) === Number(limit))
    return null
  return limit
}

/**
 * 凭证过期副行：与主行（quotaExpiry）表达同一件事或长期有效时返回空串，
 * 其余明确带「凭证」前缀，避免与上行额度剩余天数语义混淆。
 */
export function expirySub(account: NormalizedAccount): string {
  const main = quotaExpiry(account).text
  const sub = credentialExpiry(account)
  if (sub === '长期' || main === sub)
    return ''
  const m = /^剩 (\d+) 天$/.exec(main)
  if (m && sub === `${m[1]} 天`)
    return ''
  if (sub === '已过期')
    return '凭证已过期'
  return `凭证 ${sub}`
}

export interface CheckinMeta {
  main: 'checkin' | 'idle' | 'none'
  sub: string
  tip: string
}

export function checkinMeta(account: NormalizedAccount): CheckinMeta {
  const extra = extraOf(account)
  const streak = num(extra.checkinStreak) ?? 0
  const tipParts: string[] = []
  if (account.checkinCredits !== null && account.checkinCredits !== undefined && account.checkinCredits > 0)
    tipParts.push(`今日 +${formatCredits(account.checkinCredits)} 积分`)
  if (extra.lastCheckin !== null && extra.lastCheckin !== undefined)
    tipParts.push(`上次签到 ${shortTime(extra.lastCheckin)}`)

  if (account.checkedInToday === true) {
    const sub = account.checkinCredits !== null && account.checkinCredits !== undefined && account.checkinCredits > 0
      ? `+${formatCredits(account.checkinCredits)} 积分`
      : streak > 0
        ? `连签 ${streak} 天`
        : ''
    return { main: 'checkin', sub, tip: tipParts.join(' · ') || '今日已签到' }
  }
  if (account.checkedInToday === false) {
    const sub = !isWorkbuddyChannel(account.channel) && extra.checkinDate !== undefined
      ? shortTime(extra.checkinDate)
      : ''
    return { main: 'idle', sub, tip: tipParts.join(' · ') || '今日未签到' }
  }
  return { main: 'none', sub: '', tip: '该渠道无签到任务' }
}

export interface UsageMeta {
  requests: number | null
  tokens: number | null
  cachePct: number | null
}

export function usageMeta(account: NormalizedAccount): UsageMeta {
  const extra = extraOf(account)
  const raw = (account.raw ?? {}) as Json
  const pick = (...keys: string[]): number | null => {
    for (const key of keys) {
      const value = num(extra[key]) ?? num(raw[key])
      if (value !== null)
        return value
    }
    return null
  }
  return {
    requests: pick('todayRequests', 'requestsToday', 'today_requests', 'requests_today'),
    tokens: pick('tokensToday', 'todayTokens', 'dailyTokensToday', 'tokens_today'),
    cachePct: pick('cacheHitPct', 'cacheHitPercent', 'cache_hit_pct'),
  }
}

export function proxyLabel(account: NormalizedAccount): string {
  const extra = extraOf(account)
  const slot = extra.proxySlot
  if (typeof slot === 'string' && slot !== '')
    return slot
  if (typeof extra.proxy === 'string' && extra.proxy !== '')
    return '自定义出口'
  return '直连'
}

export function weightOf(account: NormalizedAccount): number {
  return num(extraOf(account).weight) ?? 1
}

export function identityOf(account: NormalizedAccount): string {
  const extra = extraOf(account)
  if (isWorkbuddyChannel(account.channel)) {
    const product = extra.product
    if (product === 'vscode')
      return 'VSCode'
    if (product === 'cli')
      return 'CLI'
    return 'WB'
  }
  if (account.channel === 'codearts')
    return 'CA'
  if (account.channel === 'quwork')
    return 'QW'
  if (account.channel === 'doubaowork')
    return 'DW'
  return 'TR'
}

export function updatedLabel(account: NormalizedAccount): string {
  const extra = extraOf(account)
  const candidate = extra.updatedAt ?? extra.checkinDate ?? extra.creditsFetchedAt ?? extra.lastCheckin
  return shortTime(candidate)
}

export function concurrencyLabel(account: NormalizedAccount): string {
  const extra = extraOf(account)
  const active = num(extra.activeConcurrent) ?? num(extra.inFlight)
  const max = num(extra.maxConcurrent)
  if (active === null)
    return ''
  return max !== null
    ? `并发 ${active}/${max}`
    : `并发 ${active}`
}

export function sublineScheduler(account: NormalizedAccount): string {
  const identity = identityOf(account)
  const updated = updatedLabel(account)
  const concurrent = concurrencyLabel(account)
  const parts = [
    identity,
    isWorkbuddyChannel(account.channel)
      ? ''
      : concurrent,
    updated,
  ].filter(Boolean)
  return parts.join(' · ')
}

export interface CooldownItem {
  model: string
  until: number
  text: string
}

export function cooldownItems(account: NormalizedAccount): CooldownItem[] {
  const extra = extraOf(account)
  const raw = (account.raw ?? {}) as Json
  const list = Array.isArray(extra.modelCooldowns)
    ? extra.modelCooldowns
    : Array.isArray(raw.modelCooldowns)
      ? raw.modelCooldowns
      : []
  const items: CooldownItem[] = []
  for (const entry of list) {
    const row = (entry ?? {}) as Json
    const model = String(row.model ?? '')
    const until = num(row.expiresAt) ?? num(row.expires_at) ?? 0
    if (model === '')
      continue
    items.push({
      model,
      until,
      text: until > 0
        ? `恢复 ${shortTime(until)}`
        : '已恢复',
    })
  }
  return items
}

export function shortTime(value: unknown): string {
  if (value === null || value === undefined || value === '')
    return '—'
  if (typeof value === 'number') {
    const seconds = value > 1e12
      ? value / 1000
      : value
    const parsed = dayjs.unix(seconds)
    return parsed.isValid()
      ? parsed.format('HH:mm')
      : '—'
  }
  const parsed = dayjs(String(value))
  return parsed.isValid()
    ? parsed.format('HH:mm')
    : '—'
}

export function isAttention(account: NormalizedAccount): boolean {
  return account.status !== 'ready' && account.status !== 'disabled'
}
