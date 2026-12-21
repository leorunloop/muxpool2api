import { mount } from '@vue/test-utils'
import { describe, expect, it } from 'vitest'
import AccountTable from '@/components/account-pool/account-table/index.vue'
import codeartsRaw from '@/features/accounts/__fixtures__/codearts.json'
import quworkRaw from '@/features/accounts/__fixtures__/quwork.json'
import traeRaw from '@/features/accounts/__fixtures__/trae.json'
import cnRaw from '@/features/accounts/__fixtures__/workbuddy-cn.json'
import intlRaw from '@/features/accounts/__fixtures__/workbuddy-intl.json'
import { normalizeCodeartsAccount } from '@/features/accounts/adapters/codearts'
import { normalizeQuworkAccount } from '@/features/accounts/adapters/quwork'
import { CHANNEL_ADAPTERS, getChannelAdapter } from '@/features/accounts/adapters/registry'
import { normalizeTraeAccount } from '@/features/accounts/adapters/trae'
import { normalizeWorkbuddyAccount } from '@/features/accounts/adapters/workbuddy'
import { actionKey, isAccountBusy } from '@/features/accounts/shared/locks'
import { redactJson } from '@/features/accounts/shared/redact'

type Raw = Record<string, unknown>

function workbuddy(rows: unknown) {
  return (rows as Raw[]).map(row => normalizeWorkbuddyAccount(row, 'workbuddy-cn'))
}

describe('五渠道脱敏 fixtures', () => {
  it('脏数据归一后始终有 uid/合法额度/枚举状态', () => {
    const list = [
      ...(cnRaw as Raw[]).map(row => normalizeWorkbuddyAccount(row, 'workbuddy-cn')),
      ...(intlRaw as Raw[]).map(row => normalizeWorkbuddyAccount(row, 'workbuddy-intl')),
      ...(codeartsRaw as Raw[]).map(row => normalizeCodeartsAccount(row)),
      ...(quworkRaw as Raw[]).map(row => normalizeQuworkAccount(row)),
      ...(traeRaw as Raw[]).map(row => normalizeTraeAccount(row)),
    ]
    expect(list.length).toBeGreaterThanOrEqual(10)
    for (const account of list) {
      expect(account.uid).not.toBe('')
      expect(account.quota.remain === null || account.quota.remain >= 0).toBe(true)
      expect([
        'ready',
        'cooling',
        'exhausted',
        'expired',
        'disabled',
        'error',
        'unknown',
      ]).toContain(account.status)
      expect([
        'expired',
        'd1',
        'd3',
        'd5',
        'd7',
        'later',
        'none',
      ]).toContain(account.expiryBucket)
    }
  })

  it('过期与毫秒时间被正确落桶（而不是一律 none）', () => {
    const wb = workbuddy(cnRaw)
    expect(wb[2]!.expiryBucket).toBe('expired')

    const ca = (codeartsRaw as Raw[]).map(row => normalizeCodeartsAccount(row))
    expect(ca[1]!.expiryBucket).toBe('expired')

    // 秒/毫秒混合：1577836800 秒与 1.7e12 毫秒都应理解成同一时刻量级
    const trae = (traeRaw as Raw[]).map(row => normalizeTraeAccount(row))
    expect(trae[1]!.expiryBucket).toBe('expired')
    expect(trae[0]!.quotaExpiresAt).toBeGreaterThan(1e12)
  })

  it('五渠道的定时任务初值都来自 tasksEnabled，且能区分字符串', () => {
    const wb = workbuddy(cnRaw)
    expect(wb[0]!.extra.tasksEnabled).toBe(true)
    const off = normalizeWorkbuddyAccount({ uid: 'wb-tasks-off', tasksEnabled: 'false' }, 'workbuddy-cn')
    expect(off.extra.tasksEnabled).toBe(false)
    const ca = (codeartsRaw as Raw[]).map(row => normalizeCodeartsAccount(row))
    expect(ca[0]!.extra.tasksEnabled).toBe(true)
  })

  it('workBuddy 的定时任务 body 用 tasksEnabled，而不是 enabled', () => {
    const adapter = getChannelAdapter('workbuddy-cn')!
    const account = workbuddy(cnRaw)[0]!
    expect(adapter.editable.tasks!.buildBody(account, true)).toEqual({ uid: account.uid, tasksEnabled: true })
    expect(adapter.editable.proxy!.buildBody(account, 'sg-1')).toEqual({ uid: account.uid, proxySlot: 'sg-1' })
  })
})

describe('导出与原文脱敏', () => {
  it('token/authorization 递归遮罩，其余字段原样', () => {
    const input = {
      uid: 'keep-me',
      nested: { access_token: 'short', authorization: 'Bearer abcdefghijklmnop' },
      list: [
        {
          refresh_token: 'q'.repeat(40),
        },
      ],
    }
    const safe = redactJson(input)
    expect(safe.uid).toBe('keep-me')
    expect(safe.nested.access_token).toBe('******')
    expect(safe.nested.authorization.length).toBeLessThan(input.nested.authorization.length)
    expect(safe.nested.authorization).not.toContain('abcdefghijklmnop')
    expect(safe.list[0]!.refresh_token).toContain('****')
    expect(input.nested.access_token).toBe('short')
  })
})

describe('行级锁 key 统一', () => {
  it('actionKey 与 isAccountBusy 使用同一前缀', () => {
    const key = actionKey('trae', 'uid1', 'checkin')
    expect(key).toBe('trae:uid1:checkin')
    const pending = new Set([key])
    expect(isAccountBusy(pending, 'trae', 'uid1')).toBe(true)
    expect(isAccountBusy(pending, 'trae', 'uid')).toBe(false)
  })
})

describe('账号表格', () => {
  const account = workbuddy(cnRaw)[0]!

  function mountTable(pending = new Set<string>()) {
    return mount(AccountTable, {
      props: {
        accounts: [account],
        adapter: CHANNEL_ADAPTERS.find(item => item.id === account.channel)!,
        pending,
        selected: [],
        mode: 'list' as const,
      },
    })
  }

  it('以 uid 为行键：勾选回传的是账号 uid', async () => {
    const wrapper = mountTable()
    const boxes = wrapper.findAll('input[type="checkbox"]')
    // 0 为表头全选，1 为第一行
    await boxes[1]!.setValue(true)
    expect(wrapper.emitted('update:selected')?.at(-1)).toEqual([
      [account.uid],
    ])
  })

  it('同一账号任意动作在途时，行内按钮禁用', async () => {
    const wrapper = mountTable(new Set([
      actionKey(account.channel, account.uid, 'checkin'),
    ]))
    const rowButton = wrapper.find('tbody .ap-op')
    expect(rowButton.attributes('disabled')).toBeDefined()
  })
})
