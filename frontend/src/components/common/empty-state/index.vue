<script setup lang="ts">
import { Inbox } from 'lucide-vue-next'

withDefaults(defineProps<{
  title?: string
  description?: string
}>(), {
  title: '暂无数据',
  description: '',
})
</script>

<template>
  <div class="flex flex-col items-center justify-center gap-2 px-4 py-12 text-center">
    <Inbox class="size-8 text-muted-foreground/60" aria-hidden="true" />
    <p class="text-sm font-medium text-foreground">
      {{ title }}
    </p>
    <p v-if="description" class="max-w-md text-xs text-muted-foreground">
      {{ description }}
    </p>
    <div class="mt-2">
      <slot name="action" />
    </div>
  </div>
</template>
