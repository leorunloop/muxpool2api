<script setup lang="ts">
import { Check, Code2, LogOut, Moon, Power, RefreshCw, Sun } from 'lucide-vue-next'
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useRoute } from 'vue-router'
import { toast } from 'vue-sonner'
import { shutdownGateway } from '@/api/modules/settings'
import { confirm } from '@/components/common/confirm-dialog/useConfirm'
import { useAuthDialog } from '@/composables/useAuthDialog'
import { navEntryFor } from '@/lib/navigation'
import { useAppStore } from '@/stores/app'
import { useTopbarStore } from '@/stores/topbar'

const route = useRoute()
const app = useAppStore()
const topbar = useTopbarStore()
const { signOut } = useAuthDialog()
const signingOut = ref(false)
const shuttingDown = ref(false)
const justSynced = ref(false)
let syncedTimer: ReturnType<typeof setTimeout> | null = null

const entry = computed(() => navEntryFor(route.path))
const title = computed(() => entry.value?.label ?? String(route.meta.title ?? 'muxpool2api'))
const Icon = computed(() => entry.value?.icon)

function clearSyncedState(): void {
  if (syncedTimer !== null) {
    clearTimeout(syncedTimer)
    syncedTimer = null
  }
  justSynced.value = false
}

// 路由切换即清空上一页注册的按钮，避免顶栏残留
watch(() => route.path, () => {
  clearSyncedState()
  topbar.clearActions()
})

onBeforeUnmount(clearSyncedState)

const busy = computed(() => topbar.busy)
const statusDotStyle = computed(() => {
  if (topbar.statusTone === 'fallback') {
    return { background: 'var(--amber)' }
  }
  if (topbar.statusTone === 'muted') {
    return {
      background: 'transparent',
      border: '1.5px solid var(--dot-ring)',
    }
  }
  return { background: 'var(--emerald)' }
})

const MIN_REFRESH_SPIN_MS = 380
const SYNCED_BADGE_MS = 1400

async function onRefresh(): Promise<void> {
  const handler = topbar.refreshHandler
  if (!handler || busy.value) {
    return
  }
  clearSyncedState()
  topbar.setBusy(true)
  const startedAt = Date.now()
  let succeeded = false
  try {
    await handler()
    succeeded = true
  }
  catch (error) {
    toast.error(error instanceof Error
      ? error.message
      : '刷新失败')
  }
  finally {
    const remaining = MIN_REFRESH_SPIN_MS - (Date.now() - startedAt)
    if (remaining > 0) {
      await new Promise(resolve => setTimeout(resolve, remaining))
    }
    topbar.setBusy(false)
    if (succeeded) {
      justSynced.value = true
      syncedTimer = setTimeout(() => {
        justSynced.value = false
        syncedTimer = null
      }, SYNCED_BADGE_MS)
    }
  }
}

function toggleTheme(): void {
  app.setColorMode(app.isDark ? 'light' : 'dark')
}

async function onSignOut(): Promise<void> {
  if (signingOut.value) {
    return
  }
  signingOut.value = true
  try {
    await signOut()
  }
  finally {
    signingOut.value = false
  }
}

async function onShutdown(): Promise<void> {
  if (shuttingDown.value) {
    return
  }
  const ok = await confirm({
    title: '确认关闭网关服务？',
    description: '关闭后本地代理端口会立即释放，需要重新运行启动脚本才能恢复服务。',
    danger: true,
    confirmText: '关闭服务',
  })
  if (!ok) {
    return
  }
  shuttingDown.value = true
  try {
    await shutdownGateway()
    toast.success('已发送关闭指令，网关服务正在退出')
  }
  catch (error) {
    toast.error(error instanceof Error
      ? error.message
      : '关闭服务失败')
  }
  finally {
    shuttingDown.value = false
  }
}
</script>

<template>
  <header class="relative z-30 flex h-[52px] shrink-0 items-center justify-between gap-4 border-b border-[var(--border-default)] bg-[var(--bg-surface)] px-6 max-[860px]:px-4">
    <div class="flex min-w-0 items-center gap-2.5">
      <span class="grid h-[28px] w-[28px] shrink-0 place-items-center rounded-md border border-[var(--border-default)] bg-[var(--bg-badge)] text-[var(--icon-badge)]">
        <component :is="Icon" :size="14" :stroke-width="1.75" />
      </span>
      <h1 class="truncate text-[16px] font-semibold leading-none tracking-[-0.02em] text-[var(--text-strong)]">
        {{ title }}
      </h1>
    </div>

    <div class="flex shrink-0 items-center gap-2.5">
      <slot name="actions" />
      <template v-if="topbar.hasActions">
        <span
          v-if="topbar.statusText"
          class="hidden h-[28px] items-center gap-1.5 rounded-full border border-[var(--border-default)] bg-[var(--bg-subtle)] px-2.5 text-[12px] text-[var(--text-secondary)] sm:inline-flex"
        >
          <span class="mp-dot shrink-0" :style="statusDotStyle" />
          {{ topbar.statusText }}
        </span>
        <span v-else-if="topbar.syncLabel" class="hidden items-center gap-1.5 text-[12px] text-[var(--text-faint)] sm:inline-flex">
          <span class="mp-dot" :class="{ 'topbar-dot-pulse': busy }" style="background: var(--emerald)" />
          {{ topbar.syncLabel }}
        </span>
        <button v-if="topbar.extraAction" type="button" class="mp-btn mp-btn-sm" @click="topbar.extraAction.onClick()">
          <Code2 :size="13" :stroke-width="1.9" />
          {{ topbar.extraAction.label }}
        </button>
        <button
          v-if="topbar.refreshHandler"
          type="button"
          class="mp-btn mp-btn-sm topbar-refresh-btn"
          :class="{ 'is-syncing': busy, 'is-synced': justSynced }"
          :aria-busy="busy"
          @click="onRefresh"
        >
          <Check v-if="justSynced && !busy" :size="13" :stroke-width="2.2" class="text-[var(--emerald)]" />
          <RefreshCw v-else :size="13" :stroke-width="1.9" :class="busy ? 'mp-spin' : ''" />
          <span>{{ busy ? '同步中' : justSynced ? '已同步' : topbar.refreshLabel }}</span>
        </button>
      </template>
      <button
        type="button"
        class="mp-btn mp-btn-sm"
        :title="app.isDark ? '切换为浅色主题' : '切换为深色主题'"
        :aria-label="app.isDark ? '切换为浅色主题' : '切换为深色主题'"
        @click="toggleTheme"
      >
        <component :is="app.isDark ? Sun : Moon" :size="13" :stroke-width="1.9" />
      </button>
      <button
        type="button"
        class="mp-btn mp-btn-sm"
        title="退出登录"
        aria-label="退出登录"
        :disabled="signingOut"
        @click="onSignOut"
      >
        <LogOut :size="13" :stroke-width="1.9" />
      </button>
      <button
        type="button"
        class="mp-btn mp-btn-sm"
        title="关闭网关服务"
        aria-label="关闭网关服务"
        :disabled="shuttingDown"
        @click="onShutdown"
      >
        <Power :size="13" :stroke-width="1.9" />
      </button>
      <slot />
    </div>

    <!-- 全局顶栏 2px 极细流光进度条：零遮挡、不锁交互，刷新完成平滑淡出 -->
    <div
      class="topbar-progress"
      :class="{ 'is-active': busy, 'is-done': justSynced && !busy }"
      aria-hidden="true"
    >
      <span class="topbar-progress-bar" />
    </div>
  </header>
</template>

<style scoped>
.topbar-refresh-btn {
  min-width: 72px;
  justify-content: center;
  transition: background-color 0.15s ease, border-color 0.15s ease, color 0.15s ease;
}

.topbar-refresh-btn.is-syncing {
  cursor: wait;
  background: var(--bg-subtle);
  border-color: var(--border-strong);
  color: var(--text-primary);
}

.topbar-refresh-btn.is-synced {
  border-color: color-mix(in srgb, var(--emerald) 38%, var(--border-default));
  color: var(--text-strong);
}

.topbar-dot-pulse {
  animation: topbar-pulse 1.1s ease-in-out infinite;
}

.topbar-progress {
  position: absolute;
  left: 0;
  right: 0;
  bottom: -1px;
  height: 1px;
  overflow: hidden;
  pointer-events: none;
  opacity: 0;
  transition: opacity 0.25s ease;
}

.topbar-progress.is-active {
  opacity: 1;
}

.topbar-progress.is-done {
  opacity: 0;
  transition: opacity 0.4s ease 0.12s;
}

.topbar-progress-bar {
  position: absolute;
  inset: 0 auto 0 0;
  width: 28%;
  background: linear-gradient(
    90deg,
    transparent 0%,
    color-mix(in srgb, var(--emerald) 70%, transparent) 55%,
    var(--emerald) 100%
  );
  transform: translateX(-100%);
}

.topbar-progress.is-active .topbar-progress-bar {
  animation: topbar-indeterminate 1.25s cubic-bezier(0.4, 0, 0.2, 1) infinite;
}

.topbar-progress.is-done .topbar-progress-bar {
  width: 100%;
  background: var(--emerald);
  transform: translateX(0);
  transition: width 0.18s ease-out;
}

@keyframes topbar-indeterminate {
  0% {
    transform: translateX(-110%);
  }
  100% {
    transform: translateX(310%);
  }
}

@keyframes topbar-pulse {
  0%, 100% {
    opacity: 1;
    transform: scale(1);
  }
  50% {
    opacity: 0.4;
    transform: scale(0.85);
  }
}
</style>
