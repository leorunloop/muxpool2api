/** 统一本地存储前缀，禁止业务层裸写 localStorage / sessionStorage。 */
const PREFIX = 'muxpool2api:'

export const storageKeys = {
  colorMode: 'color-mode',
  sidebarCollapsed: 'sidebar-collapsed',
  panelToken: 'panel-token',
  rememberLogin: 'remember-login',
  rememberedPassword: 'remembered-password',
  lastRoute: 'last-route',
} as const

export type StorageKey = typeof storageKeys[keyof typeof storageKeys]

/** 存储介质：业务代码只能通过封装层选择，禁止直接触摸 Storage 对象。 */
export type StorageScope = 'local' | 'session'

export function prefixedKey(key: string): string {
  return key.startsWith(PREFIX)
    ? key
    : PREFIX + key
}

function access(storage: StorageScope): Storage | null {
  try {
    return storage === 'local'
      ? window.localStorage
      : window.sessionStorage
  }
  catch {
    // 隐私模式或禁用存储：退化为不持久化，绝不抛错打断渲染
    return null
  }
}

export function readRaw(key: string, storage: StorageScope = 'local'): string | null {
  return access(storage)?.getItem(prefixedKey(key)) ?? null
}

export function writeRaw(key: string, value: string, storage: StorageScope = 'local'): void {
  access(storage)?.setItem(prefixedKey(key), value)
}

export function removeRaw(key: string, storage: StorageScope = 'local'): void {
  access(storage)?.removeItem(prefixedKey(key))
}

export function readJson<T>(key: string, fallback: T, storage: StorageScope = 'local'): T {
  const raw = readRaw(key, storage)
  if (raw === null) {
    return fallback
  }
  try {
    return JSON.parse(raw) as T
  }
  catch {
    return fallback
  }
}

export function writeJson(key: string, value: unknown, storage: StorageScope = 'local'): void {
  try {
    writeRaw(key, JSON.stringify(value), storage)
  }
  catch {
    // 循环引用等不可序列化值：静默放弃持久化
  }
}
