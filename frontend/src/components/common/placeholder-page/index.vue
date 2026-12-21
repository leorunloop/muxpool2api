<script setup lang="ts">
import { Construction } from 'lucide-vue-next'
import Badge from '@/components/ui/badge/index.vue'

withDefaults(defineProps<{
  title: string
  milestone: string
  description?: string
}>(), {
  description: '',
})
</script>

<template>
  <section class="flex flex-col gap-4">
    <header class="flex flex-wrap items-center gap-2">
      <h1 class="text-lg font-semibold tracking-tight">
        {{ title }}
      </h1>
      <Badge variant="muted">
        {{ milestone }} 交付
      </Badge>
    </header>
    <div class="rounded-lg border border-dashed border-border bg-muted/40 p-8 text-center">
      <Construction class="mx-auto size-8 text-muted-foreground/70" aria-hidden="true" />
      <p class="mt-3 text-sm text-foreground">
        页面骨架已就位，业务界面在 {{ milestone }} 实现。
      </p>
      <p v-if="description" class="mx-auto mt-1 max-w-xl text-xs text-muted-foreground">
        {{ description }}
      </p>
    </div>
  </section>
</template>
