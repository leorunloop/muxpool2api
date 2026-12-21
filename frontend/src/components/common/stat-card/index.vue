<script setup lang="ts">
import type { Component } from 'vue'
import CardContent from '@/components/ui/card/content/index.vue'
import Card from '@/components/ui/card/index.vue'
import Skeleton from '@/components/ui/skeleton/index.vue'
import { cn } from '@/lib/cn'

const props = withDefaults(defineProps<{
  label: string
  value: string | number
  hint?: string
  icon?: Component
  loading?: boolean
  tone?: 'default' | 'success' | 'warning' | 'danger'
}>(), {
  hint: '',
  loading: false,
  tone: 'default',
})

const toneClass: Record<NonNullable<typeof props.tone>, string> = {
  default: 'text-foreground',
  success: 'text-emerald-600 dark:text-emerald-400',
  warning: 'text-amber-600 dark:text-amber-400',
  danger: 'text-destructive',
}
</script>

<template>
  <Card>
    <CardContent class="flex items-center justify-between gap-3 p-4">
      <div class="min-w-0">
        <p class="truncate text-xs text-muted-foreground">
          {{ props.label }}
        </p>
        <Skeleton v-if="props.loading" class="mt-2 h-7 w-16" />
        <p v-else :class="cn('mt-1 text-2xl font-semibold tabular-nums', toneClass[props.tone])">
          {{ props.value }}
        </p>
        <p v-if="props.hint" class="mt-1 truncate text-[11px] text-muted-foreground">
          {{ props.hint }}
        </p>
      </div>
      <div v-if="props.icon" class="grid size-9 shrink-0 place-items-center rounded-md bg-muted text-muted-foreground">
        <component :is="props.icon" class="size-4" aria-hidden="true" />
      </div>
    </CardContent>
  </Card>
</template>
