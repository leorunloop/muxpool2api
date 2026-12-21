import type { KeyRecord } from './types'

export interface CreateKeyInput {
  name: string
  key: string
  realm: string
  enabled?: boolean
  models?: string[]
  accounts?: string[]
  concurrencyLimit?: number | null
}

export interface UpdateKeyPatch {
  name: string
  realm: string
  enabled: boolean
  models?: string[]
  accounts?: string[]
  concurrencyLimit?: number | null
}

/** 新建行：不带 id，后端 `applyAPIKeyPatch` 才会铸新 id。空字段保持后端默认。 */
export function buildCreateEntry(input: CreateKeyInput): Record<string, unknown> {
  const entry: Record<string, unknown> = {
    id: '',
    name: input.name.trim(),
    key: input.key.trim(),
    realm: input.realm,
    enabled: input.enabled !== false,
    models: input.models ?? [],
    accounts: input.accounts ?? [],
  }
  if (input.concurrencyLimit !== undefined && input.concurrencyLimit !== null && input.concurrencyLimit > 0) {
    entry.concurrency_limit = input.concurrencyLimit
  }
  return entry
}

/**
 * 修改行：键集只带 id + 要改的字段，其它字段不在 body 里出现，
 * 后端按「未提及字段沿用已存值」处理，避免把密钥密文清空。
 */
export function buildUpdateEntry(record: KeyRecord, patch: UpdateKeyPatch): Record<string, unknown> {
  const entry: Record<string, unknown> = {
    id: record.id,
    name: patch.name.trim(),
    realm: patch.realm,
    enabled: patch.enabled,
  }
  if (patch.models !== undefined) {
    entry.models = patch.models
  }
  if (patch.accounts !== undefined) {
    entry.accounts = patch.accounts
  }
  if (patch.concurrencyLimit !== undefined) {
    entry.concurrency_limit = patch.concurrencyLimit !== null && patch.concurrencyLimit > 0
      ? patch.concurrencyLimit
      : 0
  }
  return entry
}

export function buildToggleEntries(records: KeyRecord[], target: KeyRecord, enabled: boolean): Record<string, unknown>[] {
  return records
    .filter(item => item.id === target.id)
    .map(item => buildUpdateEntry(item, { name: item.name, realm: item.realm, enabled }))
}

/** 只点一个 id 直接删除；带删除列表时后端不会把未提交的其它行一并删掉。 */
export async function deleteKeyById(id: string): Promise<unknown> {
  const { saveKeys } = await import('@/api/modules/keys')
  return saveKeys({
    apiKeys: [],
    deletedIds: [id],
  })
}
