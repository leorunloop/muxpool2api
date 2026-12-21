import type { KeyRecord } from './types'
import { asTrimmedTextList as asList, asNumberOrNull as asNumber, asTrimmedText as asText } from '@/lib/coerce'

/** `/settings` 的 api_keys 行是产品数据，坏行直接跳过而不是渲染空白卡片。 */
export function normalizeKey(input: unknown, index = 0): KeyRecord | null {
  if (typeof input !== 'object' || input === null) {
    return null
  }
  const record = input as Record<string, unknown>
  const name = asText(record.name)
  const masked = asText(record.masked)
  const id = asText(record.id) || `key-${index}`
  if (name === '' && masked === '') {
    return null
  }
  const rawConcurrency = asNumber(record.concurrency_limit)
  return {
    id,
    name: name || '未命名密钥',
    masked: masked || '—',
    realm: asText(record.realm),
    models: asList(record.models),
    accounts: asList(record.accounts),
    concurrencyLimit: rawConcurrency !== null && rawConcurrency > 0
      ? rawConcurrency
      : null,
    enabled: record.enabled !== false,
    createdAt: asText(record.created_at),
    deletedAt: asText(record.deleted_at),
  }
}

export function normalizeKeys(value: unknown): KeyRecord[] {
  if (!Array.isArray(value)) {
    return []
  }
  return value
    .map((item, index) => normalizeKey(item, index))
    .filter((item): item is KeyRecord => item !== null)
}
