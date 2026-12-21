<script setup lang="ts">
import type { NormalizedAccount } from '@/features/accounts/types'
import { computed } from 'vue'
import Badge from '@/components/ui/badge/index.vue'
import { statusView } from '@/features/accounts/shared/status'

const props = defineProps<{ account: NormalizedAccount }>()

/** 冷却中优先显示倒计时秒数，比单纯「冷却中」更好判断 */
const view = computed(() => statusView(props.account.status))
const hint = computed(() => {
  if (props.account.status === 'cooling' && props.account.cooldownSeconds > 0)
    return `冷却 ${Math.ceil(props.account.cooldownSeconds / 60)} 分钟`
  if (props.account.status === 'error' && props.account.lastError)
    return props.account.lastError
  return ''
})
</script>

<template>
  <span class="inline-flex flex-col gap-0.5">
    <Badge :variant="view.variant">{{ view.label }}</Badge>
    <span v-if="hint" class="max-w-40 truncate text-[10px] text-muted-foreground" :title="hint">{{ hint }}</span>
  </span>
</template>
