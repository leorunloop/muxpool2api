<script setup lang="ts">
import { usePreferredReducedMotion } from '@vueuse/core'
import { WifiOff } from 'lucide-vue-next'
import { AnimatePresence, Motion } from 'motion-v'
import { computed } from 'vue'
import Button from '@/components/ui/button/index.vue'
import { useHealthMonitor } from '@/composables/useHealthMonitor'

const { isOffline, consecutiveFailures, retryNow, isChecking } = useHealthMonitor()

const reduceMotion = usePreferredReducedMotion()

/** 横幅进出场：高度展开 + 淡入，0.16s；减弱动态效果时直接显隐。 */
const bannerMotion = computed(() => {
  if (reduceMotion.value === 'reduce') {
    return {
      initial: { opacity: 0 },
      animate: { opacity: 1 },
      exit: { opacity: 0 },
      transition: { duration: 0 },
    }
  }
  return {
    initial: { height: 0, opacity: 0 },
    animate: { height: 'auto', opacity: 1 },
    exit: { height: 0, opacity: 0 },
    transition: { duration: 0.16, ease: 'easeOut' as const },
  }
})
</script>

<template>
  <AnimatePresence :initial="false">
    <Motion
      v-if="isOffline"
      key="connection-banner"
      class="overflow-hidden"
      :initial="bannerMotion.initial"
      :animate="bannerMotion.animate"
      :exit="bannerMotion.exit"
      :transition="bannerMotion.transition"
    >
      <div
        class="flex flex-wrap items-center gap-2 border-b border-destructive/30 bg-destructive/10 px-4 py-2 text-xs text-destructive"
        role="status"
        aria-live="polite"
      >
        <WifiOff class="size-4 shrink-0" aria-hidden="true" />
        <span class="font-medium">后端连接中断</span>
        <span class="text-destructive/80">已连续 {{ consecutiveFailures }} 次探测失败，页面数据可能不是最新。</span>
        <Button size="sm" variant="outline" class="ml-auto" :disabled="isChecking" @click="retryNow">
          {{ isChecking ? '重试中…' : '立即重试' }}
        </Button>
      </div>
    </Motion>
  </AnimatePresence>
</template>
