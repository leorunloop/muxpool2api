import type { PanelLoginResult, PanelStatus } from '@/types/auth'
import { defineStore } from 'pinia'
import { computed, ref } from 'vue'
import { fetchPanelStatus } from '@/api/auth'
import { clearPanelToken, getPanelToken, setPanelToken } from '@/api/session'

/**
 * 面板鉴权状态。令牌只存 sessionStorage（见 api/session.ts），
 * 因此“关掉标签页即退出”是预期行为，与后端 7 天会话的宽松期不冲突。
 */
export const useAuthStore = defineStore('auth', () => {
  const token = ref<string | null>(getPanelToken())
  const status = ref<PanelStatus | null>(null)
  const statusLoaded = ref(false)
  const loadingStatus = ref(false)
  const statusError = ref<string | null>(null)

  const panelRequired = computed(() => status.value?.panel_password_required ?? true)
  const usingDefaultPassword = computed(() => status.value?.panel_password_is_default ?? false)
  const isAuthenticated = computed(() => !panelRequired.value || token.value !== null)

  async function ensureStatus(force = false): Promise<PanelStatus | null> {
    if (statusLoaded.value && !force) {
      return status.value
    }
    if (loadingStatus.value) {
      return status.value
    }
    loadingStatus.value = true
    statusError.value = null
    try {
      const next = await fetchPanelStatus()
      status.value = next
      statusLoaded.value = true
      // 服务端说当前令牌已失效（重启后内存会话丢失）时，立刻清掉本地残留
      if (next.panel_password_required && !next.authenticated) {
        clearPanelToken()
        token.value = null
      }
      return next
    }
    catch (error) {
      statusError.value = error instanceof Error
        ? error.message
        : '获取面板状态失败'
      return null
    }
    finally {
      loadingStatus.value = false
    }
  }

  function applyLogin(result: PanelLoginResult, persist?: boolean): void {
    if (persist === undefined) {
      setPanelToken(result.token)
    }
    else {
      setPanelToken(result.token, persist)
    }
    token.value = result.token
    if (status.value) {
      status.value = {
        ...status.value,
        authenticated: true,
        panel_password_is_default: result.using_default_password,
      }
    }
  }

  function clear(): void {
    clearPanelToken()
    token.value = null
    if (status.value) {
      status.value = { ...status.value, authenticated: false }
    }
  }

  return {
    token,
    status,
    statusLoaded,
    loadingStatus,
    statusError,
    panelRequired,
    usingDefaultPassword,
    isAuthenticated,
    ensureStatus,
    applyLogin,
    clear,
  }
})
