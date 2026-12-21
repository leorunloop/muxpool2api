<script setup lang="ts">
import { computed } from 'vue'
import { useRoute } from 'vue-router'
import { Toaster } from 'vue-sonner'
import ConfirmDialog from '@/components/common/confirm-dialog/index.vue'
import AppShell from '@/components/layout/app-shell/index.vue'
import { initHealthMonitor } from '@/composables/useHealthMonitor'
import { useAuthStore } from '@/stores/auth'

const route = useRoute()
const isStandalone = computed(() => Boolean(route.meta.standalone))

// 探活状态机只在这里挂一次：其余组件调 useHealthMonitor() 只读，不重复计数/弹窗
initHealthMonitor()

// 首屏并行拿面板状态：决定是否需要登录或直接可用
const auth = useAuthStore()
void auth.ensureStatus()
</script>

<template>
  <RouterView v-if="isStandalone" />
  <AppShell v-else />
  <ConfirmDialog />
  <Toaster position="top-right" :duration="3000" close-button />
</template>
