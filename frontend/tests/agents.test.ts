import type { MockInstance } from 'vitest'
import { QueryClient, VueQueryPlugin } from '@tanstack/vue-query'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { http } from '@/api/http'
import { normalizeAgentsOverview, pickedModelIds } from '@/features/agents/normalize'
import { useTopbarStore } from '@/stores/topbar'
import AgentsView from '@/views/agents/index.vue'

const confirmMock = vi.fn()
vi.mock('@/components/common/confirm-dialog/useConfirm', () => ({
  confirm: async (...args: unknown[]): Promise<boolean> => Boolean(await confirmMock(...args)),
}))

vi.mock('vue-router', () => ({
  useRouter: () => ({
    push: vi.fn(),
  }),
}))

vi.mock('@/api/session', async (importOriginal) => {
  const actual = await importOriginal<typeof import('@/api/session')>()
  return {
    ...actual,
    setPanelToken: (): void => {},
    clearPanelToken: (): void => {},
  }
})

let requestSpy: MockInstance<typeof http.request>

function nth<T>(list: T[], index: number): T {
  const item = list[index]
  if (item === undefined) {
    throw new Error(`missing item ${index}`)
  }
  return item
}

const clients = [
  {
    id: 'claude-code',
    label: 'Claude Code',
    desc: 'Anthropic 官方 CLI',
    protocol: 'anthropic',
    config_paths: ['~/.claude/settings.json'],
    installed: true,
    detected: true,
    configured: false,
    applied: {
      at: 1765600000,
      base_url: 'http://127.0.0.1:18080/v1',
      model: 'deepseek-v4.1-flash',
      files: ['~/.claude/settings.json'],
      external_change: true,
    },
  },
  {
    id: 'codex',
    label: 'Codex',
    protocol: 'openai',
    config_paths: ['~/.codex/config.toml'],
    installed: true,
    detected: true,
    configured: false,
  },
  {
    id: 'crush',
    label: 'Crush',
    protocol: 'openai',
    config_paths: [],
    installed: false,
  },
  {
    id: 'dsh',
    label: 'DeepSeek Harness',
    protocol: 'openai',
    config_paths: [],
  },
  {
    id: 'opencode',
    label: 'OpenCode',
    protocol: 'openai',
    config_paths: [],
  },
  {
    id: 'zcode',
    label: 'ZCode',
    protocol: 'openai',
    config_paths: [],
  },
]

function overviewPayload(): Record<string, unknown> {
  return {
    enabled: true,
    clients,
    models: [
      {
        id: 'deepseek-v4.1-flash',
        context_window: 1000000,
        max_output: 128000,
        supports_vision: true,
        reasoning_efforts: ['low', 'high', 'max'],
      },
      { id: 'deepseek-v4.1', context_window: 256000 },
      { id: 'claude-opus-4.8', context_window: 200000 },
    ],
    selected_models: [],
    models_configured: false,
    model_embedding_clients: ['crush', 'dsh', 'opencode', 'zcode'],
    keys: [
      {
        id: 'k1',
        name: '团队 Key',
        realm: 'intl',
        enabled: false,
      },
    ],
    global_key_set: false,
    auth_required: false,
    gateway: { base_url: 'http://127.0.0.1:18080/v1' },
  }
}

function mountView(payload: Record<string, unknown> = overviewPayload()) {
  requestSpy.mockImplementation(async (config) => {
    const url = String(config.url ?? '')
    if (url.endsWith('/agents/apply')) {
      return {
        data: {
          ok: true,
          label: 'Claude Code',
          applied: {
            at: 1765700000,
            base_url: 'http://127.0.0.1:18080/v1',
            model: '',
            files: ['~/.claude/settings.json'],
          },
          warnings: ['未提供模型窗口信息'],
        },
      }
    }
    if (url.endsWith('/agents/restore')) {
      return {
        data: {
          ok: true,
          label: 'Claude Code',
          restored: ['~/.claude/settings.json'],
          deleted: [],
        },
      }
    }
    if (url.endsWith('/agents/model-selection')) {
      return {
        data: {
          ok: true,
          configured: true,
          selected_models: ['deepseek-v4.1-flash'],
        },
      }
    }
    if (url.endsWith('/agents')) {
      return { data: payload }
    }
    throw new Error(`unexpected request: ${url}`)
  })

  const pinia = createPinia()
  const queryClient = new QueryClient({
    defaultOptions: {
      queries: { retry: false },
    },
  })
  const wrapper = mount(AgentsView as never, {
    global: {
      plugins: [
        pinia,
        [
          VueQueryPlugin,
          { queryClient },
        ],
      ],
    },
    attachTo: document.body,
  })
  return { wrapper, pinia }
}

beforeEach(() => {
  confirmMock.mockReset()
  requestSpy = vi.spyOn(http, 'request')
})

describe('agents normalize', () => {
  it('未保存勾选时写入全部模型，保存后取交集', () => {
    const all = normalizeAgentsOverview(overviewPayload())
    expect(pickedModelIds(all)).toEqual(['deepseek-v4.1-flash', 'deepseek-v4.1', 'claude-opus-4.8'])

    const picked = normalizeAgentsOverview({
      ...overviewPayload(),
      models_configured: true,
      selected_models: ['claude-opus-4.8', 'missing-model'],
    })
    expect(pickedModelIds(picked)).toEqual(['claude-opus-4.8'])
  })

  it('兼容 agents 别名、秒级时间戳与单条 config_path', () => {
    const overview = normalizeAgentsOverview({
      enabled: true,
      agents: [
        {
          id: 'codex',
          name: '',
          config_path: '~/.codex/config.toml',
          detected: true,
          applied: {
            at: 1765600000,
            files: ['~/.codex/config.toml'],
          },
        },
      ],
      model_embedding_clients: ['dsh'],
      gateway: { base_url: 'http://host:1/v1' },
    })
    const client = nth(overview.clients, 0)
    expect(client.label).toBe('codex')
    expect(client.configPaths).toEqual(['~/.codex/config.toml'])
    expect(client.installed).toBe(true)
    expect(client.applied?.at).toBe(1765600000000)
    expect(overview.modelEmbeddingClients).toEqual(['dsh'])
    expect(overview.gatewayBaseUrl).toBe('http://host:1/v1')
  })
})

describe('agents view', () => {
  it('渲染 KPI、客户端卡片与网关默认地址', async () => {
    const { wrapper } = mountView()
    await flushPromises()

    expect(wrapper.findAll('.ax-client')).toHaveLength(6)
    expect(wrapper.text()).toContain('2 / 6')
    expect(wrapper.text()).toContain('全部 (3)')
    expect(wrapper.text()).toContain('已配置')
    const input = wrapper.find('input.is-mono')
    expect((input.element as HTMLInputElement).value).toBe('http://127.0.0.1:18080/v1')
    expect(nth(wrapper.findAll('.ax-client'), 0).text()).toContain('检测到配置文件在应用后被外部修改')
    wrapper.unmount()
  })

  it('用户编辑过的地址不会被刷新覆盖', async () => {
    const { wrapper, pinia } = mountView()
    await flushPromises()

    const input = wrapper.find('input.is-mono')
    await input.setValue('http://192.168.1.9:9000/v1')

    const topbar = useTopbarStore(pinia)
    await topbar.refreshHandler?.()
    await flushPromises()

    expect((input.element as HTMLInputElement).value).toBe('http://192.168.1.9:9000/v1')
    wrapper.unmount()
  })

  it('一键配置提交完整参数', async () => {
    confirmMock.mockResolvedValue(true)
    const { wrapper } = mountView()
    await flushPromises()

    const firstCard = nth(wrapper.findAll('.ax-client'), 0)
    const apply = nth(firstCard.findAll('button'), 0)
    await apply.trigger('click')
    await flushPromises()

    // 外部改动会先弹二次确认
    expect(confirmMock).toHaveBeenCalledTimes(1)
    await flushPromises()

    const call = requestSpy.mock.calls.find(item => String(item[0]?.url).endsWith('/agents/apply'))
    expect(call?.[0]?.method).toBe('POST')
    expect(call?.[0]?.data).toMatchObject({
      client: 'claude-code',
      client_id: 'claude-code',
      base_url: 'http://127.0.0.1:18080/v1',
      key_id: '',
      model: '',
      models: ['deepseek-v4.1-flash', 'deepseek-v4.1', 'claude-opus-4.8'],
    })
    wrapper.unmount()
  })

  it('取消二次确认时不写配置', async () => {
    confirmMock.mockResolvedValue(false)
    const { wrapper } = mountView()
    await flushPromises()

    await nth(nth(wrapper.findAll('.ax-client'), 0).findAll('button'), 0).trigger('click')
    await flushPromises()

    expect(requestSpy.mock.calls.some(item => String(item[0]?.url).endsWith('/agents/apply'))).toBe(false)
    wrapper.unmount()
  })

  it('恢复原配置确认后提交', async () => {
    confirmMock.mockResolvedValue(true)
    const { wrapper } = mountView()
    await flushPromises()

    const card = nth(wrapper.findAll('.ax-client'), 0)
    const buttons = card.findAll('button')
    await nth(buttons, buttons.length - 1).trigger('click')
    await flushPromises()

    const call = requestSpy.mock.calls.find(item => String(item[0]?.url).endsWith('/agents/restore'))
    expect(call?.[0]?.data).toMatchObject({ client: 'claude-code', client_id: 'claude-code' })
    wrapper.unmount()
  })

  it('远端访问时只显示说明，不渲染客户端卡片', async () => {
    const { wrapper } = mountView({
      enabled: false,
      reason: 'agent config is only available from the machine running the gateway',
    })
    await flushPromises()

    expect(wrapper.findAll('.ax-client')).toHaveLength(0)
    expect(wrapper.text()).toContain('仅限本机访问')
    expect(wrapper.text()).toContain('手动配置参考')
    wrapper.unmount()
  })

  it('非法 Base URL 拦截提交', async () => {
    const { wrapper } = mountView()
    await flushPromises()

    const input = wrapper.find('input.is-mono')
    await input.setValue('ftp://invalid-host/v1')
    const codexCard = nth(wrapper.findAll('.ax-client'), 1)
    await nth(codexCard.findAll('button'), 0).trigger('click')
    await flushPromises()

    expect(requestSpy.mock.calls.some(item => String(item[0]?.url).endsWith('/agents/apply'))).toBe(false)
    wrapper.unmount()
  })

  it('空模型清单拦截 embedding 客户端但放行非 embedding 客户端', async () => {
    const payload = {
      ...overviewPayload(),
      models_configured: true,
      selected_models: [],
      clients: [
        ...clients.slice(0, 2),
        {
          id: 'dsh',
          label: 'DeepSeek Harness',
          protocol: 'openai',
          config_paths: [],
          installed: true,
          detected: true,
        },
      ],
    }
    const { wrapper } = mountView(payload)
    await flushPromises()

    // dsh 在 model_embedding_clients 中：空清单应被拦截
    const dshCard = nth(wrapper.findAll('.ax-client'), 2)
    await nth(dshCard.findAll('button'), 0).trigger('click')
    await flushPromises()
    expect(requestSpy.mock.calls.some(item => String(item[0]?.url).endsWith('/agents/apply'))).toBe(false)

    // codex 不在 model_embedding_clients 中：空清单应正常放行
    const codexCard = nth(wrapper.findAll('.ax-client'), 1)
    await nth(codexCard.findAll('button'), 0).trigger('click')
    await flushPromises()
    const call = requestSpy.mock.calls.find(item => String(item[0]?.url).endsWith('/agents/apply'))
    expect(call?.[0]?.data).toMatchObject({
      client: 'codex',
      client_id: 'codex',
      models: [],
    })
    wrapper.unmount()
  })

  it('写入模型选择弹窗保存时调用 /agents/model-selection', async () => {
    const { wrapper } = mountView()
    await flushPromises()

    const openBtn = wrapper.findAll('button').find(btn => btn.text().includes('配置写入模型'))
    expect(openBtn).toBeTruthy()
    await openBtn!.trigger('click')
    await flushPromises()

    const saveBtn = Array.from(document.body.querySelectorAll('button')).find(btn => btn.textContent?.trim() === '保存')
    expect(saveBtn).toBeTruthy()
    saveBtn!.click()
    await flushPromises()

    const call = requestSpy.mock.calls.find(item => String(item[0]?.url).endsWith('/agents/model-selection'))
    expect(call?.[0]?.method).toBe('POST')
    expect(call?.[0]?.data).toEqual({
      models: ['deepseek-v4.1-flash', 'deepseek-v4.1', 'claude-opus-4.8'],
    })
    wrapper.unmount()
  })
})
