/**
 * 后端 JSON 的容错解包统一入口。
 *
 * 各 feature 的 normalize 曾经各自复制一套 asRecord / asString / asNumber，
 * 语义细节并不一致（是否 trim、空串算不算未设置、布尔只认 true 还是允许回退）。
 * 这里集中保留这几类明确语义的变体，调用方按后端字段的真实语义挑选，
 * 不再就地重写；新增字段一律先在这里找对应形态。
 */

/** 只有真正的 JSON 对象才是记录：数组、null、标量统一视为空对象。 */
export function asRecord(value: unknown): Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
    ? value as Record<string, unknown>
    : {}
}

/** 列表字段缺失或类型不对时返回空数组。 */
export function asRows(value: unknown): unknown[] {
  return Array.isArray(value)
    ? value
    : []
}

/** 字符串字段去首尾空白；非字符串或空串回退。 */
export function asTrimmedText(value: unknown, fallback = ''): string {
  if (typeof value !== 'string') {
    return fallback
  }
  const text = value.trim()
  return text !== ''
    ? text
    : fallback
}

/** 用于展示型字符串（标签、备注等）：保留原始空白，只剔除空串。 */
export function asLooseText(value: unknown, fallback = ''): string {
  return typeof value === 'string' && value !== ''
    ? value
    : fallback
}

/** 兼容「数字或字符串」的标识类字段（如引流 id 有时是数字）。 */
export function asTextOrNumber(value: unknown, fallback = ''): string {
  if (typeof value === 'string') {
    return value
  }
  if (typeof value === 'number' && Number.isFinite(value)) {
    return String(value)
  }
  return fallback
}

/** 只认 `true`：用于权限/开关类字段，'1' 或 1 都不算开启。 */
export function asStrictBool(value: unknown): boolean {
  return value === true
}

/** 布尔字段缺失时回退到调用方给定的默认值。 */
export function asBoolOr(value: unknown, fallback = false): boolean {
  return typeof value === 'boolean'
    ? value
    : fallback
}

/** 数字或纯数字字符串 → number；空串、坏值回退。 */
export function asNumberFromInput(value: unknown, fallback = 0): number {
  if (typeof value === 'number' && Number.isFinite(value)) {
    return value
  }
  if (typeof value === 'string' && value.trim() !== '') {
    const parsed = Number(value)
    if (Number.isFinite(parsed)) {
      return parsed
    }
  }
  return fallback
}

/** 宽松数值：等价于 `Number(value)` 的有限值结果，其余为 0（计数类字段）。 */
export function asCoercedNumber(value: unknown): number {
  const parsed = Number(value)
  return Number.isFinite(parsed)
    ? parsed
    : 0
}

/** 可空字符串：trim 后为空返回 null；数字按字符串处理（上游 id 常为数字）。 */
export function asStringOrNull(value: unknown): string | null {
  if (typeof value === 'string') {
    const trimmed = value.trim()
    return trimmed !== ''
      ? trimmed
      : null
  }
  if (typeof value === 'number' && Number.isFinite(value)) {
    return String(value)
  }
  return null
}

/**
 * 可空数值：null / undefined / 空白串表示「未设置」，返回 null 而不是 0，
 * 避免把「未配置上限」或纯空格误判成 0。坏值同样返回 null。
 */
export function asNumberOrNull(value: unknown): number | null {
  if (value === null || value === undefined) {
    return null
  }
  if (typeof value === 'string') {
    const trimmed = value.trim()
    if (trimmed === '') {
      return null
    }
    const parsed = Number(trimmed)
    return Number.isFinite(parsed)
      ? parsed
      : null
  }
  const parsed = Number(value)
  return Number.isFinite(parsed)
    ? parsed
    : null
}

/** 宽松可空数值：与 asCoercedNumber 同源，但坏值归 null（统计类可选字段）。 */
export function asCoercedNumberOrNull(value: unknown): number | null {
  if (value === null || value === undefined) {
    return null
  }
  if (typeof value === 'string' && value.trim() === '') {
    return null
  }
  const parsed = Number(value)
  return Number.isFinite(parsed)
    ? parsed
    : null
}

/** 字符串列表：逐个 trim、丢空串，非数组直接空。 */
export function asTrimmedTextList(value: unknown): string[] {
  return Array.isArray(value)
    ? value
        .filter(item => typeof item === 'string' && item.trim() !== '')
        .map(item => String(item).trim())
    : []
}

/** 字符串列表：保留原始内容，只过滤非字符串与空串。 */
export function asRawTextList(value: unknown): string[] {
  return Array.isArray(value)
    ? value.filter((item): item is string => typeof item === 'string' && item !== '')
    : []
}
