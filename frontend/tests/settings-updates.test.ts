import type { UpdatesConfigFormState } from '@/features/settings/payload'
import { describe, expect, it } from 'vitest'
import {
  isUpdateInstallationActive,
  normalizeUpdateBackups,
  normalizeUpdates,
  normalizeUpdatesConfig,
} from '@/features/settings/normalize'
import {
  buildUpdatesConfigPatch,
  validateUpdatesConfig,
} from '@/features/settings/payload'

function form(patch: Partial<UpdatesConfigFormState> = {}): UpdatesConfigFormState {
  return {
    updateCheckEnabled: false,
    updateCheckProxySlot: '',
    keepBackups: '1',
    ...patch,
  }
}

describe('normalizeUpdates', () => {
  it('解析安装器开关与任务状态', () => {
    const updates = normalizeUpdates({
      current_version: '1.2.3',
      latest_version: '1.3.0',
      latest_tag: 'v1.3.0',
      update_available: true,
      install_enabled: true,
      installation: {
        state: 'downloading',
        version: '1.3.0',
        message: '正在下载',
        updated_at: '2026-01-01T00:00:00Z',
      },
    })
    expect(updates.installEnabled).toBe(true)
    expect(updates.installation).toEqual({
      state: 'downloading',
      version: '1.3.0',
      message: '正在下载',
      updatedAt: '2026-01-01T00:00:00Z',
    })
  })

  it('缺少安装字段时回落到空闲状态', () => {
    const updates = normalizeUpdates({})
    expect(updates.installEnabled).toBe(false)
    expect(updates.installation.state).toBe('idle')
  })
})

describe('normalizeUpdatesConfig', () => {
  it('解析策略与只读槽位列表', () => {
    const config = normalizeUpdatesConfig({
      update_check_enabled: true,
      update_check_proxy_slot: 'slot-a',
      update_check_proxy_slots: [
        { id: 'slot-a', label: '代理 A', enabled: true },
        { id: 'slot-b', enabled: false },
        { label: '缺少 id' },
      ],
      keep_backups: 2,
      keep_backups_max: 3,
    })
    expect(config.updateCheckEnabled).toBe(true)
    expect(config.updateCheckProxySlot).toBe('slot-a')
    expect(config.keepBackups).toBe(2)
    expect(config.keepBackupsMax).toBe(3)
    expect(config.proxySlotOptions).toEqual([
      { id: 'slot-a', label: '代理 A', enabled: true },
      { id: 'slot-b', label: 'slot-b', enabled: false },
    ])
  })
})

describe('normalizeUpdateBackups', () => {
  it('保留完整性与体积字段', () => {
    const state = normalizeUpdateBackups({
      source: 'local',
      current_version: '1.3.0',
      keep_backups: 1,
      keep_backups_max: 3,
      rollback_enabled: true,
      backups: [
        {
          version: '1.2.0',
          created_at: '2026-01-01',
          files: 12,
          size_mb: 3.5,
          complete: true,
          reason: '',
        },
        { dir_version: '1.1.0', complete: false, reason: '文件缺失' },
      ],
    })
    expect(state.source).toBe('local')
    expect(state.rollbackEnabled).toBe(true)
    expect(state.currentVersion).toBe('1.3.0')
    expect(state.backups[0]).toMatchObject({
      version: '1.2.0',
      files: 12,
      sizeMb: 3.5,
      complete: true,
    })
    expect(state.backups[1]).toMatchObject({ version: '1.1.0', complete: false, reason: '文件缺失' })
  })
})

describe('isUpdateInstallationActive', () => {
  it('活跃态覆盖下载/安装/回退，终态不算进行中', () => {
    for (const state of [
      'queued',
      'downloading',
      'applying',
      'restarting',
      'rolling_back',
    ]) {
      expect(isUpdateInstallationActive(state)).toBe(true)
    }
    for (const state of [
      'idle',
      'succeeded',
      'restored',
      'rolled_back',
      'failed',
      'unavailable',
    ]) {
      expect(isUpdateInstallationActive(state)).toBe(false)
    }
  })
})

describe('validateUpdatesConfig', () => {
  it('接受 0..最大值之间的整数', () => {
    expect(validateUpdatesConfig(form({ keepBackups: '0' }), 3)).toEqual({})
    expect(validateUpdatesConfig(form({ keepBackups: '3' }), 3)).toEqual({})
  })

  it('拦截越界、小数与空值', () => {
    expect(validateUpdatesConfig(form({ keepBackups: '4' }), 3).keep_backups).toBeTruthy()
    expect(validateUpdatesConfig(form({ keepBackups: '1.5' }), 3).keep_backups).toBeTruthy()
    expect(validateUpdatesConfig(form({ keepBackups: '-1' }), 3).keep_backups).toBeTruthy()
    expect(validateUpdatesConfig(form({ keepBackups: '' }), 3).keep_backups).toBeTruthy()
  })
})

describe('buildUpdatesConfigPatch', () => {
  it('只提交发生变化的字段', () => {
    const initial = form({ updateCheckEnabled: true })
    const current = form({ updateCheckEnabled: true, keepBackups: '2' })
    expect(buildUpdatesConfigPatch(initial, current)).toEqual({ keep_backups: 2 })
  })

  it('无变化时返回空补丁，槽位按 trim 比较', () => {
    expect(buildUpdatesConfigPatch(form(), form())).toEqual({})
    expect(buildUpdatesConfigPatch(form(), form({ updateCheckProxySlot: ' slot-a ' })))
      .toEqual({ update_check_proxy_slot: 'slot-a' })
  })
})
