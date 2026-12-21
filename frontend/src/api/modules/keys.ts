import { endpoints } from '@/api/endpoints'
import { apiGet, apiPost } from '@/api/http'

export interface RawApiKey {
  id?: unknown
  name?: unknown
  masked?: unknown
  realm?: unknown
  models?: unknown
  accounts?: unknown
  concurrency_limit?: unknown
  enabled?: unknown
  created_at?: unknown
  deleted_at?: unknown
}

export interface RawSettingsPayload {
  api_keys?: RawApiKey[]
  usd_cny?: unknown
}

export interface ListKeysResult {
  keys: RawApiKey[]
}

/** `/settings` 返回整页设置；密钥列表只是其中一个字段。 */
export async function listKeys(): Promise<ListKeysResult> {
  const payload = await apiGet<unknown>(endpoints.keys.list)
  const source = asRecord(payload)
  return {
    keys: asRows(source.api_keys),
  }
}

/** 明文只来自这个接口（需要 panel 会话），列表永远只有 masked。 */
export async function revealKey(id: string): Promise<string> {
  const payload = await apiGet<unknown>(endpoints.keys.reveal, {
    params: { id },
  })
  const raw = asRecord(payload).key
  if (typeof raw === 'string') {
    return raw
  }
  throw new Error('响应里没有 key')
}

/**
 * upsert 语义：带 `deleted_api_key_ids` 时后端只删除被点名的行，
 * 未提及的密钥原样保留，避免「删一个」把别的行一起清掉。
 */
export async function saveKeys(payload: {
  apiKeys: unknown[]
  deletedIds: string[]
}): Promise<unknown> {
  return apiPost<unknown>(endpoints.keys.save, {
    api_keys: payload.apiKeys,
    deleted_api_key_ids: payload.deletedIds,
  })
}

export function asRecord(value: unknown): Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
    ? value as Record<string, unknown>
    : {}
}

export function asRows(value: unknown): RawApiKey[] {
  return Array.isArray(value)
    ? value.filter(item => typeof item === 'object' && item !== null) as RawApiKey[]
    : []
}
