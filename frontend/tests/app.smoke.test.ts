import { QueryClient, VueQueryPlugin } from '@tanstack/vue-query'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import App from '@/app/index.vue'
import { useHealthMonitor } from '@/composables/useHealthMonitor'
import router from '@/router'

/** 构造一个"后端离线 + 未登录"的假后端：健康检查 503，面板状态要求登录。 */
function stubOfflineBackend(): void {
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
    const url = typeof input === 'string'
      ? input
      : input instanceof URL
        ? input.pathname
        : input.url
    if (url.endsWith('/health')) {
      return new Response(JSON.stringify({ detail: 'boom' }), { status: 503 })
    }
    if (url.endsWith('/panel/status')) {
      return new Response(JSON.stringify({
        ok: true,
        panel_password_required: true,
        authenticated: false,
      }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      })
    }
    return new Response('{}', { status: 200 })
  }))
}

describe('app 冒烟', () => {
  beforeEach(() => {
    vi.unstubAllGlobals()
  })

  it('无后端时仍能挂载，未认证跳转到登录页并给出离线提示', async () => {
    stubOfflineBackend()
    const queryClient = new QueryClient({
      defaultOptions: {
        queries: { retry: false },
      },
    })

    // 先装好 pinia/router 再导航：守卫内部要用 useAuthStore()
    const wrapper = mount(App, {
      global: {
        plugins: [
          createPinia(),
          router,
          [
            VueQueryPlugin,
            { queryClient },
          ],
        ],
      },
    })
    await router.push('/accounts')
    await flushPromises()
    await flushPromises()

    // 未认证访问受保护路由会被守卫送到登录页
    expect(router.currentRoute.value.name).toBe('login')

    // 断连判定要求连续 2 次失败：首次由挂载时的探活给出，这里再手动触发一次
    await useHealthMonitor().retryNow()
    await flushPromises()

    const text = wrapper.text()
    // 独立登录页不渲染后台侧栏，只展示品牌、只读 admin 账号与密码框
    expect(text).toContain('muxpool2api')
    expect(text).toContain('管理控制台')
    expect(text).not.toContain('账号池')
    expect(wrapper.find('input[name="username"]').attributes('value')).toBe('admin')
    expect(wrapper.find('input[type="password"]').exists()).toBe(true)
    // 健康检查连续 2 次失败后状态机标记为离线
    expect(useHealthMonitor().isOffline.value).toBe(true)

    wrapper.unmount()
    queryClient.clear()
  })
})
