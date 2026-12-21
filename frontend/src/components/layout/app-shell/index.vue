<script setup lang="ts">
import { computed, defineAsyncComponent } from 'vue'
import { useRoute } from 'vue-router'
import ErrorBoundary from '@/components/common/error-boundary/index.vue'
import AppSidebar from '@/components/layout/app-sidebar/index.vue'
import AppTopbar from '@/components/layout/app-topbar/index.vue'
import { useHealthMonitor } from '@/composables/useHealthMonitor'

// 断连横幅带 motion-v，只在真正断连时加载
const ConnectionBanner = defineAsyncComponent(() => import('@/components/layout/connection-banner/index.vue'))
const { isOffline } = useHealthMonitor()

const route = useRoute()

/**
 * 总览是唯一「一屏锁高、卡片内各自滚动」的页面：它自己撑满 main，
 * 其它页面保留自然滚动与内边距。用路由显式判定，比 :has() 猜测稳。
 */
const isLockedScreen = computed(() => Boolean(route.meta.lockedScreen))

/**
 * 路由切换的克制动效：4px 位移 + 0.16s 淡入淡出，只为“换页了”提供方向感。
 * 系统开启“减弱动态效果”时退化为硬切（initial: false + 0 时长），不做任何位移。
 */
</script>

<template>
  <div class="flex h-dvh w-full overflow-hidden bg-[var(--bg-canvas)] text-[var(--text-primary)]">
    <AppSidebar />
    <div class="flex h-full min-w-0 flex-1 flex-col">
      <AppTopbar />
      <ConnectionBanner v-if="isOffline" />
      <main
        class="min-h-0 flex-1"
        :class="isLockedScreen ? 'overflow-hidden' : 'overflow-y-auto p-4 lg:p-6'"
      >
        <ErrorBoundary>
          <RouterView v-slot="{ Component, route: current }">
            <Transition name="page" mode="out-in">
              <component :is="Component" :key="current.path" />
            </Transition>
          </RouterView>
        </ErrorBoundary>
      </main>
    </div>
  </div>
</template>

<style>
/* 4px 位移 + 0.16s 淡入：用原生 Transition，避免把 motion-v 拖进首屏 */
.page-enter-active,
.page-leave-active {
  transition: opacity 0.16s ease-out, transform 0.16s ease-out;
}
.page-enter-from {
  opacity: 0;
  transform: translateY(4px);
}
.page-leave-to {
  opacity: 0;
  transform: translateY(-4px);
}
@media (prefers-reduced-motion: reduce) {
  .page-enter-active,
  .page-leave-active {
    transition: none;
  }
  .page-enter-from,
  .page-leave-to {
    transform: none;
  }
}
</style>
