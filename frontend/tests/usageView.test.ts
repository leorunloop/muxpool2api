import { QueryClient, VueQueryPlugin } from '@tanstack/vue-query'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { nextTick } from 'vue'
import { useTopbarStore } from '@/stores/topbar'
import UsageView from '@/views/usage/index.vue'
import { chooseSelectOption } from './selectHelpers'

const mocks = vi.hoisted(() => ({
  fetchUsageAnalytics: vi.fn(),
  fetchUsageTimeseries: vi.fn(),
  fetchUsageRecent: vi.fn(),
  fetchUsagePerf: vi.fn(),
  fetchUsageRemaining: vi.fn(),
  fetchCreditGrants: vi.fn(),
  refreshCredits: vi.fn(),
  downloadText: vi.fn(),
  toastError: vi.fn(),
}))

vi.mock('@/api/modules/usage', () => ({
  fetchUsageAnalytics: mocks.fetchUsageAnalytics,
  fetchUsageTimeseries: mocks.fetchUsageTimeseries,
  fetchUsageRecent: mocks.fetchUsageRecent,
  fetchUsagePerf: mocks.fetchUsagePerf,
  fetchUsageRemaining: mocks.fetchUsageRemaining,
  fetchCreditGrants: mocks.fetchCreditGrants,
  refreshCredits: mocks.refreshCredits,
}))

vi.mock('@/lib/download', () => ({
  downloadText: mocks.downloadText,
}))

vi.mock('vue-sonner', () => ({
  toast: {
    error: mocks.toastError,
    success: vi.fn(),
  },
  Toaster: { template: '<div />' },
}))

vi.mock('@number-flow/vue', () => ({
  default: {
    props: ['value'],
    template: '<span class="number-flow">{{ value }}</span>',
  },
}))

vi.mock('vue-echarts', () => ({
  default: { template: '<div class="trend-chart" />' },
}))

vi.mock('@tanstack/vue-virtual', async () => {
  const { computed } = await import('vue')
  return {
    useVirtualizer: (options: { value: { count: number } }) => computed(() => {
      const count = options.value.count
      return {
        getVirtualItems: () => Array.from({ length: count }, (_, index) => ({
          index,
          key: index,
          size: 38,
          start: index * 38,
        })),
        getTotalSize: () => count * 38,
      }
    }),
  }
})

const ANALYTICS = {
  summary: {
    window: {
      requests: 12,
      prompt_tokens: 100,
      completion_tokens: 200,
      cached_tokens: 92,
      total_tokens: 300,
      credit: 18.6,
      cost_cny: null,
    },
  },
  models: [
    {
      model: 'claude-sonnet-4-6',
      requests: 8,
      total_tokens: 240,
      credit: 14.2,
      cost_cny: null,
    },
    {
      model: 'gpt-5.2',
      requests: 4,
      total_tokens: 60,
      credit: 4.4,
      cost_cny: 0.02,
    },
  ],
  accounts: [
    {
      uid: 'acc_186',
      requests: 9,
      total_tokens: 260,
      credit: 15.1,
      cost_cny: null,
    },
  ],
}

const TIMESERIES = {
  series: [
    {
      at: 1_700_000_000,
      requests: 5,
      total_tokens: 100,
      credit: 6.2,
      cost_cny: null,
    },
    {
      at: 1_700_003_600,
      requests: 7,
      total_tokens: 200,
      credit: 12.4,
      cost_cny: 0.02,
    },
  ],
}

const RECENT = {
  rows: [
    {
      id: 'r1',
      at: 1_700_000_000,
      model: 'claude-sonnet-4-6',
      realm: 'cn',
      outcome: 'ok',
      total_tokens: 9,
      credit: 1.85,
      cost_cny: null,
      latency_ms: 120,
    },
    {
      id: 'r2',
      at: 1_700_000_100,
      model: 'gpt-5.2',
      realm: 'intl',
      outcome: 'error',
      total_tokens: 4,
      credit: 0,
      cost_cny: 0.01,
      latency_ms: 880,
    },
  ],
  total: 42,
}

function mountView() {
  const queryClient = new QueryClient({
    defaultOptions: {
      queries: { retry: false },
    },
  })
  const pinia = createPinia()
  const wrapper = mount(UsageView, {
    global: {
      plugins: [
        pinia,
        [
          VueQueryPlugin,
          { queryClient },
        ],
      ],
    },
  })
  return { wrapper, pinia }
}

async function settle(): Promise<void> {
  await nextTick()
  await flushPromises()
  await nextTick()
}

beforeEach(() => {
  mocks.fetchUsageAnalytics.mockReset().mockResolvedValue(ANALYTICS)
  mocks.fetchUsageTimeseries.mockReset().mockResolvedValue(TIMESERIES)
  mocks.fetchUsageRecent.mockReset().mockResolvedValue(RECENT)
  mocks.fetchUsagePerf.mockReset().mockResolvedValue({ sampled: 0, by_model: {} })
  mocks.fetchUsageRemaining.mockReset().mockResolvedValue({ rows: [] })
  mocks.fetchCreditGrants.mockReset().mockResolvedValue({ rows: [], summary: {} })
  mocks.refreshCredits.mockReset().mockResolvedValue({ results: [] })
  mocks.downloadText.mockReset()
  mocks.toastError.mockReset()
})

afterEach(() => {
  vi.clearAllMocks()
})

describe('usageView', () => {
  it('渲染 KPI、未定价与顶栏状态，并注册刷新', async () => {
    const { wrapper, pinia } = mountView()
    await settle()

    const text = wrapper.text()
    expect(text).toContain('请求数')
    expect(text).toContain('12')
    expect(text).toContain('300')
    expect(text).toContain('积分消耗')
    expect(text).toContain('18.6')
    expect(text).toContain('1.85')
    expect(text).toContain('缓存 92.0%')
    expect(text).toContain('未定价')
    expect(text).not.toContain('¥0.0000')
    expect(text).toContain('共 42 条请求')
    expect(text).toContain('claude-sonnet-4-6')

    const topbar = useTopbarStore(pinia)
    expect(topbar.statusText).toBe('今天 · 12 次请求')
    expect(topbar.statusTone).toBe('live')
    expect(topbar.refreshHandler).not.toBeNull()

    await topbar.refreshHandler?.()
    expect(mocks.fetchUsageAnalytics).toHaveBeenCalledTimes(2)
    expect(mocks.fetchUsageTimeseries).toHaveBeenCalledTimes(2)
    expect(mocks.fetchUsageRecent).toHaveBeenCalledTimes(2)

    wrapper.unmount()
  })

  it('切换时间窗口与渠道会以新参数重取三个接口', async () => {
    const { wrapper } = mountView()
    await settle()
    mocks.fetchUsageAnalytics.mockClear()
    mocks.fetchUsageTimeseries.mockClear()
    mocks.fetchUsageRecent.mockClear()

    const weekButton = wrapper.findAll('button').find(item => item.text() === '近 7 天')
    expect(weekButton).toBeTruthy()
    await weekButton!.trigger('click')
    await settle()
    expect(mocks.fetchUsageAnalytics).toHaveBeenLastCalledWith({ range: 'week', realm: '' })
    expect(mocks.fetchUsageTimeseries).toHaveBeenLastCalledWith({ range: 'week', realm: '' })

    await chooseSelectOption(wrapper, '渠道', 'WorkBuddy 国内')
    await settle()
    expect(mocks.fetchUsageAnalytics).toHaveBeenLastCalledWith({ range: 'week', realm: 'cn' })
    expect(mocks.fetchUsageTimeseries).toHaveBeenLastCalledWith({ range: 'week', realm: 'cn' })

    wrapper.unmount()
  })

  it('模型输入与结果分段器把 model/outcome/page/limit 透传给明细接口', async () => {
    const { wrapper } = mountView()
    await settle()
    mocks.fetchUsageRecent.mockClear()

    await wrapper.find('input[aria-label="按模型过滤"]').setValue('claude')
    await vi.waitFor(() => {
      expect(mocks.fetchUsageRecent).toHaveBeenLastCalledWith(expect.objectContaining({
        model: 'claude',
        outcome: '',
        page: 1,
        limit: 200,
      }))
    }, { timeout: 1000 })

    const okButton = wrapper.findAll('button').find(item => item.text() === '成功')
    await okButton!.trigger('click')
    await settle()
    expect(mocks.fetchUsageRecent).toHaveBeenLastCalledWith(expect.objectContaining({
      model: 'claude',
      outcome: 'ok',
      page: 1,
      limit: 200,
    }))

    wrapper.unmount()
  })

  it('切换到趋势与分布后渲染趋势区与模型/账号排行', async () => {
    const { wrapper } = mountView()
    await settle()

    const tabButton = wrapper.findAll('button').find(item => item.text().includes('趋势与分布'))
    await tabButton!.trigger('click')
    await settle()

    const text = wrapper.text()
    expect(text).toContain('请求趋势')
    expect(text).toContain('模型用量分布')
    expect(text).toContain('账号用量分布')
    expect(text).toContain('acc_186')
    expect(text).toContain('14.2')
    expect(text).toContain('15.1')
    expect(text).toContain('2 个时间桶')
    expect(text).toContain('模型 2 · 账号 1')

    const creditModeButton = wrapper.findAll('button').find(item => item.text().trim() === '积分')
    expect(creditModeButton).toBeTruthy()
    await creditModeButton!.trigger('click')
    await settle()
    expect(wrapper.text()).toContain('右积分')

    wrapper.unmount()
  })

  it('有数据时 CSV 与 JSON 导出都会触发下载', async () => {
    const { wrapper } = mountView()
    await settle()

    const csvButton = wrapper.findAll('button').find(item => item.text().includes('CSV'))
    await csvButton!.trigger('click')
    expect(mocks.downloadText).toHaveBeenCalledTimes(1)
    const csvCall = mocks.downloadText.mock.calls[0] as unknown as [string, string]
    const [content, csvName] = csvCall
    expect(String(csvName)).toMatch(/^muxpool2api-usage-.*\.csv$/)
    expect(String(content)).toContain('未定价')

    const jsonButton = wrapper.findAll('button').find(item => item.text().includes('JSON'))
    await jsonButton!.trigger('click')
    expect(mocks.downloadText).toHaveBeenCalledTimes(2)
    const jsonCall = mocks.downloadText.mock.calls[1] as unknown as [string, string]
    const jsonName = jsonCall[1]
    expect(String(jsonName)).toMatch(/^muxpool2api-usage-.*\.json$/)
    expect(mocks.toastError).not.toHaveBeenCalled()

    wrapper.unmount()
  })

  it('空明细导出时弹出错误提示', async () => {
    mocks.fetchUsageRecent.mockResolvedValue({ rows: [], total: 0 })
    const { wrapper } = mountView()
    await settle()

    const jsonButton = wrapper.findAll('button').find(item => item.text().includes('JSON'))
    await jsonButton!.trigger('click')
    expect(mocks.toastError).toHaveBeenCalledWith('当前过滤条件下没有明细可导出')
    expect(mocks.downloadText).not.toHaveBeenCalled()

    wrapper.unmount()
  })

  it('卸载时清理顶栏注册', async () => {
    const { wrapper, pinia } = mountView()
    await settle()
    const topbar = useTopbarStore(pinia)
    expect(topbar.statusText).not.toBe('')

    wrapper.unmount()
    expect(topbar.statusText).toBe('')
    expect(topbar.hasActions).toBe(false)
  })
})
