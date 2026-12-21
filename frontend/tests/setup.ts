import { afterEach, beforeEach, vi } from 'vitest'
import { resetErrorToastSuppressor } from '@/api/errorNotifier'
import { setUnauthorizedHandler } from '@/api/http'
import { queryClient } from '@/api/queryClient'
import { clearPanelToken, resetPanelTokenForTests } from '@/api/session'
import { resetHealthMonitorForTests } from '@/composables/useHealthMonitor'

// jsdom 未实现 scrollTo，路由 scrollBehavior 与虚拟滚动容器会用到
window.scrollTo = vi.fn()
if (typeof Element.prototype.scrollTo !== 'function') {
  Element.prototype.scrollTo = vi.fn()
}

// jsdom 缺这两个 API，reka-ui / vue-query 的组件测试会用到
if (typeof window.matchMedia !== 'function') {
  window.matchMedia = vi.fn().mockImplementation((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener: vi.fn(),
    removeEventListener: vi.fn(),
    addListener: vi.fn(),
    removeListener: vi.fn(),
    dispatchEvent: vi.fn(),
  }))
}

if (typeof globalThis.ResizeObserver !== 'function') {
  globalThis.ResizeObserver = class {
    observe(): void {}
    unobserve(): void {}
    disconnect(): void {}
  }
}

beforeEach(() => {
  window.localStorage.clear()
  window.sessionStorage.clear()
  clearPanelToken()
  resetPanelTokenForTests()
  resetHealthMonitorForTests()
  setUnauthorizedHandler(null)
  resetErrorToastSuppressor()
})

afterEach(() => {
  queryClient.clear()
  vi.restoreAllMocks()
})
