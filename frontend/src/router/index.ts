import { createRouter, createWebHashHistory } from 'vue-router'
import { useAuthStore } from '@/stores/auth'
import { routes } from './routes'

export const router = createRouter({
  // Hash 模式：面板可挂在 /next/ 子路径下，无需服务端 rewrite
  history: createWebHashHistory(),
  routes,
  scrollBehavior: () => ({ top: 0 }),
})

/**
 * 前置守卫：
 * - 已登录访问 /login 时直接跳回目标页或总览；
 * - 面板密码开启且本地无令牌时跳独立登录页并带 redirect；
 * - 令牌存在但已被后端判定失效的情况交给 401 拦截器清状态并跳 /login。
 */
router.beforeEach(async (to) => {
  const auth = useAuthStore()
  if (to.name === 'login') {
    await auth.ensureStatus()
    if (auth.isAuthenticated) {
      const redirect = typeof to.query.redirect === 'string'
        && to.query.redirect.startsWith('/')
        && !to.query.redirect.startsWith('/login')
        ? to.query.redirect
        : '/overview'
      return redirect
    }
    return true
  }
  if (to.meta.public) {
    return true
  }
  await auth.ensureStatus()
  if (auth.isAuthenticated) {
    return true
  }
  return {
    name: 'login',
    query: { redirect: to.fullPath },
  }
})

export default router
