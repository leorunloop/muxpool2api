import type { PanelLoginResult, PanelOkResult, PanelStatus } from '@/types/auth'
import { endpoints } from './endpoints'
import { apiGet, apiPost } from './http'

/** GET /panel/status：无需令牌，用于决定是否显示登录页。 */
export async function fetchPanelStatus(): Promise<PanelStatus> {
  return apiGet<PanelStatus>(endpoints.panel.status)
}

/** POST /panel/login：后端返回 `{ok, token, using_default_password}`，令牌走请求头。 */
export async function loginPanel(password: string): Promise<PanelLoginResult> {
  return apiPost<PanelLoginResult>(endpoints.panel.login, { password })
}

export async function logoutPanel(): Promise<PanelOkResult> {
  return apiPost<PanelOkResult>(endpoints.panel.logout, {})
}

export async function changePanelPassword(current: string, next: string): Promise<PanelLoginResult> {
  return apiPost<PanelLoginResult>(endpoints.panel.password, { current, new: next })
}
