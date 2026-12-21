import { QueryClient, VueQueryPlugin } from '@tanstack/vue-query'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { nextTick } from 'vue'
import { useTopbarStore } from '@/stores/topbar'
import KeysView from '@/views/keys/index.vue'
import { chooseSelectOption } from './selectHelpers'

const mocks = vi.hoisted(() => ({
  listKeys: vi.fn(),
  saveKeys: vi.fn(),
  revealKey: vi.fn(),
  confirm: vi.fn(),
}))

vi.mock('@/api/modules/keys', () => ({
  listKeys: mocks.listKeys,
  saveKeys: mocks.saveKeys,
  revealKey: mocks.revealKey,
}))

vi.mock('@/components/common/confirm-dialog/useConfirm', () => ({
  confirm: mocks.confirm,
}))

const ACTIVE = [
  {
    id: 'key_01',
    name: 'Cursor 主力开发',
    masked: 'demo****0001',
    realm: 'cn',
    models: ['claude-sonnet-4-6', 'gpt-5.2'],
    accounts: ['acc_186'],
    concurrency_limit: 6,
    enabled: true,
    created_at: '2026-11-28 14:20',
  },
  {
    id: 'key_02',
    name: 'Claude Code 终端',
    masked: 'demo****0002',
    realm: 'intl',
    models: ['claude-opus-4-6'],
    accounts: [],
    concurrency_limit: 4,
    enabled: true,
    created_at: '2026-12-01 09:45',
  },
  {
    id: 'key_03',
    name: 'CodeArts 专项通道',
    masked: 'demo****arts',
    realm: 'codearts',
    models: [],
    accounts: ['acc_ca_01'],
    concurrency_limit: null,
    enabled: true,
    created_at: '2026-12-04 18:10',
  },
  {
    id: 'key_04',
    name: '通用测试（跟随面板）',
    masked: 'demo****0004',
    realm: '',
    models: [],
    accounts: [],
    concurrency_limit: null,
    enabled: true,
    created_at: '2026-12-07 11:05',
  },
  {
    id: 'key_05',
    name: 'Trae 备用密钥',
    masked: 'demo****0005',
    realm: 'trae',
    models: [],
    accounts: [],
    concurrency_limit: 2,
    enabled: false,
    created_at: '2026-12-10 21:33',
  },
]

function createQueryClient(): QueryClient {
  return new QueryClient({
    defaultOptions: {
      queries: { retry: false },
    },
  })
}

async function mountView() {
  const pinia = createPinia()
  const wrapper = mount(KeysView, {
    global: {
      plugins: [
        pinia,
        [
          VueQueryPlugin,
          {
            queryClient: createQueryClient(),
          },
        ],
      ],
    },
    attachTo: document.body,
  })
  await flushPromises()
  await flushPromises()
  return { wrapper, pinia }
}

function setInput(selector: string, value: string): void {
  const element = document.querySelector<HTMLInputElement>(selector)
  if (element === null) {
    throw new Error(`找不到输入框：${selector}`)
  }
  element.value = value
  element.dispatchEvent(new Event('input', { bubbles: true }))
}

function clickByText(text: string): void {
  const button = Array.from(document.querySelectorAll('button')).find(item => item.textContent?.includes(text))
  if (button === undefined) {
    throw new Error(`找不到按钮：${text}`)
  }
  button.click()
}

beforeEach(() => {
  mocks.listKeys.mockReset().mockResolvedValue({ keys: ACTIVE })
  mocks.saveKeys.mockReset().mockResolvedValue({})
  mocks.revealKey.mockReset().mockResolvedValue('sk-mux-plain-secret-value')
  mocks.confirm.mockReset().mockResolvedValue(true)
})

afterEach(() => {
  document.body.innerHTML = ''
})

describe('密钥页：列表与筛选', () => {
  it('渲染密钥列表、KPI 与顶栏状态，且不再展示已归档标签', async () => {
    const { wrapper, pinia } = await mountView()

    expect(wrapper.findAll('.mp-tab')).toHaveLength(0)
    expect(wrapper.get('[data-testid="kpi-enabled"]').text()).toBe('4')
    expect(wrapper.get('[data-testid="kpi-bound"]').text()).toBe('4')
    expect(wrapper.get('[data-testid="kpi-constrained"]').text()).toBe('4')
    expect(wrapper.get('[data-testid="kpi-base-url"]').text()).toContain('/v1')

    const topbar = useTopbarStore(pinia)
    expect(topbar.statusText).toBe('4 个生效 · 1 个已停用')
    expect(topbar.statusTone).toBe('live')
    expect(topbar.extraAction?.label).toBe('接入示例')

    expect(wrapper.text()).toContain('Cursor 主力开发')
    expect(wrapper.text()).toContain('共 5 / 5 条密钥')

    wrapper.unmount()
  })

  it('搜索、状态与出口筛选可组合生效', async () => {
    const { wrapper } = await mountView()

    await wrapper.get('input[aria-label="搜索密钥"]').setValue('Cursor')
    expect(wrapper.text()).toContain('Cursor 主力开发')
    expect(wrapper.text()).not.toContain('Claude Code 终端')

    await wrapper.get('input[aria-label="搜索密钥"]').setValue('')
    await wrapper.get('[data-status="disabled"]').trigger('click')
    expect(wrapper.text()).toContain('Trae 备用密钥')
    expect(wrapper.text()).not.toContain('Cursor 主力开发')

    await wrapper.get('[data-status="all"]').trigger('click')
    await chooseSelectOption(wrapper, '作用出口筛选', 'WorkBuddy 国内')
    expect(wrapper.text()).toContain('Cursor 主力开发')
    expect(wrapper.text()).not.toContain('Trae 备用密钥')
    expect(wrapper.text()).toContain('共 1 / 5 条密钥')

    wrapper.unmount()
  })
})

describe('密钥页：新建与编辑', () => {
  it('打开新建自动预生成密钥、平铺展示访问约束并提交 saveKeys', async () => {
    const { wrapper } = await mountView()

    clickByText('+ 新建密钥')
    await flushPromises()

    expect(document.querySelector('button[aria-label="启用状态"]')).toBeNull()
    expect(document.querySelector('[data-testid="key-constraints-body"]')).not.toBeNull()
    const secretInput = document.querySelector<HTMLInputElement>('[data-testid="key-secret-input"]')
    expect(secretInput?.value).toMatch(/^sk-mux-[0-9a-f]{48}$/)

    setInput('.kx-form input[maxlength="60"]', '测试密钥')
    await flushPromises()

    clickByText('随机生成')
    await flushPromises()

    expect(secretInput?.value).toMatch(/^sk-mux-[0-9a-f]{48}$/)

    setInput('[data-testid="key-concurrency-input"]', '3')
    setInput('[data-testid="key-models-input"]', 'claude-sonnet-4-6, gpt-5.2')
    setInput('[data-testid="key-accounts-input"]', 'acc_186')
    await flushPromises()

    clickByText('创建密钥')
    await vi.waitFor(() => {
      expect(mocks.saveKeys).toHaveBeenCalledTimes(1)
    }, { timeout: 1000 })
    const payload = mocks.saveKeys.mock.calls[0]?.[0] as { apiKeys: Record<string, unknown>[], deletedIds: string[] }
    expect(payload.deletedIds).toEqual([])
    expect(payload.apiKeys[0]).toMatchObject({
      id: '',
      name: '测试密钥',
      realm: '',
      enabled: true,
      models: ['claude-sonnet-4-6', 'gpt-5.2'],
      accounts: ['acc_186'],
      concurrency_limit: 3,
    })
    expect(String(payload.apiKeys[0]?.key)).toMatch(/^sk-mux-/)

    wrapper.unmount()
  })

  it('编辑提交走 buildUpdateEntry、保留约束字段且 payload 不含 key', async () => {
    const { wrapper } = await mountView()

    const editButton = document.querySelector<HTMLButtonElement>('button[title="编辑"]')
    editButton?.click()
    await flushPromises()

    expect(document.querySelector('button[aria-label="启用状态"]')).toBeNull()
    expect(document.querySelector('[data-testid="key-constraints-body"]')).not.toBeNull()

    setInput('.kx-form input[maxlength="60"]', 'Cursor 改名')
    await flushPromises()

    clickByText('保存修改')
    await vi.waitFor(() => {
      expect(mocks.saveKeys).toHaveBeenCalledTimes(1)
    }, { timeout: 1000 })
    const payload = mocks.saveKeys.mock.calls[0]?.[0] as { apiKeys: Record<string, unknown>[] }
    expect(payload.apiKeys[0]).toEqual({
      id: 'key_01',
      name: 'Cursor 改名',
      realm: 'cn',
      enabled: true,
      models: ['claude-sonnet-4-6', 'gpt-5.2'],
      accounts: ['acc_186'],
      concurrency_limit: 6,
    })
    expect(payload.apiKeys[0]).not.toHaveProperty('key')

    wrapper.unmount()
  })
})

describe('密钥页：复制明文与删除', () => {
  it('复制明文调用 revealKey 并写入真实明文，而不是掩码', async () => {
    const writeText = vi.fn().mockResolvedValue(undefined)
    Object.defineProperty(window.navigator, 'clipboard', {
      configurable: true,
      value: { writeText },
    })
    Object.defineProperty(window, 'isSecureContext', { configurable: true, value: true })

    const { wrapper } = await mountView()

    document.querySelector<HTMLButtonElement>('button[title="复制明文"]')?.click()
    await flushPromises()

    expect(mocks.revealKey).toHaveBeenCalledWith('key_01')
    expect(writeText).toHaveBeenCalledWith('sk-mux-plain-secret-value')
    expect(writeText).not.toHaveBeenCalledWith('demo****0001')

    wrapper.unmount()
  })

  it('删除确认后只提交 deletedIds', async () => {
    const { wrapper } = await mountView()

    document.querySelector<HTMLButtonElement>('button[title="删除"]')?.click()
    await flushPromises()

    expect(mocks.confirm).toHaveBeenCalledTimes(1)
    expect(mocks.saveKeys).toHaveBeenCalledWith({
      apiKeys: [],
      deletedIds: ['key_01'],
    })

    wrapper.unmount()
  })
})

describe('密钥页：接入示例抽屉', () => {
  it('顶栏动作打开抽屉、切换协议并按 Escape 关闭', async () => {
    const { wrapper, pinia } = await mountView()

    const topbar = useTopbarStore(pinia)
    topbar.extraAction?.onClick()
    await flushPromises()

    expect(document.querySelector('[data-testid="guide-drawer"]')).not.toBeNull()
    expect(document.body.textContent).toContain('/v1/chat/completions')

    document.querySelector<HTMLButtonElement>('[data-lang="openai"]')?.click()
    await nextTick()
    expect(document.querySelector('[data-testid="guide-snippet"]')?.textContent).toContain('new OpenAI')

    document.querySelector<HTMLButtonElement>('[data-lang="anthropic"]')?.click()
    await nextTick()
    const anthropicSnippet = document.querySelector('[data-testid="guide-snippet"]')?.textContent ?? ''
    expect(anthropicSnippet).toContain('@anthropic-ai/sdk')
    expect(anthropicSnippet).not.toMatch(/baseURL:\s*"[^"]*\/v1"/)

    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))
    await flushPromises()

    expect(document.querySelector('[data-testid="guide-drawer"]')).toBeNull()

    wrapper.unmount()
    await flushPromises()
  })
})
