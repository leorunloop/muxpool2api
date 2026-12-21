import type { Ref } from 'vue'
import { defineStore } from 'pinia'
import { computed, ref, shallowRef } from 'vue'

export interface TopbarActions {
  /** 例如「实时 · 5s」 */
  syncLabel?: string
  /** 页面级来源/状态胶囊，优先于 syncLabel 渲染 */
  statusText?: string
  statusTone?: 'live' | 'fallback' | 'muted'
  /** 顶栏刷新按钮的行为；不注册时只显示状态文字 */
  refresh?: () => void | Promise<void>
  /** 刷新按钮文案，默认「刷新」 */
  refreshLabel?: string
  /** 刷新期间禁用按钮并转图标 */
  busy?: Ref<boolean>
  /** 刷新按钮左侧的附加动作（页面自己决定文案与行为，顶栏不按路由硬编码） */
  extraAction?: { label: string, onClick: () => void }
}

/**
 * 页面级顶栏操作的注入口。
 *
 * 只允许当前路由的页面在挂载时写入、卸载时清空；顶栏永远只渲染这份注册，
 * 不按路由硬编码按钮，避免「总览能用、其它页也去点」的错配。
 */
export const useTopbarStore = defineStore('topbar', () => {
  const syncLabel = ref('')
  const statusText = ref('')
  const statusTone = ref<'live' | 'fallback' | 'muted'>('live')
  const refreshLabel = ref('刷新')
  const manualBusy = ref(false)
  const externalBusy = shallowRef<(() => boolean) | null>(null)
  const hasActions = ref(false)
  const refreshHandler = shallowRef<(() => void | Promise<void>) | null>(null)
  const extraAction = shallowRef<{ label: string, onClick: () => void } | null>(null)

  const busy = computed(() => manualBusy.value || externalBusy.value?.() === true)

  function setActions(actions: TopbarActions): void {
    syncLabel.value = actions.syncLabel ?? ''
    statusText.value = actions.statusText ?? ''
    statusTone.value = actions.statusTone ?? 'live'
    refreshLabel.value = actions.refreshLabel ?? '刷新'
    refreshHandler.value = actions.refresh ?? null
    extraAction.value = actions.extraAction ?? null
    hasActions.value = refreshHandler.value !== null || extraAction.value !== null || syncLabel.value !== '' || statusText.value !== ''
    const source = actions.busy ?? null
    externalBusy.value = source
      ? () => source.value === true
      : null
    manualBusy.value = false
  }

  function setBusy(value: boolean): void {
    manualBusy.value = value
  }

  function clearActions(): void {
    syncLabel.value = ''
    statusText.value = ''
    statusTone.value = 'live'
    refreshLabel.value = '刷新'
    refreshHandler.value = null
    extraAction.value = null
    hasActions.value = false
    externalBusy.value = null
    manualBusy.value = false
  }

  return {
    syncLabel,
    statusText,
    statusTone,
    refreshLabel,
    busy,
    hasActions,
    refreshHandler,
    extraAction,
    setActions,
    setBusy,
    clearActions,
  }
})
