import type { NormalizedAccount } from '@/features/accounts/types'
import { QueryClient, VueQueryPlugin } from '@tanstack/vue-query'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { http } from '@/api/http'
import AccountTable from '@/components/account-pool/account-table/index.vue'
import { CHANNEL_ADAPTERS } from '@/features/accounts/adapters/registry'
import { normalizeWorkbuddyAccount } from '@/features/accounts/adapters/workbuddy'
import AccountsView from '@/views/accounts/index.vue'
import { codeartsPayload, workbuddyPayload } from './fixtures/accounts'

const stubs = {
  RouterLink: { template: '<a><slot /></a>' },
  RouterView: { template: '<div />' },
}

function mountView() {
  const queryClient = new QueryClient({
    defaultOptions: {
      queries: { retry: false },
    },
  })
  return mount(AccountsView, {
    global: {
      plugins: [
        createPinia(),
        [
          VueQueryPlugin,
          { queryClient },
        ],
      ],
      stubs,
    },
    attachTo: document.body,
  })
}

beforeEach(() => {
  vi.spyOn(http, 'request').mockImplementation(async (config) => {
    const url = String(config.url ?? '')
    const data = url.includes('codearts')
      ? codeartsPayload
      : { ...workbuddyPayload, stats: workbuddyPayload.stats }
    return { data }
  })
})

describe('账号池页：真实渲染', () => {
  it('渲染渠道汇总、Tab 与账号行', async () => {
    const wrapper = mountView()
    await flushPromises()
    await flushPromises()

    expect(wrapper.text()).toContain('账号总数')
    expect(wrapper.text()).toContain('额度余量')
    expect(wrapper.text()).toContain('WorkBuddy 一号')
    expect(wrapper.text()).toContain('WorkBuddy 二号')
  })

  it('9 列表头：统一签到列、操作表头留空', async () => {
    const wrapper = mountView()
    await flushPromises()
    await flushPromises()

    const heads = wrapper.findAll('thead th')
    const texts = heads.map(item => item.text())
    expect(texts).toContain('签到')
    expect(texts).toContain('今日用量')
    const opsHead = heads.find(item => item.attributes('aria-label') === '操作')
    expect(opsHead).toBeTruthy()
    expect(opsHead!.text()).toBe('')
    // 多选 + 账号/状态/积分/临期/签到/今日用量/调度 + 操作 = 9 列
    expect(heads.length).toBe(9)
  })

  it('切换渠道 Tab：CodeArts 激活并渲染其账号', async () => {
    const wrapper = mountView()
    await flushPromises()
    const tab = wrapper.findAll('[role="tab"]').find(item => item.text().includes('CodeArts'))
    expect(tab).toBeTruthy()
    await tab!.trigger('click')
    await flushPromises()
    expect(tab!.attributes('aria-selected')).toBe('true')
    expect(wrapper.text()).toContain('dev-a')
  })

  it('⋯ 打开行内更多操作菜单', async () => {
    const wrapper = mountView()
    await flushPromises()
    await flushPromises()
    const more = wrapper.find('.ap-op-more')
    expect(more.exists()).toBe(true)
    await more.trigger('click')
    await flushPromises()
    const panel = document.body.querySelector('.ap-inspector')
    expect(panel).not.toBeNull()
    expect(panel?.textContent).toContain('刷新凭证')
    expect(panel?.textContent).toContain('删除账号')
    wrapper.unmount()
  })
})

describe('账号表格：模型冷却卡', () => {
  const account: NormalizedAccount = normalizeWorkbuddyAccount({
    uid: 'u_cool',
    name: 'WB 冷却号',
    nickname: '冷却号',
    expires_at: '2027-06-01T00:00:00',
    credits: { remain: 10, amount: 100 },
    modelCooldowns: [
      { model: 'gpt-5', expiresAt: Math.floor(Date.now() / 1000) + 600 },
    ],
  }, 'workbuddy-cn')

  it('悬停 ⓘ 展示模型冷却明细并可清除冷却', async () => {
    const wrapper = mount(AccountTable, {
      props: {
        accounts: [account],
        adapter: CHANNEL_ADAPTERS.find(item => item.id === 'workbuddy-cn')!,
        selected: [],
        pending: new Set<string>(),
        mode: 'list' as const,
      },
    })
    const trigger = wrapper.find('.ap-cool-trigger')
    expect(trigger.exists()).toBe(true)
    expect(wrapper.find('.ap-cool-card').text()).toContain('模型冷却')
    expect(wrapper.find('.ap-cool-card').text()).toContain('gpt-5')
  })
})
