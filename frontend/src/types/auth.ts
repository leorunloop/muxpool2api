/** GET /panel/status（无需令牌，看板用它决定是否显示登录页）。 */
export interface PanelStatus {
  panel_password_required: boolean
  panel_password_is_default: boolean
  authenticated: boolean
  crypto_ok: boolean
  crypto_error?: string
  api_key_set?: boolean
}

/** POST /panel/login 与 POST /panel/password 的响应。 */
export interface PanelLoginResult {
  ok: boolean
  token: string
  using_default_password: boolean
}

export interface PanelOkResult {
  ok: boolean
}
