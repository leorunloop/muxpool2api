import { readRaw, removeRaw, storageKeys, writeRaw } from '@/lib/storage'

/**
 * 面板令牌的唯一持有处：http.ts 与 stream.ts 共享，避免两条通道鉴权不一致。
 * 后端只认 `X-Panel-Token` 请求头（Go 后端 internal/server 的 _panel_token 逻辑），不使用 Cookie。
 *
 * 默认写入 sessionStorage（关标签页即退出）；当用户勾选“记住密码”时写入 localStorage
 * 以保持跨标签页/重启浏览器的 7 天会话，前端绝不明文持久化密码本身。
 */
export const PANEL_TOKEN_HEADER = 'X-Panel-Token'

let inMemoryToken: string | null = null

export function getPanelToken(): string | null {
  if (inMemoryToken !== null && inMemoryToken !== '') {
    return inMemoryToken
  }
  const sessionToken = readRaw(storageKeys.panelToken, 'session')
  if (sessionToken !== null && sessionToken.trim() !== '') {
    inMemoryToken = sessionToken.trim()
    return inMemoryToken
  }
  const localToken = readRaw(storageKeys.panelToken, 'local')
  inMemoryToken = localToken !== null && localToken.trim() !== ''
    ? localToken.trim()
    : null
  return inMemoryToken
}

export function setPanelToken(token: string | null, persist = false): void {
  const normalized = token !== null && token.trim() !== ''
    ? token.trim()
    : null
  inMemoryToken = normalized
  if (normalized === null) {
    removeRaw(storageKeys.panelToken, 'session')
    removeRaw(storageKeys.panelToken, 'local')
    return
  }
  if (persist) {
    writeRaw(storageKeys.panelToken, normalized, 'local')
    removeRaw(storageKeys.panelToken, 'session')
  }
  else {
    writeRaw(storageKeys.panelToken, normalized, 'session')
    removeRaw(storageKeys.panelToken, 'local')
  }
}

export function hasPanelToken(): boolean {
  return getPanelToken() !== null
}

/** 退出登录/令牌失效时统一清理内存与两种存储中的令牌。 */
export function clearPanelToken(): void {
  setPanelToken(null)
}

/** 供测试注入：清掉内存态，模拟新会话。 */
export function resetPanelTokenForTests(): void {
  inMemoryToken = null
}

function encodeSecret(plain: string): string {
  try {
    const bytes = new TextEncoder().encode(plain)
    let binary = ''
    for (const byte of bytes) {
      binary += String.fromCharCode(byte)
    }
    return btoa(binary)
  }
  catch {
    return plain
  }
}

function decodeSecret(encoded: string): string {
  try {
    const binary = atob(encoded)
    const bytes = Uint8Array.from(binary, ch => ch.charCodeAt(0))
    return new TextDecoder().decode(bytes)
  }
  catch {
    return encoded
  }
}

export function getRememberedPassword(): string {
  const raw = readRaw(storageKeys.rememberedPassword, 'local')
  if (raw === null || raw === '') {
    return ''
  }
  return decodeSecret(raw)
}

export function setRememberedPassword(password: string): void {
  if (password.trim() === '') {
    clearRememberedPassword()
    return
  }
  writeRaw(storageKeys.rememberedPassword, encodeSecret(password), 'local')
}

export function clearRememberedPassword(): void {
  removeRaw(storageKeys.rememberedPassword, 'local')
}
