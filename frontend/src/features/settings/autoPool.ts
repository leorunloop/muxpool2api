/**
 * 全局自动池（settings.json 的 auto_pool 段）表单契约。
 *
 * 与后端 AutoPoolConfig 对齐：enabled（默认 true）、sticky_ttl_seconds（默认 900，
 * 夹取 30–86400）、max_failovers（默认 3，夹取 1–8）、exclude_realms（小写、去重）。
 * 每次调度后端都会重新读取最新配置，保存后立即生效，无需重启。
 */
import { asBoolOr, asNumberFromInput, asRecord, asTrimmedTextList } from '@/lib/coerce'

/** 可被排除出自动池的真实通道（与后端 autoPoolRealms 一致，不含 "auto" 自身）。 */
export const AUTO_POOL_REALMS = [
  'cn',
  'intl',
  'codearts',
  'quwork',
  'doubaowork',
  'trae',
] as const
export type AutoPoolRealm = typeof AUTO_POOL_REALMS[number]

export const AUTO_POOL_REALM_LABELS: Record<AutoPoolRealm, string> = {
  cn: 'WorkBuddy 国内',
  intl: 'WorkBuddy 国际',
  codearts: 'CodeArts',
  quwork: 'QuWork',
  doubaowork: '豆包工作',
  trae: 'Trae',
}

export const AUTO_POOL_DEFAULTS = {
  enabled: true,
  stickyTtlSeconds: 900,
  maxFailovers: 3,
} as const

export const AUTO_POOL_STICKY_TTL_MIN = 30
export const AUTO_POOL_STICKY_TTL_MAX = 86400
export const AUTO_POOL_MAX_FAILOVERS_MIN = 1
export const AUTO_POOL_MAX_FAILOVERS_MAX = 8

export interface AutoPoolSettings {
  enabled: boolean
  stickyTtlSeconds: number
  maxFailovers: number
  excludeRealms: AutoPoolRealm[]
}

/** 表单态（数字以文本输入，提交前校验）。 */
export interface AutoPoolFormState {
  enabled: boolean
  stickyTtlSeconds: string
  maxFailovers: string
  excludeRealms: AutoPoolRealm[]
}

function normalizeAutoPoolRealms(value: unknown): AutoPoolRealm[] {
  const seen = new Set<string>()
  const out: AutoPoolRealm[] = []
  for (const item of asTrimmedTextList(value)) {
    const lower = item.toLowerCase()
    if ((AUTO_POOL_REALMS as readonly string[]).includes(lower) && !seen.has(lower)) {
      seen.add(lower)
      out.push(lower as AutoPoolRealm)
    }
  }
  // 按固定顺序输出，避免勾选顺序影响基线比较与提交内容。
  return AUTO_POOL_REALMS.filter(realm => seen.has(realm))
}

/** 容错解析 settings.json（或 /settings 详情）中的 auto_pool 段。 */
export function normalizeAutoPoolSettings(input: unknown): AutoPoolSettings {
  const section = asRecord(input)
  return {
    enabled: asBoolOr(section.enabled, AUTO_POOL_DEFAULTS.enabled),
    stickyTtlSeconds: asNumberFromInput(section.sticky_ttl_seconds, AUTO_POOL_DEFAULTS.stickyTtlSeconds),
    maxFailovers: asNumberFromInput(section.max_failovers, AUTO_POOL_DEFAULTS.maxFailovers),
    excludeRealms: normalizeAutoPoolRealms(section.exclude_realms),
  }
}

export function autoPoolFormFrom(settings: AutoPoolSettings): AutoPoolFormState {
  return {
    enabled: settings.enabled,
    stickyTtlSeconds: String(settings.stickyTtlSeconds),
    maxFailovers: String(settings.maxFailovers),
    excludeRealms: [...settings.excludeRealms],
  }
}

export function autoPoolSignature(form: AutoPoolFormState): string {
  // excludeRealms 以位图形式参与签名，勾选顺序不同不算改动。
  const mask = AUTO_POOL_REALMS.reduce((acc, realm, index) => (
    form.excludeRealms.includes(realm)
      ? acc | (1 << index)
      : acc
  ), 0)
  return JSON.stringify([
    form.enabled,
    form.stickyTtlSeconds.trim(),
    form.maxFailovers.trim(),
    mask,
  ])
}

function strictIntText(value: string): boolean {
  return /^-?\d+$/.test(value.trim())
}

/** 返回字段 key → 错误文案；空对象表示可以提交。 */
export function autoPoolErrors(form: AutoPoolFormState): Record<string, string> {
  const errors: Record<string, string> = {}
  const ttl = Number(form.stickyTtlSeconds)
  if (!strictIntText(form.stickyTtlSeconds)
    || ttl < AUTO_POOL_STICKY_TTL_MIN
    || ttl > AUTO_POOL_STICKY_TTL_MAX) {
    errors.sticky_ttl_seconds = `会话粘性时长必须是 ${AUTO_POOL_STICKY_TTL_MIN}–${AUTO_POOL_STICKY_TTL_MAX} 的整数（秒）`
  }
  const failovers = Number(form.maxFailovers)
  if (!strictIntText(form.maxFailovers)
    || failovers < AUTO_POOL_MAX_FAILOVERS_MIN
    || failovers > AUTO_POOL_MAX_FAILOVERS_MAX) {
    errors.max_failovers = `最大跨通道切换次数必须是 ${AUTO_POOL_MAX_FAILOVERS_MIN}–${AUTO_POOL_MAX_FAILOVERS_MAX} 的整数`
  }
  return errors
}

/** 生成 POST /settings/save 的 auto_pool 子补丁（整段提交，四个字段齐全）。 */
export function buildAutoPoolPatch(form: AutoPoolFormState): {
  enabled: boolean
  sticky_ttl_seconds: number
  max_failovers: number
  exclude_realms: AutoPoolRealm[]
} {
  return {
    enabled: form.enabled,
    sticky_ttl_seconds: Math.trunc(Number(form.stickyTtlSeconds)),
    max_failovers: Math.trunc(Number(form.maxFailovers)),
    exclude_realms: normalizeAutoPoolRealms(form.excludeRealms),
  }
}
