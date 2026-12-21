import type { KeyRecord } from '@/features/keys/types'
import { describe, expect, it } from 'vitest'
import { normalizeKeys } from '@/features/keys/normalize'
import { buildCreateEntry, buildToggleEntries, buildUpdateEntry } from '@/features/keys/payload'
import { keySchema, maskSecret } from '@/features/keys/schema'

const base: KeyRecord = {
  id: 'k1',
  name: '生产',
  masked: 'sk-l****2f',
  realm: 'cn',
  models: ['m1'],
  accounts: [],
  concurrencyLimit: 4,
  enabled: true,
  createdAt: '2026/12/12 10:00',
  deletedAt: '',
}

describe('keys', () => {
  it('zod schema 覆盖空名称、短密钥与渠道枚举', () => {
    expect(keySchema.safeParse({
      name: '',
      key: 'sk-1234',
      realm: '',
      enabled: true,
    }).success).toBe(false)
    expect(keySchema.safeParse({
      name: 'a',
      key: 'sk',
      realm: '',
      enabled: true,
    }).success).toBe(false)
    expect(keySchema.safeParse({
      name: 'a',
      key: 'sk-1234',
      realm: 'nope',
      enabled: true,
    }).success).toBe(false)
    expect(keySchema.safeParse({
      name: 'a',
      key: 'sk-1234',
      realm: 'quwork',
      enabled: true,
    }).success).toBe(true)
  })

  it('新建去掉 id，修改不携带 key', () => {
    const created = buildCreateEntry({ name: ' 测试 ', key: ' sk-12345678 ', realm: 'intl' })
    expect(created).toMatchObject({
      id: '',
      name: '测试',
      key: 'sk-12345678',
      realm: 'intl',
    })
    const update = buildUpdateEntry({ ...base, id: 'k1' }, { name: '改', realm: '', enabled: false })
    expect(update).toEqual({
      id: 'k1',
      name: '改',
      realm: '',
      enabled: false,
    })
    expect(buildToggleEntries([
      { ...base },
    ], { ...base }, false)[0]).toMatchObject({ id: 'k1', enabled: false })
  })

  it('坏行跳过、字段归一，掩码工具不暴露完整值', () => {
    expect(normalizeKeys([
      null,
      {},
      { ...base },
    ])).toHaveLength(1)
    expect(normalizeKeys('oops')).toEqual([])
    expect(maskSecret('sk-abcdefgh')).toBe('sk-a******efgh')
  })
})
