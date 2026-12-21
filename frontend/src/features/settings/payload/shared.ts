import type {
  LimitKey,
  PrivateDataMode,
  PromptMode,
  ProtocolSwitches,
  RoutingSwitches,
} from '../types'
/** 表单一律用字符串存输入，空串在提交时才有语义（继承 / 关闭 / 不设置）。 */

export interface LimitFormEntry {
  global: string
  intl: string
  cn: string
}

export interface RoutingFormState {
  limits: Record<LimitKey, LimitFormEntry>
  accountMaxConcurrent: string
  accountMaxConcurrentMax: number
  restrictionHoldSeconds: string
  maxPayloadMb: string
  upstream: {
    headerTimeoutSeconds: string
    idleTimeoutSeconds: string
    deviceToken: string
    deviceTokenFile: string
  }
  usage: {
    hourKeepHours: string
    dayKeepDays: string
  }
  switches: RoutingSwitches
  quotaScanModelsText: string
}

export interface ProtocolFormState {
  switches: ProtocolSwitches
  promptMode: PromptMode
  promptFile: string
  promptText: string
  autoSwitchProduct: boolean
  autoSwitchProducts: string[]
  privateData: PrivateDataMode
}

export const PROMPT_TEXT_LIMIT = 64 * 1024
export const VERSION_PATTERN = /^[0-9A-Z][\w.-]{0,63}$/i
export const MAX_QUOTA_SCAN_MODELS = 200

const INT_PATTERN = /^-?\d+$/

export function isIntText(value: string): boolean {
  return INT_PATTERN.test(value.trim())
}

export function utf8Bytes(text: string): number {
  return new TextEncoder().encode(text).length
}

/** 按换行或逗号切分，trim、去空、去重，最多 200 项；顺序按首次出现。 */
export function parseQuotaScanModels(text: string): string[] {
  const seen = new Set<string>()
  const out: string[] = []
  for (const piece of text.split(/[\n,]/)) {
    const value = piece.trim()
    if (value === '' || seen.has(value)) {
      continue
    }
    seen.add(value)
    out.push(value)
    if (out.length >= MAX_QUOTA_SCAN_MODELS) {
      break
    }
  }
  return out
}

export function isIdentityVersionValid(value: string): boolean {
  return value === '' || VERSION_PATTERN.test(value)
}

/** 数值输入的统一格式化与校验：空串代表「未设置」，由各 section 决定语义。 */
export function num(value: number): string {
  return String(value)
}

export function numberError(text: string, min: number, max: number, integer = false): string {
  const raw = text.trim()
  if (raw === '') {
    return '请填写数值'
  }
  if (!isIntText(raw) && integer) {
    return '必须是整数'
  }
  const value = Number(raw)
  if (!Number.isFinite(value)) {
    return '必须是数字'
  }
  if (value < min || value > max) {
    return `需在 ${min}–${max} 之间`
  }
  return ''
}

/** 逐键比较两个值对象，只保留发生变化的键。 */
export function diffValues(
  current: Record<string, unknown>,
  baseline: Record<string, unknown>,
): Record<string, unknown> {
  const patch: Record<string, unknown> = {}
  for (const [key, value] of Object.entries(current)) {
    if (JSON.stringify(value) !== JSON.stringify(baseline[key])) {
      patch[key] = value
    }
  }
  return patch
}
