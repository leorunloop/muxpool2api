<script setup lang="ts">
import type { NormalizedAccount } from '@/features/accounts/types'
import { computed } from 'vue'
import Badge from '@/components/ui/badge/index.vue'
import { formatRemainingDays } from '@/features/accounts/shared/expiry'
import { formatDateTime } from '@/lib/format'

const props = defineProps<{ account: NormalizedAccount }>()

const target = computed(() => props.account.quotaExpiresAt ?? props.account.expiresAt)
const variant = computed(() => {
  const days = props.account.daysRemaining
  if (days === null)
    return 'outline' as const
  if (days <= 3)
    return 'danger' as const
  if (days <= 7)
    return 'warning' as const
  return 'muted' as const
})
const text = computed(() => {
  if (props.account.daysRemaining === null && target.value === null)
    return '无期限'
  return formatRemainingDays(props.account.daysRemaining)
})
</script>

<template>
  <Badge :variant="variant" :title="target ? `到期 ${formatDateTime(target)}` : '无到期时间'">
    {{ text }}
  </Badge>
</template>
