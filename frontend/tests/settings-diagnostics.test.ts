import type { LogStorageFormState } from '@/features/settings/payload'
import { describe, expect, it } from 'vitest'
import {
  formatBytes,
  normalizeLogStorageSettings,
} from '@/features/settings/normalize'
import {
  buildLogStoragePatch,
  BYTES_PER_MB,
  logStorageFormFrom,
  validateLogStorageSettings,
} from '@/features/settings/payload'

function form(patch: Partial<LogStorageFormState> = {}): LogStorageFormState {
  return {
    logDbEnabled: false,
    logDbMaxRows: '',
    logDbMaxDays: '7',
    logDbMaxBytesMb: '',
    ...patch,
  }
}

describe('normalizeLogStorageSettings', () => {
  it('空串、0 与负数统一为 null（不限）', () => {
    const settings = normalizeLogStorageSettings({
      log_db_enabled: true,
      log_db_max_rows: 0,
      log_db_max_days: 7,
      log_db_max_bytes: '',
    })
    expect(settings).toEqual({
      logDbEnabled: true,
      logDbMaxRows: null,
      logDbMaxDays: 7,
      logDbMaxBytes: null,
    } satisfies typeof settings)
  })

  it('保留正整数上限', () => {
    const settings = normalizeLogStorageSettings({ log_db_max_rows: 2000, log_db_max_bytes: 1048576 })
    expect(settings.logDbMaxRows).toBe(2000)
    expect(settings.logDbMaxBytes).toBe(1048576)
  })
})

describe('formatBytes', () => {
  it('按 1024 进制并保留一位小数', () => {
    expect(formatBytes(0)).toBe('0 B')
    expect(formatBytes(-1)).toBe('0 B')
    expect(formatBytes(512)).toBe('512 B')
    expect(formatBytes(1536)).toBe('1.5 KB')
    expect(formatBytes(BYTES_PER_MB)).toBe('1.0 MB')
    expect(formatBytes(100 * BYTES_PER_MB)).toBe('100 MB')
  })
})

describe('validateLogStorageSettings', () => {
  it('留空或 0 表示不限，不报错', () => {
    expect(validateLogStorageSettings(form({ logDbMaxRows: '', logDbMaxDays: '0', logDbMaxBytesMb: '' })))
      .toEqual({})
  })

  it('拦截越界、负数、条数/天数小数，允许体积上限填正有限小数', () => {
    expect(validateLogStorageSettings(form({ logDbMaxRows: '100000001' })).log_db_max_rows).toBeTruthy()
    expect(validateLogStorageSettings(form({ logDbMaxDays: '12.5' })).log_db_max_days).toBeTruthy()
    expect(validateLogStorageSettings(form({ logDbMaxBytesMb: '102401' })).log_db_max_bytes).toBeTruthy()
    expect(validateLogStorageSettings(form({ logDbMaxBytesMb: '-1' })).log_db_max_bytes).toBeTruthy()
    expect(validateLogStorageSettings(form({ logDbMaxBytesMb: 'abc' })).log_db_max_bytes).toBeTruthy()
    expect(validateLogStorageSettings(form({ logDbMaxBytesMb: '1.5' })).log_db_max_bytes).toBeUndefined()
    expect(validateLogStorageSettings(form({ logDbMaxRows: '2000', logDbMaxDays: '36500', logDbMaxBytesMb: '102400' })))
      .toEqual({})
  })
})

describe('buildLogStoragePatch', () => {
  it('未修改 MB 输入时不回写 log_db_max_bytes', () => {
    const initial = form({ logDbMaxBytesMb: '1' })
    const current = form({ logDbMaxBytesMb: '1', logDbEnabled: true })
    expect(buildLogStoragePatch(initial, current)).toEqual({ log_db_enabled: true })
  })

  it('修改 MB 时换算成字节，留空写 null', () => {
    expect(buildLogStoragePatch(form({ logDbMaxBytesMb: '1' }), form({ logDbMaxBytesMb: '2' })))
      .toEqual({ log_db_max_bytes: 2 * BYTES_PER_MB })
    expect(buildLogStoragePatch(form({ logDbMaxRows: '2000' }), form({ logDbMaxRows: '' })))
      .toEqual({ log_db_max_rows: null })
  })

  it('表单回填不产生补丁', () => {
    const settings = {
      logDbEnabled: true,
      logDbMaxRows: 2000,
      logDbMaxDays: null,
      logDbMaxBytes: 1536 * BYTES_PER_MB,
    }
    const state = logStorageFormFrom(settings)
    expect(buildLogStoragePatch(state, state)).toEqual({})
  })
})
