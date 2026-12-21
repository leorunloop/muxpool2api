import type { MockInstance } from 'vitest'
import { QueryClient, VueQueryPlugin } from '@tanstack/vue-query'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { http } from '@/api/http'
import PanelSecuritySection from '@/components/settings/panel-security/index.vue'
import { normalizeDiagnostics, normalizeLogs, normalizePricing, normalizeSettingsOverview, normalizeUpdates } from '@/features/settings/normalize'
import { passwordChangeSchema, pricingSchema, pricingSignature } from '@/features/settings/schema'
import { useTopbarStore } from '@/stores/topbar'
import SettingsView from '@/views/settings/index.vue'

const confirmMock = vi.fn()
vi.mock('@/components/common/confirm-dialog/useConfirm', () => ({
  confirm: async (...args: unknown[]): Promise<boolean> => Boolean(await confirmMock(...args)),
}))

const setPanelTokenMock = vi.fn()
let requestSpy: MockInstance<typeof http.request>
vi.mock('vue-router', () => ({
  useRouter: () => ({
    push: vi.fn(),
  }),
  onBeforeRouteLeave: () => {},
}))

vi.mock('@/api/session', async (importOriginal) => {
  const actual = await importOriginal<typeof import('@/api/session')>()
  return {
    ...actual,
    setPanelToken: (...args: unknown[]): void => {
      setPanelTokenMock(...args)
    },
    clearPanelToken: (): void => {},
  }
})

const overviewPayload = {
  panel_password_is_default: true,
  api_key_set: true,
  api_key_masked: 'abcd******wxyz',
  auth_required: true,
  api_keys: [
    { id: 'k1', enabled: true },
    { id: 'k2', enabled: false },
  ],
  deleted_api_keys: [
    { id: 'k0' },
  ],
  pricing_enabled: false,
  pricing_refresh_minutes: 30,
  pricing_variant_inherit: true,
}

const pricingPayload = {
  master_enabled: false,
  enabled: false,
  running: false,
  interval_minutes: 30,
  policies: 3,
  models: 2,
  gaps: {
    total: 1,
    or_missing: 1,
    variant_unmatched: 0,
    aliases: 0,
  },
  current: {
    'model-a': { id: 'p1', label: '标准价', via: 'direct' },
  },
  msg: '未运行',
}

const updatesPayload = {
  current_version: 'v1.2.3',
  latest_version: 'v1.2.4',
  update_available: true,
  enabled: true,
  last_attempt: '2026-12-12 10:00',
  release_url: 'https://example.com/release',
}

const logsPayload = {
  total: 1,
  max_id: 7,
  mode: 'memory',
  logs: [
    {
      id: 7,
      level: 'ERROR',
      tag: 'upstream',
      msg: 'boom',
      ts: '2026-12-12 10:00',
    },
  ],
}

function mountWithQuery(component: unknown) {
  const queryClient = new QueryClient({
    defaultOptions: {
      queries: { retry: false },
    },
  })
  return mount(component as never, {
    global: {
      plugins: [
        createPinia(),
        [
          VueQueryPlugin,
          { queryClient },
        ],
      ],
      stubs: {
        RouterLink: { template: '<a><slot /></a>' },
        RouterView: { template: '<div />' },
      },
    },
    attachTo: document.body,
  })
}

beforeEach(() => {
  confirmMock.mockReset()
  setPanelTokenMock.mockReset()
  requestSpy = vi.spyOn(http, 'request')
  requestSpy.mockImplementation(async (config) => {
    const url = String(config.url ?? '')
    const url2 = String(config.url ?? '')
    if (url2.endsWith('/pricing'))
      return { data: pricingPayload }
    if (url2.endsWith('/updates') || url2.endsWith('/updates/check'))
      return { data: updatesPayload }
    if (url2.endsWith('/logs'))
      return { data: logsPayload }
    if (url2.endsWith('/agents')) {
      return {
        data: {
          enabled: true,
          clients: [{}],
          models: [],
        },
      }
    }
    if (url2.endsWith('/console/state')) {
      return {
        data: { supported: true, mode: 'web' },
      }
    }
    if (url2.endsWith('/panel/status')) {
      return {
        data: {
          panel_password_required: true,
          panel_password_is_default: true,
          authenticated: true,
          crypto_ok: true,
        },
      }
    }
    if (url2.endsWith('/panel/password')) {
      return {
        data: { ok: true, token: 'new-token', using_default_password: false },
      }
    }
    if (url === '/settings')
      return { data: overviewPayload }
    throw new Error(`unexpected request: ${url}`)
  })
})

describe('设置数据归一化', () => {
  it('overview：字段缺失时给出安全兜底', () => {
    const value = normalizeSettingsOverview(null)
    expect(value.panelPasswordIsDefault).toBe(false)
    expect(value.apiKeyMasked).toBe('')
    expect(value.keyCount).toBe(0)
    // 后端未显式关闭 pricing_enabled / pricing_variant_inherit 时默认启用，这里同口径
    expect(value.pricingEnabled).toBe(true)
    expect(value.pricingVariantInherit).toBe(true)
    expect(normalizeSettingsOverview({ pricing_enabled: false, pricing_variant_inherit: false })).toMatchObject({
      pricingEnabled: false,
      pricingVariantInherit: false,
    })
    // 后端把缺失的 enabled 视为启用（`get("enabled", True) is not False`），这里同口径
    expect(normalizeSettingsOverview({
      api_keys: [
        { enabled: true },
        {},
      ],
    }).enabledKeyCount).toBe(2)
    expect(normalizeSettingsOverview({
      api_keys: [
        { enabled: false },
      ],
    }).enabledKeyCount).toBe(0)
  })

  it('pricing：current 记录转数组，缺省字段保持 0', () => {
    const value = normalizePricing({
      current: {
        m: {
          id: 'p',
          label: 'L',
          via: 'inherited',
          inherited_from: 'base',
        },
      },
    })
    expect(value.current).toEqual([
      {
        model: 'm',
        id: 'p',
        label: 'L',
        via: 'inherited',
        inheritedFrom: 'base',
      },
    ])
    expect(value.gaps.total).toBe(0)
    expect(normalizePricing(undefined).current).toEqual([])
  })

  it('updates：版本未知时显示占位而不是 undefined', () => {
    expect(normalizeUpdates({}).currentVersion).toBe('未知')
    expect(normalizeUpdates({ update_available: true }).updateAvailable).toBe(true)
  })

  it('logs：level 未知归一为 info，mode 兜底 memory', () => {
    const value = normalizeLogs({
      logs: [
        {
          id: 1,
          level: 'TRACE',
          tag: 't',
          msg: 'm',
        },
      ],
    })
    expect(value.items[0]?.level).toBe('trace')
    expect(normalizeLogs({}).mode).toBe('memory')
    expect(normalizeLogs({
      logs: [
        { id: 2 },
      ],
    }).items[0]?.level).toBe('info')
  })

  it('diagnostics：只取摘要，不泄漏整份配置', () => {
    const summary = normalizeDiagnostics({
      enabled: true,
      clients: [{}, {}],
    }, { supported: true, mode: 'web' }, {
      total: 3,
      maxId: 3,
      mode: 'db',
      stored: 3,
      dbBytes: 10,
      items: [],
    })
    expect(summary).toMatchObject({
      agentsEnabled: true,
      agentClients: 2,
      consoleMode: 'web',
      logsMode: 'db',
      logCount: 3,
    })
  })
})

describe('设置表单校验与脏检查', () => {
  it('密码：两次不一致时报错', () => {
    const result = passwordChangeSchema.safeParse({ current: 'a', next: '1234', confirm: '1235' })
    expect(result.success).toBe(false)
    if (!result.success)
      expect(result.error.issues[0]?.message).toBe('两次输入不一致')
  })

  it('密码：新密码少于 4 位被拒', () => {
    expect(passwordChangeSchema.safeParse({ current: 'a', next: '123', confirm: '123' }).success).toBe(false)
  })

  it('定价：间隔必须是 0..10080 的整数', () => {
    expect(pricingSchema.safeParse({ masterEnabled: true, refreshMinutes: '15', variantInherit: false }).success).toBe(true)
    expect(pricingSchema.safeParse({ masterEnabled: true, refreshMinutes: '1.5', variantInherit: false }).success).toBe(false)
    expect(pricingSchema.safeParse({ masterEnabled: true, refreshMinutes: '20000', variantInherit: false }).success).toBe(false)
  })

  it('脏检查：只比较可编辑字段', () => {
    const base = { masterEnabled: false, refreshMinutes: 30, variantInherit: true }
    expect(pricingSignature({ ...base })).toBe(pricingSignature({ ...base, refreshMinutes: 30 }))
    expect(pricingSignature({ ...base, refreshMinutes: 31 })).not.toBe(pricingSignature(base))
  })
})

describe('面板与安全分区', () => {
  it('输入密码后上报脏状态，提交成功接管新 token 并清空表单', async () => {
    const wrapper = mountWithQuery(PanelSecuritySection)
    await flushPromises()
    await flushPromises()

    const inputs = wrapper.findAll('input[type="password"]')
    expect(inputs).toHaveLength(3)
    await inputs[0]!.setValue('old-pass')
    await inputs[1]!.setValue('new-pass')
    await inputs[2]!.setValue('new-pass')
    expect(wrapper.emitted('update:dirty')?.at(-1)).toEqual([true])

    const save = wrapper.findAll('button').find(button => button.text().includes('更新密码'))
    expect(save).toBeDefined()
    await save!.trigger('click')
    await vi.waitFor(() => {
      expect(setPanelTokenMock).toHaveBeenCalledWith('new-token')
    })
    expect(requestSpy.mock.calls.some(call => String(call[0]?.url).endsWith('/panel/password'))).toBe(true)
    expect(wrapper.emitted('update:dirty')?.at(-1)).toEqual([false])
    wrapper.unmount()
  })
})

describe('设置页编排', () => {
  it('默认落在面板与安全，切换分区后渲染对应内容', async () => {
    const wrapper = mountWithQuery(SettingsView)
    await flushPromises()
    await flushPromises()
    expect(wrapper.text()).toContain('修改面板密码')

    const tab = wrapper.findAll('button').find(button => button.text().includes('日志与诊断'))
    await tab!.trigger('click')
    await flushPromises()
    await flushPromises()
    expect(wrapper.text()).toContain('最近日志')
    expect(wrapper.text()).toContain('boom')
    wrapper.unmount()
  })

  it('有未保存改动时切换分区会先确认，取消则留在原分区', async () => {
    confirmMock.mockResolvedValue(false)
    const wrapper = mountWithQuery(SettingsView)
    await flushPromises()
    await flushPromises()

    const password = wrapper.findAll('input[type="password"]')
    await password[0]!.setValue('dirty')
    await flushPromises()
    expect(wrapper.text()).toContain('有未保存的')

    const pricingTab = wrapper.findAll('button').find(button => button.text().includes('定价配置'))
    await pricingTab!.trigger('click')
    await flushPromises()
    expect(confirmMock).toHaveBeenCalled()
    expect(wrapper.text()).toContain('修改面板密码')
    wrapper.unmount()
  })

  it('挂载时注册顶栏状态与刷新处理器，卸载时清理', async () => {
    const wrapper = mountWithQuery(SettingsView)
    await flushPromises()
    await flushPromises()

    const topbar = useTopbarStore()
    expect(topbar.statusText).toContain('安全与鉴权')
    expect(topbar.refreshHandler).not.toBeNull()

    wrapper.unmount()
    expect(topbar.refreshHandler).toBeNull()
  })

  it('定价分区修改开关后上报脏状态，保存调用 /settings/save', async () => {
    const wrapper = mountWithQuery(SettingsView)
    await flushPromises()
    await flushPromises()

    const pricingTab = wrapper.findAll('button').find(button => button.text().includes('定价配置'))
    await pricingTab!.trigger('click')
    await flushPromises()
    await flushPromises()

    const toggle = wrapper.find('[role="switch"]')
    expect(toggle.exists()).toBe(true)
    await toggle.trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('有未保存的')

    const save = wrapper.findAll('button').find(button => button.text().includes('保存定价配置'))
    expect(save).toBeDefined()
    await save!.trigger('click')
    await vi.waitFor(() => {
      expect(requestSpy.mock.calls.some(call => String(call[0]?.url).endsWith('/settings/save'))).toBe(true)
    })
    wrapper.unmount()
  })

  it('日志分区切换级别与关键词会携带参数重新请求', async () => {
    const wrapper = mountWithQuery(SettingsView)
    await flushPromises()
    await flushPromises()

    const diagnosticsTab = wrapper.findAll('button').find(button => button.text().includes('日志与诊断'))
    await diagnosticsTab!.trigger('click')
    await flushPromises()
    await flushPromises()

    const errorButton = wrapper.findAll('.mp-tab').find(button => button.text() === 'ERROR')
    expect(errorButton).toBeDefined()
    await errorButton!.trigger('click')
    await vi.waitFor(() => {
      const calls = requestSpy.mock.calls.map(call => call[0] as { params?: Record<string, unknown> } | undefined)
      expect(calls.some(config => config?.params?.level === 'ERROR')).toBe(true)
    })

    await wrapper.find('input[aria-label="搜索日志"]').setValue('boom')
    await vi.waitFor(() => {
      const calls = requestSpy.mock.calls.map(call => call[0] as { params?: Record<string, unknown> } | undefined)
      expect(calls.some(config => config?.params?.search === 'boom')).toBe(true)
    }, { timeout: 1500 })
    wrapper.unmount()
  })
})
