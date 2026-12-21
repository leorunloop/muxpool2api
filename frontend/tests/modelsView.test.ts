import type { VueWrapper } from '@vue/test-utils'
import type { ChatStreamRequest } from '@/features/models/api'
import type { ChatModel } from '@/features/models/types'
import { QueryClient, VueQueryPlugin } from '@tanstack/vue-query'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { afterEach, describe, expect, it, vi } from 'vitest'
import ChatDrawer from '@/components/models/chat-drawer/index.vue'
import { useTopbarStore } from '@/stores/topbar'
import ModelsView from '@/views/models/index.vue'
import { chooseSelectOption } from './selectHelpers'

const abortSignals: AbortSignal[] = []
const streamRequests: ChatStreamRequest[] = []
const catalogRequests: string[] = []
const mountedViews: VueWrapper[] = []
const clipboardDescriptor = Object.getOwnPropertyDescriptor(navigator, 'clipboard')

vi.mock('@/api/modules/models', () => {
  const baseModels = [
    {
      id: 'mock-model',
      name: 'Mock',
      vendor: 'test',
      credits: 'x0.00',
      context_length: 131072,
      max_output_tokens: 8192,
      temperature: 0.7,
      supports_reasoning: true,
      reasoning_efforts: ['low', 'high'],
      capabilities: { vision: true, functionCall: true },
    },
    {
      id: 'mock-model-2',
      name: 'Mock 2',
      vendor: 'test',
      credits: 'x0.50',
      context_length: 65536,
      max_output_tokens: 4096,
      temperature: 0.2,
      supports_reasoning: false,
      reasoning_efforts: [],
      capabilities: { vision: false, functionCall: false },
    },
  ]
  const now = Math.floor(Date.now() / 1000)
  const runtime = (channelEnabled: boolean, totalAccounts: number, healthyAccounts: number) => ({
    channel_enabled: channelEnabled,
    total_accounts: totalAccounts,
    healthy_accounts: healthyAccounts,
  })
  return {
    fetchModels: async (realm?: string) => {
      catalogRequests.push(realm ?? '')
      if (realm === 'auto') {
        return {
          data: [
            {
              ...baseModels[0],
              channels: ['intl', 'cn', 'codearts', 'trae'],
              disabled_accounts: 0,
            },
            {
              ...baseModels[1],
              channels: ['intl', 'quwork'],
              disabled_accounts: 0,
            },
          ],
          realm: 'auto',
          runtime: runtime(true, 12, 8),
          catalog: { source: 'auto' },
        }
      }
      if (realm === 'doubaowork') {
        return {
          data: baseModels,
          realm,
          runtime: runtime(true, 3, 0),
          catalog: { source: 'builtin', fetched_at: now },
        }
      }
      if (realm === 'quwork') {
        return {
          data: baseModels,
          realm,
          runtime: runtime(false, 4, 0),
          catalog: { source: 'remote', fetched_at: now },
        }
      }
      if (realm === 'trae') {
        return {
          data: baseModels.map(model => ({
            id: model.id,
            name: model.name,
            vendor: model.vendor,
          })),
          realm,
          runtime: runtime(true, 2, 2),
          catalog: { source: 'remote', fetched_at: now },
        }
      }
      if (realm === 'codearts') {
        return {
          data: baseModels,
          realm,
          runtime: runtime(true, 2, 2),
          catalog: { source: 'remote', fetched_at: now },
        }
      }
      return {
        data: [
          {
            ...baseModels[0],
            disabled_accounts: 1,
          },
          {
            ...baseModels[1],
            disabled_accounts: 2,
          },
        ],
        realm: realm ?? 'intl',
        runtime: runtime(true, 3, 2),
        catalog: {
          source: 'remote',
          fetched_at: now,
        },
      }
    },
    refreshModelCatalog: async () => ({
      ok: true,
      msg: '模型目录已同步',
    }),
  }
})

vi.mock('@/features/models/api', () => ({
  async* streamChat(request: ChatStreamRequest, signal?: AbortSignal) {
    if (signal === undefined) {
      throw new Error('缺少 signal')
    }
    streamRequests.push(request)
    abortSignals.push(signal)
    yield {
      data: JSON.stringify({
        choices: [
          {
            delta: { content: '你好世界' },
          },
        ],
      }),
    }
    await new Promise<void>((resolve) => {
      signal.addEventListener('abort', () => resolve(), { once: true })
    })
  },
}))

function createQueryClient(): QueryClient {
  return new QueryClient({
    defaultOptions: {
      queries: { retry: false },
    },
  })
}

function mountModelsView() {
  const pinia = createPinia()
  const wrapper = mount(ModelsView, {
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
  mountedViews.push(wrapper)
  return { wrapper, pinia }
}

function makeChatModel(id: string): ChatModel {
  return {
    id,
    name: id,
    description: '',
    ownedBy: 'test',
    vendor: 'test',
    credits: 'x0.00',
    contextLength: 131_072,
    maxOutputTokens: 8192,
    capabilities: [],
    supportsVision: false,
    supportsToolCalls: false,
    supportsReasoning: false,
    reasoningEfforts: [],
    temperature: 0.7,
    channels: [],
    disabledAccounts: 0,
  }
}

function buttons(): HTMLButtonElement[] {
  return [
    ...document.querySelectorAll<HTMLButtonElement>('button'),
  ]
}

function chatButtons(): HTMLButtonElement[] {
  return buttons().filter(item => item.textContent?.includes('测对话'))
}

async function openChatFor(index = 0): Promise<void> {
  const button = chatButtons()[index]
  expect(button).toBeDefined()
  button!.click()
  await flushPromises()
}

async function sendMessage(text: string): Promise<void> {
  const textarea = document.querySelector('textarea')
  expect(textarea).not.toBeNull()
  textarea!.value = text
  textarea!.dispatchEvent(new Event('input'))
  await flushPromises()
  const sendButton = buttons().find(item => item.textContent?.includes('发送'))
  expect(sendButton).toBeDefined()
  sendButton!.click()
  await flushPromises()
  await flushPromises()
}

afterEach(() => {
  vi.useRealTimers()
  while (mountedViews.length > 0) {
    mountedViews.pop()!.unmount()
  }
  abortSignals.length = 0
  streamRequests.length = 0
  catalogRequests.length = 0
  if (clipboardDescriptor === undefined) {
    Reflect.deleteProperty(navigator, 'clipboard')
  }
  else {
    Object.defineProperty(navigator, 'clipboard', clipboardDescriptor)
  }
  document.body.innerHTML = ''
})

describe('模型页目录', () => {
  it('默认表格展示目录并把来源注册到顶栏', async () => {
    const { pinia } = mountModelsView()
    await flushPromises()
    await flushPromises()

    expect(document.body.textContent).toContain('mock-model')
    expect(document.body.textContent).toContain('免费 x0')
    expect(document.body.textContent).toContain('131K')
    expect(document.body.textContent).toContain('倍率')

    const topbar = useTopbarStore(pinia)
    expect(topbar.statusText).toContain('上游实时目录')
    expect(topbar.statusTone).toBe('live')
    expect(topbar.refreshLabel).toBe('刷新目录')
  })

  it('复制成功后短暂显示已复制状态，超时自动复位且切换渠道立即清除', async () => {
    const writeText = vi.fn(async () => {})
    Object.defineProperty(navigator, 'clipboard', {
      configurable: true,
      value: { writeText },
    })
    mountModelsView()
    await flushPromises()
    await flushPromises()

    vi.useFakeTimers()
    const copyButton = document.querySelector<HTMLButtonElement>('.mx-table-root .mx-copy')!
    expect(copyButton).toBeTruthy()
    expect(copyButton.classList.contains('is-copied')).toBe(false)
    copyButton.click()
    await flushPromises()
    expect(writeText).toHaveBeenCalledWith('mock-model')
    expect(copyButton.classList.contains('is-copied')).toBe(true)
    expect(copyButton.title).toBe('已复制')
    expect(copyButton.getAttribute('aria-label')).toBe('已复制模型 ID')

    await vi.advanceTimersByTimeAsync(1_800)
    expect(copyButton.classList.contains('is-copied')).toBe(false)
    expect(copyButton.title).toBe('复制模型 ID')

    copyButton.click()
    await flushPromises()
    expect(copyButton.classList.contains('is-copied')).toBe(true)
    vi.useRealTimers()

    await switchRealm('CodeArts')
    expect(document.querySelector('.mx-table-root .mx-copy')?.classList.contains('is-copied')).toBe(false)
  })
})

describe('模型页对话：停止生成', () => {
  it('点击停止生成立即中断 SSE 并保留已输出内容', async () => {
    mountModelsView()
    await flushPromises()
    await flushPromises()

    const chatButton = chatButtons()[0]
    expect(chatButton).toBeDefined()
    chatButton!.click()
    await flushPromises()
    expect(document.body.textContent).toContain('渠道：WorkBuddy 国内')

    // Dialog 走 reka-ui Portal 渲染到 body，需从 document 取节点
    const textarea = document.querySelector('textarea')
    expect(textarea).not.toBeNull()
    textarea!.value = '请回答'
    textarea!.dispatchEvent(new Event('input'))
    await flushPromises()
    const sendButton = buttons().find(item => item.textContent?.includes('发送'))
    expect(sendButton).toBeDefined()
    sendButton!.click()
    await flushPromises()
    await flushPromises()

    expect(abortSignals).toHaveLength(1)
    expect(document.body.textContent).toContain('你好世界')

    const stopButton = buttons().find(item => item.textContent?.includes('停止生成'))
    expect(stopButton).toBeDefined()
    expect(abortSignals[0]!.aborted).toBe(false)
    stopButton!.click()
    await flushPromises()
    await flushPromises()

    expect(abortSignals[0]!.aborted).toBe(true)
    // 内容仍在，按钮回到发送态
    expect(document.body.textContent).toContain('你好世界')
    expect(buttons().some(item => item.textContent?.includes('停止生成'))).toBe(false)
  })
})

async function switchRealm(label: string): Promise<void> {
  const tab = buttons().find(item => item.getAttribute('role') === 'tab' && item.textContent?.trim() === label)
  expect(tab).toBeDefined()
  tab!.click()
  await flushPromises()
  await flushPromises()
}

function closeChat(): void {
  document.querySelector<HTMLButtonElement>('button[aria-label="关闭对话测试"]')!.click()
}

describe('模型页对话：非默认渠道与上下文重置', () => {
  it('在 CodeArts 与 Trae 发消息时透传当前 realm，切换渠道后不残留历史', async () => {
    mountModelsView()
    await flushPromises()
    await flushPromises()

    await switchRealm('CodeArts')
    await openChatFor(0)
    expect(document.querySelector('[data-testid="chat-realm"]')?.textContent).toContain('渠道：CodeArts')
    await sendMessage('来自 CodeArts 的问题')

    expect(streamRequests).toHaveLength(1)
    expect(streamRequests[0]).toMatchObject({
      model: 'mock-model',
      realm: 'codearts',
    })
    expect(document.body.textContent).toContain('来自 CodeArts 的问题')
    expect(document.body.textContent).toContain('你好世界')

    closeChat()
    await flushPromises()
    await switchRealm('Trae')
    await openChatFor(0)
    expect(document.querySelector('[data-testid="chat-realm"]')?.textContent?.trim()).toBe('渠道：Trae')
    expect(document.body.textContent).not.toContain('来自 CodeArts 的问题')
    expect(document.body.textContent).not.toContain('你好世界')

    await sendMessage('来自 Trae 的问题')
    expect(streamRequests).toHaveLength(2)
    expect(streamRequests[1]).toMatchObject({
      model: 'mock-model',
      realm: 'trae',
    })
    expect(streamRequests[1]!.messages.map(message => message.content)).toEqual(['来自 Trae 的问题'])
  })

  it('关闭后切换模型，再发送时只携带新会话消息且仍透传当前 realm', async () => {
    mountModelsView()
    await flushPromises()
    await flushPromises()

    await openChatFor(0)
    await sendMessage('第一个模型的问题')
    expect(streamRequests[0]).toMatchObject({
      model: 'mock-model',
      realm: 'cn',
    })
    closeChat()
    await flushPromises()

    await openChatFor(1)
    expect(document.body.textContent).toContain('mock-model-2')
    expect(document.body.textContent).not.toContain('第一个模型的问题')
    expect(document.body.textContent).not.toContain('你好世界')
    await sendMessage('第二个模型的问题')
    expect(streamRequests.at(-1)).toMatchObject({
      model: 'mock-model-2',
      realm: 'cn',
    })
    expect(streamRequests.at(-1)!.messages.map(message => message.content)).toEqual(['第二个模型的问题'])
  })
})

describe('对话抽屉：渠道标签与上下文隔离', () => {
  it('展示当前渠道；模型或渠道变化时清空消息和输入并只发送新会话', async () => {
    const wrapper = mount(ChatDrawer, {
      props: {
        open: true,
        model: makeChatModel('alpha'),
        realm: 'codearts',
        realmLabel: 'CodeArts',
      },
      attachTo: document.body,
    })
    mountedViews.push(wrapper)
    await flushPromises()
    expect(document.querySelector('[data-testid="chat-realm"]')?.textContent?.trim()).toBe('渠道：CodeArts')

    await sendMessage('原来的问题')
    expect(streamRequests[0]).toMatchObject({
      model: 'alpha',
      realm: 'codearts',
    })
    expect(document.body.textContent).toContain('原来的问题')
    expect(document.body.textContent).toContain('你好世界')

    await wrapper.setProps({
      model: makeChatModel('beta'),
    })
    await flushPromises()
    expect(document.querySelector('[data-testid="chat-realm"]')?.textContent?.trim()).toBe('渠道：CodeArts')
    expect(document.body.textContent).not.toContain('原来的问题')
    expect(document.body.textContent).not.toContain('你好世界')
    expect(document.querySelector('textarea')!.value).toBe('')

    await sendMessage('换模型后的问题')
    expect(streamRequests.at(-1)).toMatchObject({
      model: 'beta',
      realm: 'codearts',
    })
    expect(streamRequests.at(-1)!.messages.map(message => message.content)).toEqual(['换模型后的问题'])

    await wrapper.setProps({ realm: 'trae', realmLabel: 'Trae' })
    await flushPromises()
    expect(document.querySelector('[data-testid="chat-realm"]')?.textContent?.trim()).toBe('渠道：Trae')
    expect(document.body.textContent).not.toContain('换模型后的问题')
    expect(document.body.textContent).not.toContain('你好世界')
    expect(document.querySelector('textarea')!.value).toBe('')

    await sendMessage('换渠道后的问题')
    expect(streamRequests.at(-1)).toMatchObject({
      model: 'beta',
      realm: 'trae',
    })
    expect(streamRequests.at(-1)!.messages.map(message => message.content)).toEqual(['换渠道后的问题'])
  })
})

describe('模型页 P1：全局自动聚合与运行态', () => {
  it('全局自动 Tab 展示渠道徽章、聚合来源并按渠道搜索', async () => {
    const { pinia } = mountModelsView()
    await flushPromises()
    await flushPromises()

    expect(document.querySelector('[data-testid="model-runtime"]')?.textContent).toContain('可用账号 2 / 3')
    await switchRealm('全局自动')
    expect(catalogRequests).toContain('auto')
    expect(useTopbarStore(pinia).statusText).toContain('自动池聚合目录')
    const runtimeBadge = document.querySelector('[data-testid="model-runtime"]')!
    expect(runtimeBadge.textContent?.trim()).toBe('可用账号 8 / 12')
    expect(runtimeBadge.className).toContain('is-ok')

    const tableBadges = [
      ...document.querySelectorAll('.mx-table-root .mx-channel-badge'),
    ]
      .map(item => item.textContent?.trim())
    expect(tableBadges).toEqual(expect.arrayContaining([
      'WB 国际',
      'WB 国内',
      'CodeArts',
      'Trae',
      'QuWork',
    ]))
    expect(document.querySelector('[data-testid="catalog-mode-note"]')?.textContent?.trim()).toBe('由各已启用渠道目录聚合')
    expect(buttons().some(item => item.textContent?.includes('强制同步上游'))).toBe(false)

    const search = document.querySelector<HTMLInputElement>('input[aria-label="搜索模型"]')!
    search.value = 'QuWork'
    search.dispatchEvent(new Event('input'))
    await flushPromises()
    const rows = document.querySelectorAll('.mx-table-root tbody tr')
    expect(rows).toHaveLength(1)
    expect(rows[0]!.textContent).toContain('mock-model-2')

    search.value = ''
    search.dispatchEvent(new Event('input'))
    await flushPromises()
    const cardButton = buttons().find(item => item.title === '卡片视图')!
    cardButton.click()
    await flushPromises()
    const cardBadges = [
      ...document.querySelectorAll('.mx-card .mx-channel-badge'),
    ]
      .map(item => item.textContent?.trim())
    expect(cardBadges).toEqual(expect.arrayContaining(['WB 国内', 'CodeArts', 'Trae']))
  })

  it('自动模型测对话透传 realm=auto，并在抽屉提示自动路由候选', async () => {
    mountModelsView()
    await flushPromises()
    await flushPromises()
    await switchRealm('全局自动')
    await openChatFor(0)

    expect(document.querySelector('[data-testid="chat-realm"]')?.textContent?.trim()).toBe('渠道：全局自动')
    expect(document.querySelector('[data-testid="chat-auto-route"]')?.textContent?.trim())
      .toBe('自动路由（候选：WB 国际、WB 国内、CodeArts、Trae）')
    await sendMessage('自动路由问题')
    expect(streamRequests.at(-1)).toMatchObject({
      model: 'mock-model',
      realm: 'auto',
    })
  })

  it('运行态按正常/告警/未启用显示，doubaowork 隐藏强制同步并提示内置目录', async () => {
    const { pinia } = mountModelsView()
    await flushPromises()
    await flushPromises()
    expect(buttons().some(item => item.textContent?.includes('强制同步上游'))).toBe(true)

    await switchRealm('豆包工作')
    const warning = document.querySelector('[data-testid="model-runtime"]')!
    expect(warning.textContent?.trim()).toBe('暂无可用账号（0 / 3）')
    expect(warning.className).toContain('is-warn')
    expect(document.querySelector('[data-testid="catalog-mode-note"]')?.textContent?.trim()).toBe('内置目录')
    expect(useTopbarStore(pinia).statusText).toBe('内置静态目录')
    expect(buttons().some(item => item.textContent?.includes('强制同步上游'))).toBe(false)

    await switchRealm('QuWork')
    const disabled = document.querySelector('[data-testid="model-runtime"]')!
    expect(disabled.textContent?.trim()).toBe('渠道未启用')
    expect(disabled.className).toContain('is-off')
    expect(buttons().some(item => item.textContent?.includes('强制同步上游'))).toBe(true)
  })

  it('健康账号禁用模型提示在表格与卡片中展示，全部禁用时标告警色', async () => {
    mountModelsView()
    await flushPromises()
    await flushPromises()

    const hints = [
      ...document.querySelectorAll('.mx-disabled-accounts'),
    ]
      .map(item => item.textContent?.trim())
    expect(hints).toContain('已禁用 1 账号')
    expect(hints).toContain('已禁用 2 账号')
    const warnings = [
      ...document.querySelectorAll('.mx-disabled-accounts.is-warning'),
    ]
    expect(warnings).toHaveLength(1)
    expect(warnings[0]!.textContent).toContain('已禁用 2 账号')

    buttons().find(item => item.title === '卡片视图')!.click()
    await flushPromises()
    const cardHints = [
      ...document.querySelectorAll('.mx-card .mx-disabled-accounts'),
    ]
      .map(item => item.textContent?.trim())
    expect(cardHints).toContain('已禁用 1 账号')
    expect(cardHints).toContain('已禁用 2 账号')
    expect(document.querySelectorAll('.mx-card .mx-disabled-accounts.is-warning')).toHaveLength(1)
  })
})

describe('模型页 P2：元数据自适应与表格/卡片等价', () => {
  it('统一品牌化渠道 Tab，并将查询标识降噪为 hover title', async () => {
    mountModelsView()
    await flushPromises()
    await flushPromises()

    const tabs = [
      ...document.querySelectorAll<HTMLButtonElement>('[role="tab"]'),
    ]
    expect(tabs.map(tab => tab.textContent?.trim())).toEqual([
      '全局自动',
      'WorkBuddy 国内',
      'WorkBuddy 国际',
      'CodeArts',
      'QuWork',
      '豆包工作',
      'Trae',
    ])
    expect(tabs.find(tab => tab.textContent?.trim() === 'WorkBuddy 国内')?.title)
      .toBe('查询标识：workbuddy-cn')
    expect(document.querySelector('.mx-channel-meta')?.textContent).not.toContain('查询标识')
    expect(document.querySelector('.mx-channel-meta')?.textContent).not.toContain('workbuddy-cn')
  })

  it('基础字段目录隐藏倍率/思考档位/采样列与免费筛选，并回落相关排序与 KPI 文案', async () => {
    const { wrapper } = mountModelsView()
    await flushPromises()
    await flushPromises()
    expect(buttons().some(item => item.textContent?.trim() === '免费 x0')).toBe(true)
    expect(document.querySelector('.mx-table-root thead')?.textContent).toContain('倍率')

    await chooseSelectOption(wrapper, '排序模型', '倍率从高到低')
    expect(document.querySelector('[role="combobox"][aria-label="排序模型"]')?.textContent)
      .toContain('倍率从高到低')

    await switchRealm('Trae')
    const headers = [
      ...document.querySelectorAll('.mx-table-root thead th'),
    ]
      .map(item => item.textContent?.trim())
    expect(headers).not.toContain('倍率')
    expect(headers).not.toContain('思考档位')
    expect(headers).not.toContain('默认采样')
    expect(headers).toEqual(expect.arrayContaining(['模型', '能力', '上下文 / 输出']))
    expect(document.querySelectorAll('.mx-table-root thead th')).toHaveLength(4)
    expect(document.querySelectorAll('.mx-table-root col')).toHaveLength(4)
    expect(buttons().some(item => item.textContent?.trim() === '免费 x0')).toBe(false)
    expect(document.querySelector('[role="combobox"][aria-label="排序模型"]')).toBeNull()
    expect(document.querySelectorAll('.mx-table-root tbody tr')).toHaveLength(2)

    const bodyText = document.body.textContent
    expect(bodyText).toContain('覆盖 1 个厂商')
    expect(bodyText).toContain('0% 模型支持深度推理')
    expect(bodyText).toContain('上游未提供上下文元数据')
    expect(bodyText).toContain('上游未提供能力元数据')
    expect(bodyText).not.toContain('免费 x0 0 · 计费 2')

    buttons().find(item => item.title === '卡片视图')!.click()
    await flushPromises()
    expect(document.querySelectorAll('.mx-card .mx-credit')).toHaveLength(0)
    expect(document.querySelector('.mx-card .mx-card-specs')?.classList.contains('is-two-col')).toBe(true)
    expect(document.querySelector('.mx-card .mx-card-specs')?.textContent).not.toContain('默认采样')
  })

  it('卡片视图保留表头排序状态，可用统一排序下拉按上下文/倍率排序并展示思考档位', async () => {
    const { wrapper } = mountModelsView()
    await flushPromises()
    await flushPromises()

    const contextHeaderButton = [
      ...document.querySelectorAll<HTMLButtonElement>('.mx-table-root thead th button'),
    ]
      .find(button => button.textContent?.includes('上下文 / 输出'))!
    contextHeaderButton.click()
    await flushPromises()
    expect(document.querySelector('[role="combobox"][aria-label="排序模型"]')?.textContent)
      .toContain('上下文从大到小')

    buttons().find(item => item.title === '卡片视图')!.click()
    await flushPromises()
    const cardIds = (): string[] => [
      ...document.querySelectorAll('.mx-card .mx-model-id'),
    ]
      .map(item => item.textContent?.trim() ?? '')
    expect(cardIds()).toEqual(['mock-model', 'mock-model-2'])

    await chooseSelectOption(wrapper, '排序模型', '上下文从小到大')
    expect(cardIds()).toEqual(['mock-model-2', 'mock-model'])
    await chooseSelectOption(wrapper, '排序模型', '上下文从大到小')
    expect(cardIds()).toEqual(['mock-model', 'mock-model-2'])
    await chooseSelectOption(wrapper, '排序模型', '倍率从低到高')
    expect(cardIds()).toEqual(['mock-model', 'mock-model-2'])
    await chooseSelectOption(wrapper, '排序模型', '倍率从高到低')
    expect(cardIds()).toEqual(['mock-model-2', 'mock-model'])

    const firstCard = document.querySelector<HTMLElement>('.mx-card')!
    expect(firstCard.querySelector('.mx-model-id')?.textContent?.trim()).toBe('mock-model-2')
    expect(firstCard.querySelector('.mx-efforts')).toBeNull()
    const effortCard = [
      ...document.querySelectorAll<HTMLElement>('.mx-card'),
    ]
      .find(card => card.querySelector('.mx-model-id')?.textContent?.trim() === 'mock-model')!
    expect([
      ...effortCard.querySelectorAll('.mx-efforts .mx-effort'),
    ]
      .map(item => item.textContent?.trim())).toEqual(['low', 'high'])

    buttons().find(item => item.title === '表格视图')!.click()
    await flushPromises()
    const creditsHeader = [
      ...document.querySelectorAll('.mx-table-root thead th'),
    ]
      .find(item => item.textContent?.includes('倍率'))
    expect(creditsHeader?.getAttribute('aria-sort')).toBe('descending')
    expect(document.querySelector('[role="combobox"][aria-label="排序模型"]')?.textContent)
      .toContain('倍率从高到低')
  })
})
