import { ref } from 'vue'
import { toast } from 'vue-sonner'
import { changePanelPassword, loginPanel, logoutPanel } from '@/api/auth'
import { ApiError } from '@/api/errors'
import { resetUnauthorizedGuard } from '@/api/http'
import { queryClient } from '@/api/queryClient'
import { clearRememberedPassword, setRememberedPassword } from '@/api/session'
import { readRaw, storageKeys } from '@/lib/storage'
import router from '@/router'
import { useAuthStore } from '@/stores/auth'

const busy = ref(false)
const errorMessage = ref('')
const usingDefaultPassword = ref(false)

function formatAuthError(error: unknown, fallback: string): string {
  if (!(error instanceof ApiError)) {
    return fallback
  }
  const msg = error.message.trim()
  if (/invalid panel password/i.test(msg)) {
    return '面板密码错误，请重试'
  }
  if (/panel password required/i.test(msg)) {
    return '请输入面板密码'
  }
  return msg || fallback
}

/**
 * 面板登录/改密/退登状态：全站统一使用独立 /login 页面，不再叠全局弹窗。
 */
export function useAuthDialog() {
  const auth = useAuthStore()

  function clearError(): void {
    errorMessage.value = ''
  }

  async function submitLogin(password: string, remember = false): Promise<boolean> {
    if (busy.value || password.trim() === '') {
      return false
    }
    busy.value = true
    errorMessage.value = ''
    try {
      const result = await loginPanel(password)
      auth.applyLogin(result, remember)
      if (remember) {
        setRememberedPassword(password)
      }
      else {
        clearRememberedPassword()
      }
      usingDefaultPassword.value = result.using_default_password
      resetUnauthorizedGuard()
      // 登录后把所有失效的查询统一重取，避免手工逐个 refetch
      await queryClient.invalidateQueries()
      return true
    }
    catch (error) {
      errorMessage.value = formatAuthError(error, '登录失败')
      return false
    }
    finally {
      busy.value = false
    }
  }

  async function changePassword(current: string, next: string): Promise<boolean> {
    busy.value = true
    try {
      const result = await changePanelPassword(current, next)
      auth.applyLogin(result)
      if (readRaw(storageKeys.rememberLogin, 'local') === '1') {
        setRememberedPassword(next)
      }
      usingDefaultPassword.value = false
      toast.success('面板密码已更新')
      return true
    }
    catch (error) {
      toast.error(formatAuthError(error, '修改失败'))
      return false
    }
    finally {
      busy.value = false
    }
  }

  async function signOut(): Promise<void> {
    try {
      await logoutPanel()
    }
    catch {
      // 令牌已失效时后端也会 401，本地清理照旧执行
    }
    auth.clear()
    clearError()
    queryClient.clear()
    resetUnauthorizedGuard()
    toast.success('已退出登录')
    if (router.currentRoute.value.name !== 'login') {
      await router.replace({ name: 'login' })
    }
  }

  return {
    busy,
    errorMessage,
    usingDefaultPassword,
    clearError,
    submitLogin,
    changePassword,
    signOut,
  }
}
