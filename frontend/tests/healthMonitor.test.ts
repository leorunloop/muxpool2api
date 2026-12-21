import type { HealthResponse } from '@/types/health'
import { VueQueryPlugin } from '@tanstack/vue-query'
import { flushPromises, mount } from '@vue/test-utils'
import { describe, expect, it, vi } from 'vitest'
import { defineComponent, h } from 'vue'
import { toast } from 'vue-sonner'
import { notifyError } from '@/api/errorNotifier'
import { ApiError } from '@/api/errors'
import { queryClient } from '@/api/queryClient'
import {
  HEALTH_FAILURE_THRESHOLD,
  initHealthMonitor,
  useHealthMonitor,
} from '@/composables/useHealthMonitor'

// 探针走参数注入，不打桩 '@/api/health'：
// setupFiles 早已加载过该模块，vi.mock 对其不生效（真实探针会在 jsdom 里挂起）
const probe = vi.fn<(signal?: AbortSignal) => Promise<HealthResponse>>()

function gatewayError(status = 503): ApiError {
  return new ApiError({ status, message: 'backend restarting' })
}

const HEALTHY: HealthResponse = { ok: true, accounts: 1, accounts_ready: 1 }

function failProbe(): void {
  probe.mockImplementation(async () => {
    throw gatewayError()
  })
}

/**
 * 模拟真实布局：三个组件同时消费探活（顶栏徽标 / 断连横幅 / 总览页），
 * 但初始化只在宿主（App）里发生一次。
 */
function mountAppLike(): ReturnType<typeof mount> {
  const Consumer = defineComponent({
    setup() {
      return {
        monitor: useHealthMonitor(),
      }
    },
    render: () => h('div'),
  })
  const Host = defineComponent({
    setup() {
      initHealthMonitor({ probe, interval: 60_000 })
    },
    render: () => h('div', [
      h(Consumer),
      h(Consumer),
      h(Consumer),
    ]),
  })

  return mount(Host, {
    global: {
      plugins: [
        [
          VueQueryPlugin,
          { queryClient },
        ],
      ],
    },
  })
}

async function driveToOffline(): Promise<void> {
  failProbe()
  await flushPromises()
  await useHealthMonitor().retryNow()
  await flushPromises()
}

describe('useHealthMonitor 单例状态机', () => {
  it('多组件同时消费时，一次失败只计数 +1，达到阈值才进入断连态', async () => {
    failProbe()
    const wrapper = mountAppLike()
    const monitor = useHealthMonitor()
    await flushPromises()

    // 关键回归：3 个消费方各挂一个 watch 时这里会是 3，断连会被误判
    expect(monitor.consecutiveFailures.value).toBe(1)
    expect(monitor.isOffline.value).toBe(false)

    await monitor.retryNow()
    await flushPromises()

    expect(monitor.consecutiveFailures.value).toBe(HEALTH_FAILURE_THRESHOLD)
    expect(monitor.isOffline.value).toBe(true)

    wrapper.unmount()
  })

  it('断连期间与 5xx 重启窗口不刷通用错误 Toast', async () => {
    const errorSpy = vi.spyOn(toast, 'error')
    const wrapper = mountAppLike()
    const monitor = useHealthMonitor()
    await flushPromises()

    // 首败窗口：502/503 属于重启噪声，压住
    notifyError(gatewayError(502))
    expect(errorSpy).not.toHaveBeenCalled()

    // 普通 5xx 仍要能提示，不能被一刀切吞掉
    notifyError(new ApiError({ status: 500, message: 'internal error' }))
    expect(errorSpy).toHaveBeenCalledTimes(1)

    await monitor.retryNow()
    await flushPromises()
    expect(monitor.isOffline.value).toBe(true)

    // 断连态：任何接口错误都不再逐条弹 Toast
    errorSpy.mockClear()
    notifyError(gatewayError(503))
    notifyError(gatewayError(502))
    notifyError(new ApiError({ status: 500, message: 'internal error' }))
    expect(errorSpy).not.toHaveBeenCalled()

    wrapper.unmount()
  })

  it('恢复时只提示一次，并静默刷新活跃查询（排除 health 自身）', async () => {
    const successSpy = vi.spyOn(toast, 'success')
    const wrapper = mountAppLike()
    const monitor = useHealthMonitor()
    await driveToOffline()
    expect(monitor.isOffline.value).toBe(true)

    const invalidateSpy = vi.spyOn(queryClient, 'invalidateQueries')

    probe.mockImplementation(async () => HEALTHY)
    await monitor.retryNow()
    await flushPromises()

    expect(monitor.isOffline.value).toBe(false)
    expect(monitor.consecutiveFailures.value).toBe(0)
    expect(monitor.health.value?.accounts).toBe(1)
    expect(successSpy).toHaveBeenCalledTimes(1)
    expect(invalidateSpy).toHaveBeenCalledTimes(1)

    const options = invalidateSpy.mock.calls[0]?.[0] as
      | { predicate?: (query: { queryKey: readonly unknown[] }) => boolean }
      | undefined
    expect(options?.predicate?.({
      queryKey: ['health'],
    })).toBe(false)
    expect(options?.predicate?.({
      queryKey: ['accounts'],
    })).toBe(true)

    wrapper.unmount()
  })
})
