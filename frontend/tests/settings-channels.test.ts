import { QueryClient, VueQueryPlugin } from '@tanstack/vue-query'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { describe, expect, it, vi } from 'vitest'
import ChannelsSection from '@/components/settings/channels/index.vue'
import { formatChannelHealth, normalizeChannelsSettings } from '@/features/settings/normalize'
import {
  buildChannelsPatch,
  channelsFormFrom,
  validateChannelsSettings,
} from '@/features/settings/payload'

const api = vi.hoisted(() => ({
  fetchSettingsDetail: vi.fn(),
  saveSettingsPatch: vi.fn(),
  testChannel: vi.fn(),
}))

const toast = vi.hoisted(() => ({
  success: vi.fn(),
  error: vi.fn(),
  warning: vi.fn(),
}))

vi.mock('@/api/modules/settings', () => api)
vi.mock('vue-sonner', () => ({ toast }))

const RAW = {
  codearts: {
    enabled: true,
    timeout_seconds: 30,
    stream_timeout_seconds: 600,
    models_ttl_seconds: 300,
    max_concurrent: 1,
    benefit_auto_claim: true,
    credits_auto_claim: false,
    configured: true,
    accounts: 4,
    healthy: 3,
  },
  quwork: {
    enabled: false,
    auto_checkin: true,
    max_concurrent: 2,
    timeout_seconds: 30,
    stream_timeout_seconds: 600,
    models_ttl_seconds: 300,
    balance_ttl_seconds: 60,
    configured: false,
    base_url: 'https://llm.quwork.cn/v1',
    accounts: 0,
    healthy: 0,
  },
  trae: {
    enabled: true,
    auto_checkin: false,
    max_concurrent: 2,
    timeout_seconds: 30,
    stream_timeout_seconds: 600,
    models_ttl_seconds: 300,
    balance_ttl_seconds: 60,
    configured: true,
    core_url: 'https://trae-api-cn.mchost.guru',
    stats: {
      total: 6,
      enabled: 5,
      ready: 4,
      disabled: 1,
    },
  },
}

function mountSection() {
  const queryClient = new QueryClient({
    defaultOptions: {
      queries: { retry: false },
      mutations: { retry: false },
    },
  })
  return mount(ChannelsSection, {
    global: {
      plugins: [
        createPinia(),
        [
          VueQueryPlugin,
          { queryClient },
        ],
      ],
    },
  })
}

async function waitForData(wrapper: { vm: unknown }): Promise<void> {
  await vi.waitFor(() => {
    const instance = wrapper.vm as { $: { setupState: { baseline?: unknown } } }
    expect(instance.$.setupState.baseline ?? null).not.toBeNull()
  })
}

describe('设置 · 扩展渠道 · 归一化与校验', () => {
  it('读取 Trae 的 stats 结构，忽略多余统计项', () => {
    const settings = normalizeChannelsSettings(RAW)
    expect(settings.trae.stats).toEqual({ total: 6, enabled: 5, ready: 4 })
    expect(settings.trae.coreUrl).toBe('https://trae-api-cn.mchost.guru')
    expect(settings.codearts.accounts).toBe(4)
    expect(settings.quwork.baseUrl).toBe('https://llm.quwork.cn/v1')
  })

  it('缺省字段回退默认值', () => {
    const settings = normalizeChannelsSettings({})
    expect(settings.codearts.timeoutSeconds).toBe(30)
    expect(settings.codearts.maxConcurrent).toBe(1)
    expect(settings.codearts.benefitAutoClaim).toBe(true)
    expect(settings.quwork.maxConcurrent).toBe(2)
    expect(settings.trae.balanceTtlSeconds).toBe(60)
    expect(settings.trae.stats.total).toBe(0)
  })

  it('解析渠道健康对象与字符串形态', () => {
    expect(formatChannelHealth('ok')).toBe('ok')
    expect(formatChannelHealth({ ok: true, latency_ms: 42.4 })).toBe('正常 (42ms)')
    expect(formatChannelHealth({ ok: false, error: 'token expired' })).toBe('token expired')
    expect(formatChannelHealth({ ok: false })).toBe('异常')
    expect(formatChannelHealth(null)).toBe('')
  })

  it('按渠道白名单校验范围与整数约束', () => {
    const form = channelsFormFrom(normalizeChannelsSettings(RAW))
    expect(validateChannelsSettings(form)).toEqual({})
    form.codearts.timeoutSeconds = '0'
    form.codearts.maxConcurrent = '1.5'
    form.trae.maxConcurrent = '33'
    form.quwork.balanceTtlSeconds = '14'
    const errors = validateChannelsSettings(form)
    expect(errors['codearts.timeout_seconds']).toContain('1–600')
    expect(errors['codearts.max_concurrent']).toContain('必须是整数')
    expect(errors['trae.max_concurrent']).toContain('1–32')
    expect(errors['quwork.balance_ttl_seconds']).toContain('15–600')
  })
})

describe('设置 · 扩展渠道 · 补丁构建', () => {
  it('只提交变更字段并剥离只读字段', () => {
    const baseline = channelsFormFrom(normalizeChannelsSettings(RAW))
    const current = channelsFormFrom(normalizeChannelsSettings(RAW))
    current.codearts.timeoutSeconds = '45'
    const patch = buildChannelsPatch(current, baseline)
    expect(patch).toEqual({
      codearts: { timeout_seconds: 45 },
    })
    expect(JSON.stringify(patch)).not.toContain('configured')
    expect(JSON.stringify(patch)).not.toContain('accounts')
  })

  it('未变更的渠道不出现，字符串输入转成数字', () => {
    const baseline = channelsFormFrom(normalizeChannelsSettings(RAW))
    const current = channelsFormFrom(normalizeChannelsSettings(RAW))
    current.quwork.maxConcurrent = '7'
    const patch = buildChannelsPatch(current, baseline)
    expect(patch).toEqual({
      quwork: { max_concurrent: 7 },
    })
    expect(buildChannelsPatch(current, current)).toEqual({})
  })

  it('伴随停用警告时仍提示保存成功', async () => {
    api.fetchSettingsDetail.mockResolvedValue(RAW)
    api.saveSettingsPatch.mockResolvedValue({ warning: 'CodeArts 出口已停用，默认出口已切回国际版。' })
    const wrapper = mountSection()
    await waitForData(wrapper)
    const switches = wrapper.findAll('button.mp-switch')
    await switches[0]!.trigger('click')
    await vi.waitFor(() => expect(wrapper.emitted('update:dirty')?.at(-1)).toEqual([true]))
    const save = wrapper.findAll('.mp-save-bar button')
    await save[1]!.trigger('click')
    await vi.waitFor(() => expect(api.saveSettingsPatch).toHaveBeenCalled())
    expect(api.saveSettingsPatch.mock.calls[0]![0]).toHaveProperty('codearts')
    await vi.waitFor(() => expect(toast.warning).toHaveBeenCalledWith('CodeArts 出口已停用，默认出口已切回国际版。'))
    await vi.waitFor(() => expect(toast.success).toHaveBeenCalled())
  })

  it('未启用渠道的测试按钮禁用', async () => {
    api.fetchSettingsDetail.mockResolvedValue({
      ...RAW,
      quwork: { ...RAW.quwork, enabled: false },
    })
    api.saveSettingsPatch.mockResolvedValue({ ok: true })
    const wrapper = mountSection()
    await waitForData(wrapper)
    const testButtons = wrapper.findAll('button.mp-btn').filter(button => button.text().includes('测试连接'))
    expect(testButtons.length).toBe(4)
    expect(testButtons[1]!.attributes('disabled')).toBeDefined()
    expect(testButtons[0]!.attributes('disabled')).toBeUndefined()
  })

  it('trae 返回 HTTP 200 但 ok:false 时显示为未通过', async () => {
    api.fetchSettingsDetail.mockResolvedValue(RAW)
    api.saveSettingsPatch.mockResolvedValue({ ok: true })
    api.testChannel.mockResolvedValue({
      ok: false,
      status: 200,
      health: '',
      models: 0,
      stats: null,
      ready: 0,
      total: 6,
      enabledCount: 5,
      message: '没有就绪账号',
      coreUrl: '',
    })
    const wrapper = mountSection()
    await waitForData(wrapper)
    const testButtons = wrapper.findAll('button.mp-btn').filter(button => button.text().includes('测试连接'))
    await testButtons[3]!.trigger('click')
    await vi.waitFor(() => expect(api.testChannel).toHaveBeenCalledWith('trae'))
    await flushPromises()
    expect(wrapper.text()).toContain('测试未通过')
    expect(wrapper.text()).toContain('没有就绪账号')
    expect(wrapper.text()).toContain('就绪 0 / 共 6')
  })
})
