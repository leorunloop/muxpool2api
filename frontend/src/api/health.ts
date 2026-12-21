import type { HealthResponse } from '@/types/health'
import { endpoints } from './endpoints'
import { apiGet } from './http'

/** `/health` 只用类型守卫做最小校验：`ok` 必须是布尔，其余字段宽松透传。 */
function asHealth(value: unknown): HealthResponse | null {
  if (typeof value !== 'object' || value === null || Array.isArray(value)) {
    return null
  }
  const record = value as Record<string, unknown>
  if (typeof record.ok !== 'boolean') {
    return null
  }
  return value as HealthResponse
}

export async function fetchHealth(signal?: AbortSignal): Promise<HealthResponse> {
  const raw = await apiGet<unknown>(endpoints.health, {
    // 探活要有自己的短超时，避免断连时拖动全局 60s
    timeout: 8_000,
    ...(signal
      ? { signal }
      : {}),
  })
  const health = asHealth(raw)
  if (health === null) {
    throw new Error('后端 /health 响应格式无法识别')
  }
  return health
}
