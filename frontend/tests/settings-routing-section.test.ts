import { QueryClient, VueQueryPlugin } from '@tanstack/vue-query'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import RoutingSection from '@/components/settings/routing/index.vue'

const api = vi.hoisted(() => ({
  fetchSettingsDetail: vi.fn(),
  saveSettingsPatch: vi.fn(),
  runQuotaScan: vi.fn(),
  resetRestrictionHold: vi.fn(),
}))

vi.mock('@/api/modules/settings', () => api)

function mountSection() {
  const queryClient = new QueryClient({
    defaultOptions: {
      queries: { retry: false },
      mutations: { retry: false },
    },
  })
  return mount(RoutingSection, {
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

describe('设置 · 路由与巡检分区', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    api.fetchSettingsDetail.mockResolvedValue({
      upstream: {
        device_token: '',
        device_token_file: '',
      },
      switches: { global_expiring_first: false, window_probe: true },
      quota_scan_models: [],
      quota_scan_interval_hours: 6,
      quota_scans: [],
      daily_chat_models: [],
      auto_pool: {
        enabled: true,
        sticky_ttl_seconds: 900,
        max_failovers: 3,
        exclude_realms: [],
      },
    })
    api.saveSettingsPatch.mockResolvedValue({})
  })

  it('切换调度与协议开关并填写巡检/打卡模型后，只提交后端生效字段', async () => {
    const wrapper = mountSection()
    await flushPromises()
    await flushPromises()

    const switches = wrapper.findAll('button[role="switch"]')
    expect(switches).toHaveLength(4)
    await switches[0]!.trigger('click')
    await switches[3]!.trigger('click')

    const textareas = wrapper.findAll('textarea')
    expect(textareas).toHaveLength(2)
    await textareas[0]!.setValue('claude-sonnet-4\ngpt-5')
    await textareas[1]!.setValue('deepseek-v3')

    const saveButton = wrapper.findAll('.mp-save-bar button')[1]!
    await vi.waitFor(() => {
      expect(saveButton.attributes('disabled')).toBeUndefined()
    })
    await saveButton.trigger('click')
    await flushPromises()
    await flushPromises()

    expect(api.saveSettingsPatch).toHaveBeenCalledTimes(1)
    const patch = api.saveSettingsPatch.mock.calls[0]![0] as Record<string, unknown>
    expect(patch.global_expiring_first).toBe(true)
    expect(patch.window_probe).toBe(true)
    expect(patch.local_web_tools).toBe(true)
    expect(patch.identity).toEqual({ private_data: 'auto' })
    expect(patch.quota_scan_models).toEqual(['claude-sonnet-4', 'gpt-5'])
    expect(patch.daily_chat_models).toEqual(['deepseek-v3'])
    expect(patch).toHaveProperty('auto_pool')
    expect(patch).not.toHaveProperty('limits')
    expect(patch).not.toHaveProperty('max_payload_mb')
    expect(patch).not.toHaveProperty('usage')
    const dirtyEvents = wrapper.emitted('update:dirty') ?? []
    expect(dirtyEvents.at(-1)).toEqual([false])
    wrapper.unmount()
  })

  it('修改全局自动池参数后随补丁提交', async () => {
    const wrapper = mountSection()
    await flushPromises()
    await flushPromises()

    const ttlInput = wrapper.find('input[aria-label="会话粘性时长（秒）"]')
    await ttlInput.setValue('1200')

    const saveButton = wrapper.findAll('.mp-save-bar button')[1]!
    await vi.waitFor(() => {
      expect(saveButton.attributes('disabled')).toBeUndefined()
    })
    await saveButton.trigger('click')
    await flushPromises()
    await flushPromises()

    expect(api.saveSettingsPatch).toHaveBeenCalledTimes(1)
    const patch = api.saveSettingsPatch.mock.calls[0]![0] as {
      auto_pool: { enabled: boolean, sticky_ttl_seconds: number, max_failovers: number, exclude_realms: string[] }
    }
    expect(patch.auto_pool).toEqual({
      enabled: true,
      sticky_ttl_seconds: 1200,
      max_failovers: 3,
      exclude_realms: [],
    })
    wrapper.unmount()
  })
})
