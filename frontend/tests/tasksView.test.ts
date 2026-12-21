import { QueryClient, VueQueryPlugin } from '@tanstack/vue-query'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { nextTick } from 'vue'
import { useTopbarStore } from '@/stores/topbar'
import TasksView from '@/views/tasks/index.vue'

const mocks = vi.hoisted(() => ({
  fetchTasks: vi.fn(),
  fetchScheduler: vi.fn(),
  fetchProxySlots: vi.fn(),
  runTask: vi.fn(),
  toggleScheduler: vi.fn(),
  triggerScheduler: vi.fn(),
  saveProxySlots: vi.fn(),
  testProxySlot: vi.fn(),
  confirm: vi.fn(),
  toastError: vi.fn(),
}))

vi.mock('@/api/modules/tasks', () => ({
  fetchTasks: mocks.fetchTasks,
  fetchScheduler: mocks.fetchScheduler,
  fetchProxySlots: mocks.fetchProxySlots,
  runTask: mocks.runTask,
  toggleScheduler: mocks.toggleScheduler,
  triggerScheduler: mocks.triggerScheduler,
  saveProxySlots: mocks.saveProxySlots,
  testProxySlot: mocks.testProxySlot,
}))

vi.mock('@/components/common/confirm-dialog/useConfirm', () => ({
  confirm: mocks.confirm,
}))

vi.mock('vue-sonner', () => ({
  toast: {
    success: vi.fn(),
    error: mocks.toastError,
  },
  Toaster: { template: '<div />' },
}))

const TASKS = {
  tasks: [
    {
      id: 'checkin',
      label: '自动签到',
      enabled: true,
      cron: '0 6 * * *',
      last_run_time: 1_700_000_000,
      next_run_time: 1_700_003_600,
    },
    {
      id: 'refresh',
      label: 'Token 刷新',
      enabled: false,
      cron: '*/30 * * * *',
    },
  ],
}

const SCHEDULER = {
  status: {
    enabled: true,
    running: false,
    last_run_time: 1_700_000_000,
    next_run_time: 1_700_003_600,
  },
}

const SLOTS = {
  slots: [
    {
      id: 's1',
      name: 'hk',
      url: 'http://127.0.0.1:7890',
      enabled: true,
      bound: 2,
      connected: true,
    },
    {
      id: 's2',
      name: 'us',
      url: '',
      enabled: false,
      bound: 0,
      connected: null,
    },
  ],
}

function mountView() {
  const queryClient = new QueryClient({
    defaultOptions: {
      queries: { retry: false },
      mutations: { retry: false },
    },
  })
  const pinia = createPinia()
  const wrapper = mount(TasksView, {
    attachTo: document.body,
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
  return { wrapper, pinia, queryClient }
}

async function settle(): Promise<void> {
  await nextTick()
  await flushPromises()
  await nextTick()
}

function setInput(element: Element, value: string): void {
  const input = element as HTMLInputElement
  input.value = value
  input.dispatchEvent(new Event('input', { bubbles: true }))
}

function findButton(label: string): HTMLButtonElement | undefined {
  return Array.from(document.body.querySelectorAll('button')).find(
    button => button.getAttribute('aria-label') === label,
  )
}

function submitDialog(): void {
  const form = document.body.querySelector('form')
  expect(form).toBeTruthy()
  form!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
}

beforeEach(() => {
  mocks.fetchTasks.mockReset().mockResolvedValue(TASKS)
  mocks.fetchScheduler.mockReset().mockResolvedValue(SCHEDULER)
  mocks.fetchProxySlots.mockReset().mockResolvedValue(SLOTS)
  mocks.runTask.mockReset().mockResolvedValue({})
  mocks.toggleScheduler.mockReset().mockResolvedValue({})
  mocks.triggerScheduler.mockReset().mockResolvedValue({})
  mocks.saveProxySlots.mockReset().mockResolvedValue({})
  mocks.testProxySlot.mockReset().mockResolvedValue({})
  mocks.confirm.mockReset().mockResolvedValue(true)
  mocks.toastError.mockReset()
})

afterEach(() => {
  document.body.innerHTML = ''
  vi.clearAllMocks()
})

describe('tasksView', () => {
  it('渲染 4 格 KPI、顶栏状态与刷新注册，卸载时清理', async () => {
    const { wrapper, pinia } = mountView()
    await settle()

    const text = wrapper.text()
    expect(text).toContain('运行中')
    expect(text).toContain('定时任务')
    expect(text).toContain('代理槽位')
    expect(text).toContain('可连通 1')
    expect(text).toContain('共 2 / 2 项任务')
    expect(text).toContain('启用 1 · 停用 1')
    expect(text).toContain('自动签到')

    const topbar = useTopbarStore(pinia)
    expect(topbar.statusText).toBe('调度器运行中 · 2 项任务')
    expect(topbar.statusTone).toBe('live')
    expect(topbar.refreshHandler).not.toBeNull()

    await topbar.refreshHandler?.()
    expect(mocks.fetchTasks).toHaveBeenCalledTimes(2)
    expect(mocks.fetchScheduler).toHaveBeenCalledTimes(2)
    expect(mocks.fetchProxySlots).toHaveBeenCalledTimes(2)

    wrapper.unmount()
    expect(topbar.refreshHandler).toBeNull()
  })

  it('切换调度器启停与立即触发分别调用对应接口', async () => {
    const { wrapper } = mountView()
    await settle()

    const toggle = Array.from(wrapper.findAll('button')).find(item => item.text() === '停用')
    expect(toggle).toBeTruthy()
    await toggle!.trigger('click')
    await settle()
    expect(mocks.toggleScheduler).toHaveBeenCalledWith(false)

    const trigger = Array.from(wrapper.findAll('button')).find(item => item.text() === '立即触发')
    expect(trigger).toBeTruthy()
    await trigger!.trigger('click')
    await settle()
    expect(mocks.triggerScheduler).toHaveBeenCalledTimes(1)

    wrapper.unmount()
  })

  it('任务状态筛选、uid 防抖与立即执行', async () => {
    const { wrapper } = mountView()
    await settle()

    const disabledFilter = wrapper.findAll('.mp-seg-btn').find(item => item.text() === '停用')
    await disabledFilter!.trigger('click')
    await settle()
    expect(wrapper.text()).not.toContain('自动签到')
    expect(wrapper.text()).toContain('Token 刷新')
    expect(wrapper.text()).toContain('共 1 / 2 项任务')

    const allFilter = wrapper.findAll('.mp-seg-btn').find(item => item.text() === '全部')
    await allFilter!.trigger('click')
    await settle()

    mocks.fetchTasks.mockClear()
    await wrapper.find('input[aria-label="uid 过滤"]').setValue('u1')
    await vi.waitFor(() => {
      expect(mocks.fetchTasks).toHaveBeenLastCalledWith('u1')
    }, { timeout: 1000 })

    const runButton = wrapper.find('button[aria-label="立即执行 自动签到"]')
    expect(runButton.exists()).toBe(true)
    await runButton.trigger('click')
    await settle()
    expect(mocks.runTask).toHaveBeenCalledWith('checkin', 'u1')

    wrapper.unmount()
  })

  it('槽位 Tab 支持搜索、测试、新增、编辑与删除整表保存', async () => {
    const { wrapper } = mountView()
    await settle()

    const slotTab = Array.from(wrapper.findAll('button')).find(item => item.text().includes('代理槽位'))
    await slotTab!.trigger('click')
    await settle()
    expect(wrapper.text()).toContain('共 2 / 2 个槽位')
    expect(wrapper.text()).toContain('共绑定 2 个账号')

    // 搜索
    await wrapper.find('input[aria-label="搜索代理槽位"]').setValue('hk')
    await settle()
    expect(wrapper.text()).toContain('hk')
    expect(wrapper.text()).not.toContain('us')
    await wrapper.find('input[aria-label="搜索代理槽位"]').setValue('')
    await settle()

    // 测试（行级锁只影响当前行）
    const testButton = findButton('测试 hk')
    expect(testButton).toBeTruthy()
    testButton!.click()
    await settle()
    expect(mocks.testProxySlot).toHaveBeenCalledWith('s1')

    // 新增
    const createButton = Array.from(wrapper.findAll('button')).find(item => item.text() === '新增槽位')
    await createButton!.trigger('click')
    await settle()
    const nameInput = document.body.querySelector('input[placeholder="例如 香港出口"]')
    expect(nameInput).toBeTruthy()
    setInput(nameInput!, 'jp')
    await nextTick()
    submitDialog()
    await vi.waitFor(() => {
      expect(mocks.saveProxySlots).toHaveBeenCalledTimes(1)
    }, { timeout: 1000 })
    const created = mocks.saveProxySlots.mock.calls[0]![0] as Array<{ name: string }>
    expect(created.map(item => item.name)).toContain('jp')

    // 编辑
    findButton('编辑 hk')!.click()
    await settle()
    const editInput = document.body.querySelector('input[placeholder="例如 香港出口"]')
    setInput(editInput!, 'hk-2')
    await nextTick()
    submitDialog()
    await vi.waitFor(() => {
      expect(mocks.saveProxySlots).toHaveBeenCalledTimes(2)
    }, { timeout: 1000 })
    const edited = mocks.saveProxySlots.mock.calls[1]![0] as Array<{ name: string }>
    expect(edited.map(item => item.name)).toContain('hk-2')

    // 删除
    findButton('删除 hk')!.click()
    await settle()
    expect(mocks.confirm).toHaveBeenCalled()
    await vi.waitFor(() => {
      expect(mocks.saveProxySlots).toHaveBeenCalledTimes(3)
    }, { timeout: 1000 })
    const removed = mocks.saveProxySlots.mock.calls[2]![0] as Array<{ id: string }>
    expect(removed.map(item => item.id)).not.toContain('s1')

    wrapper.unmount()
  })
})
