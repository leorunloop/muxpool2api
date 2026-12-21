import { mount } from '@vue/test-utils'
import { describe, expect, it } from 'vitest'
import AccountTable from '@/components/account-pool/account-table/index.vue'
import { normalizeCodeartsAccount } from '@/features/accounts/adapters/codearts'
import { normalizeDoubaoworkAccount } from '@/features/accounts/adapters/doubaowork'
import { normalizeQuworkAccount } from '@/features/accounts/adapters/quwork'
import { CHANNEL_ADAPTERS } from '@/features/accounts/adapters/registry'
import { normalizeTraeAccount } from '@/features/accounts/adapters/trae'
import { normalizeWorkbuddyAccount } from '@/features/accounts/adapters/workbuddy'
import { accountDisplay, avatarText, isMachineId, maskPhone, shortUid } from '@/features/accounts/shared/display'

describe('账号列统一展示（方案 A：智能提权 + 零截断）', () => {
  it('workBuddy：保留脱敏手机号与可读昵称，跳过前导装饰符号取头像', () => {
    const phone = normalizeWorkbuddyAccount({
      uid: 'wb-1',
      nickname: '131****4983',
      note: '欧',
      tier: { package: '体验版' },
    }, 'workbuddy-cn')
    const phoneDisplay = accountDisplay(phone)
    expect(phoneDisplay.title).toBe('131****4983')
    expect(phoneDisplay.notePromoted).toBe(false)
    expect(phoneDisplay.avatar).toBe('83')
    expect(phoneDisplay.planText).toBe('体验版')

    const decorative = normalizeWorkbuddyAccount({
      uid: 'wb-2',
      nickname: 'o若木扶光o',
      tier: { package: '体验版' },
    }, 'workbuddy-cn')
    expect(accountDisplay(decorative).avatar).toBe('若')
    expect(avatarText(decorative)).toBe('若')
  })

  it('codeArts：32 位十六进制哈希有备注时只显示备注不显示机器码，无备注时才显示紧凑短 ID', () => {
    const withNote = normalizeCodeartsAccount({
      uid: '01a2645dfdb27c389123456789abcdef',
      nickname: '01a2645dfdb27c389123456789abcdef',
      note: '0617',
      package: '体验版',
    })
    const promoted = accountDisplay(withNote)
    expect(promoted.title).toBe('0617')
    expect(promoted.notePromoted).toBe(true)
    expect(promoted.avatar).toBe('17')
    expect(promoted.identityTag).toBe('')
    expect(promoted.subline).toBe('体验版')
    expect(promoted.title).not.toContain('…')
    expect(promoted.title).not.toContain('...')

    const noNote = normalizeCodeartsAccount({
      uid: '0bbc31958900108d1122334455667788',
      nickname: '0bbc31958900108d1122334455667788',
      package: '个人免费版',
    })
    const compact = accountDisplay(noNote)
    expect(compact.title).toBe('#667788')
    expect(compact.notePromoted).toBe(false)
    expect(compact.avatar).toBe('88')
    expect(compact.subline).toBe('个人免费版')
    expect(compact.title).not.toContain('…')
  })

  it('quWork：明文 11 位手机号自动脱敏并取末 2 位头像，套餐统一为订阅版/免费版', () => {
    const rawPhone = normalizeQuworkAccount({
      uid: 'qw-12345678',
      nickname: '13800000001',
      credits: { subscription: true, remain: 100 },
    })
    const display = accountDisplay(rawPhone)
    expect(maskPhone('13800000001')).toBe('138****0001')
    expect(display.title).toBe('138****0001')
    expect(display.avatar).toBe('01')
    expect(display.planText).toBe('订阅版')

    const free = normalizeQuworkAccount({
      uid: 'qw-a1b2c3d4',
      nickname: 'qw-a1b2c3d4',
      credits: { subscription: false, remain: 10 },
    })
    expect(accountDisplay(free).planText).toBe('免费版')
    expect(accountDisplay(free).avatar).toBe('D4')
  })

  it('豆包工作：副行按 local_app_id 展示桌面版/网页版而非硬编码渠道名', () => {
    const desktop = normalizeDoubaoworkAccount({
      uid: 'dw-abcdef12',
      name: '测试豆包',
      local_app_id: '582478',
    })
    expect(accountDisplay(desktop).title).toBe('测试豆包')
    expect(accountDisplay(desktop).avatar).toBe('测')
    expect(accountDisplay(desktop).planText).toBe('桌面版')

    const web = normalizeDoubaoworkAccount({
      uid: 'dw-99887766',
      name: 'db-654321',
      note: '主力号',
      local_app_id: '497858',
    })
    const webDisplay = accountDisplay(web)
    expect(webDisplay.title).toBe('主力号')
    expect(webDisplay.notePromoted).toBe(true)
    expect(webDisplay.planText).toBe('网页版')
    expect(webDisplay.identityTag).toBe('')
    expect(webDisplay.subline).toBe('网页版')
  })

  it('trae：plan 为空时兜底来源/待刷新，保持稳定双行', () => {
    const oauth = normalizeTraeAccount({
      uid: 'trae-112233445566',
      nickname: 'trae-112233445566',
      source: 'oauth',
      status: 'ready',
      enabled: true,
    })
    const display = accountDisplay(oauth)
    expect(display.planText).toBe('OAuth')
    expect(display.title).toBe('#445566')
    expect(display.avatar).toBe('66')
  })

  it('基础工具函数边界正确', () => {
    expect(isMachineId('01a2645dfdb27c389123456789abcdef')).toBe(true)
    expect(isMachineId('db-654321')).toBe(true)
    expect(isMachineId('131****4983')).toBe(false)
    expect(isMachineId('13800000001')).toBe(false)
    expect(isMachineId('阿宋')).toBe(false)
    expect(shortUid('01a2645dfdb27c389123456789abcdef')).toBe('#abcdef')
  })

  it('表格渲染：同名昵称自动在副行补出短 UID，且提权备注不重复渲染备注胶囊', () => {
    const a1 = normalizeWorkbuddyAccount({
      uid: 'user-aaaa1111',
      nickname: '阿宋',
      tier: { package: '体验版' },
    }, 'workbuddy-cn')
    const a2 = normalizeWorkbuddyAccount({
      uid: 'user-bbbb2222',
      nickname: '阿宋',
      tier: { package: '体验版' },
    }, 'workbuddy-cn')
    const adapter = CHANNEL_ADAPTERS.find(item => item.id === 'workbuddy-cn')!
    const wrapper = mount(AccountTable, {
      props: {
        accounts: [a1, a2],
        adapter,
        pending: new Set<string>(),
        selected: [],
        mode: 'list',
      },
    })
    const subs = wrapper.findAll('.ap-account-sub').map(node => node.text())
    expect(subs[0]).toContain('#aa1111')
    expect(subs[1]).toContain('#bb2222')

    const codeartsAdapter = CHANNEL_ADAPTERS.find(item => item.id === 'codearts')!
    const ca = normalizeCodeartsAccount({
      uid: '01a2645dfdb27c389123456789abcdef',
      nickname: '01a2645dfdb27c389123456789abcdef',
      note: '0617',
      package: '体验版',
    })
    const caWrapper = mount(AccountTable, {
      props: {
        accounts: [ca],
        adapter: codeartsAdapter,
        pending: new Set<string>(),
        selected: [],
        mode: 'list',
      },
    })
    expect(caWrapper.find('.ap-name').text()).toBe('0617')
    expect(caWrapper.find('.ap-note-tag').exists()).toBe(false)
    expect(caWrapper.find('.ap-account-sub').text()).toBe('体验版')
    expect(caWrapper.find('.ap-account-id').exists()).toBe(false)
  })
})
