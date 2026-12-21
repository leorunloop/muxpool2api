import { useColorMode } from '@vueuse/core'
import { defineStore } from 'pinia'
import { computed, ref, watchEffect } from 'vue'
import { prefixedKey, readRaw, storageKeys, writeRaw } from '@/lib/storage'

export type ColorMode = 'light' | 'dark' | 'auto'
export type RealmFilter = 'all' | string

/**
 * 应用级 UI 状态：侧栏折叠、主题、realm 过滤。
 *
 * 主题交给 @vueuse/core 的 useColorMode：
 * - 存储键与 index.html 的防闪烁内联脚本共用 `muxpool2api:color-mode`；
 * - `emitAuto: true` 让读写值保持 `auto | light | dark` 原样，而不是被解析成 light/dark；
 * - auto 模式下系统切换深浅色时，内部的 usePreferredDark 会驱动 `state` 与 html.dark 类实时变化，
 *   不再需要手写 matchMedia 监听，也不再依赖一次性求值的 prefersDark()。
 */
export const useAppStore = defineStore('app', () => {
  const sidebarCollapsed = ref(readRaw(storageKeys.sidebarCollapsed) === 'collapsed')
  const realmFilter = ref<RealmFilter>('all')

  const colorMode = useColorMode({
    storageKey: prefixedKey(storageKeys.colorMode),
    emitAuto: true,
    initialValue: 'auto',
  })

  /** 系统偏好（light / dark），随媒体查询实时变化。 */
  const system = computed<'light' | 'dark'>(() => colorMode.system.value)

  /** 实际生效的深浅色：auto 时跟随系统。 */
  const isDark = computed(() => colorMode.state.value === 'dark')

  // colorScheme 不归 useColorMode 管，单独同步，保持与内联脚本一致
  watchEffect(() => {
    if (typeof document === 'undefined') {
      return
    }
    document.documentElement.style.colorScheme = isDark.value ? 'dark' : 'light'
  })

  function setSidebarCollapsed(collapsed: boolean): void {
    sidebarCollapsed.value = collapsed
    writeRaw(storageKeys.sidebarCollapsed, collapsed ? 'collapsed' : 'expanded')
  }

  function toggleSidebar(): void {
    setSidebarCollapsed(!sidebarCollapsed.value)
  }

  function setColorMode(mode: ColorMode): void {
    colorMode.value = mode
  }

  function cycleColorMode(): void {
    const order: ColorMode[] = ['light', 'dark', 'auto']
    const current = colorMode.value
    const index = order.indexOf(current)
    setColorMode(order[(index + 1) % order.length] ?? 'auto')
  }

  function setRealmFilter(realm: RealmFilter): void {
    realmFilter.value = realm
  }

  /** 挂载前调用一次：把持久化主题应用到 html，避免首帧闪白。 */
  function init(): void {
    if (typeof document === 'undefined') {
      return
    }
    document.documentElement.classList.toggle('dark', isDark.value)
    document.documentElement.style.colorScheme = isDark.value ? 'dark' : 'light'
  }

  return {
    sidebarCollapsed,
    colorMode,
    system,
    realmFilter,
    isDark,
    setSidebarCollapsed,
    toggleSidebar,
    setColorMode,
    cycleColorMode,
    setRealmFilter,
    init,
  }
})
