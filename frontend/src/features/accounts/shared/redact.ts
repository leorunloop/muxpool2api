const SECRET_KEY = /(?:^|_|\b)(?:access_token|refresh_token|id_token|token|secret|password|passwd|api_?key|authorization|cookie|session|jwt|salt|private_key)(?:$|_|\b)/i
const MASK = '******'

function maskString(value: string): string {
  if (value.length <= 8)
    return MASK
  return `${value.slice(0, 3)}****${value.slice(-2)}`
}

function walk(value: unknown, key: string | null): unknown {
  if (Array.isArray(value))
    return value.map(item => walk(item, key))
  if (value !== null && typeof value === 'object') {
    const out: Record<string, unknown> = {}
    for (const [childKey, child] of Object.entries(value as Record<string, unknown>))
      out[childKey] = walk(child, childKey)
    return out
  }
  if (typeof value === 'string' && key !== null) {
    // 同时识别 refresh_token 与 refreshToken 两种命名
    const snake = key.replace(/([a-z0-9])([A-Z])/g, '$1_$2')
    if (SECRET_KEY.test(key) || SECRET_KEY.test(snake))
      return maskString(value)
  }
  return value
}

/** 用于「查看原文」与导出快照：递归按敏感字段名遮罩，不改变归一化数据。 */
export function redactJson<T>(value: T): T {
  return walk(value, null) as T
}
