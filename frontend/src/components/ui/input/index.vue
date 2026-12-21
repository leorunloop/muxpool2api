<script setup lang="ts">
import type { HTMLAttributes } from 'vue'
import { cn } from '@/lib/cn'

const props = defineProps<{
  type?: string
  placeholder?: string
  disabled?: boolean
  autocomplete?: string
  id?: string
  class?: HTMLAttributes['class']
}>()

const model = defineModel<string | number>()
</script>

<template>
  <input
    :id="props.id"
    :type="props.type ?? 'text'"
    :value="model"
    :placeholder="props.placeholder"
    :disabled="props.disabled"
    :autocomplete="props.autocomplete"
    :class="cn(
      'flex h-9 w-full rounded-md border border-border bg-[var(--bg-surface)] px-3 py-1 text-sm transition-colors placeholder:text-muted-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:cursor-not-allowed disabled:opacity-50',
      props.class,
    )"
    @input="model = ($event.target as HTMLInputElement).value"
  >
</template>
