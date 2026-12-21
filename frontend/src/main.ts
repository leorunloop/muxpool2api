import type { ApiError } from './api/errors'
import { VueQueryPlugin } from '@tanstack/vue-query'
import { createPinia } from 'pinia'
import { createApp } from 'vue'
import { setUnauthorizedHandler } from './api/http'
import { queryClient } from './api/queryClient'
import App from './app/index.vue'
import { useAuthDialog } from './composables/useAuthDialog'
import router from './router'
import { useAppStore } from './stores/app'
import { useAuthStore } from './stores/auth'
import 'vue-sonner/style.css'
import './styles/main.css'

const app = createApp(App)
const pinia = createPinia()

app.use(pinia)
app.use(router)
app.use(VueQueryPlugin, { queryClient })

// 主题必须在挂载前落地，避免首帧闪白（index.html 的内联脚本已先做一次）
useAppStore(pinia).init()

/**
 * 401 的唯一出口：axios 与 SSE 两条通道都汇到 http.ts 的 notifyUnauthorized，
 * 统一清掉本地失效凭证并跳转到独立登录页，不再叠加全局弹窗。
 */
setUnauthorizedHandler((_error: ApiError) => {
  const auth = useAuthStore(pinia)
  const { clearError } = useAuthDialog()
  auth.clear()
  clearError()
  const current = router.currentRoute.value
  if (current.name === 'login') {
    return
  }
  const redirect = current.fullPath && !current.fullPath.startsWith('/login')
    ? current.fullPath
    : undefined
  void router.replace({
    name: 'login',
    query: redirect !== undefined
      ? { redirect }
      : undefined,
  })
})

app.mount('#app')
