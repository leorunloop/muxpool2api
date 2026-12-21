<script setup lang="ts">
import type { NormalizedQuota } from '@/features/accounts/types'
import { computed } from 'vue'
import { cn } from '@/lib/cn'
import { formatCredits } from '@/lib/format'

const props = defineProps<{ quota: NormalizedQuota }>()

const unitText = computed(() => props.quota.unit === 'points'
  ? '积分'
  : '额度')
const percent = computed(() => {
  const { remain, limit } = props.quota
  if (remain === null || !limit || limit <= 0)
    return null
  return Math.max(0, Math.min(100, Math.round((remain / limit) * 100)))
})
const toneClass = computed(() => {
  if (percent.value === null)
    return 'bg-muted-foreground/40'
  if (percent.value <= 15)
    return 'bg-destructive'
  if (percent.value <= 35)
    return 'bg-amber-500'
  return 'bg-emerald-500'
})
</script>

<template>
  <div class="min-w-28">
    <p class="text-xs tabular-nums">
      <span class="font-medium">{{ formatCredits(quota.remain) }}</span>
      <span class="text-muted-foreground"> / {{ quota.limit === null ? '不限' : formatCredits(quota.limit) }} {{ unitText }}</span>
    </p>
    <div v-if="percent !== null" class="mt-1 h-1.5 w-full overflow-hidden rounded-full bg-muted">
      <div :class="cn('h-full rounded-full transition-all', toneClass)" :style="{ width: `${percent}%` }" />
    </div>
  </div>
</template>
