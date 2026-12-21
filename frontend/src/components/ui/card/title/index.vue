<script setup lang="ts">
import type { HTMLAttributes } from 'vue'
import { cn } from '@/lib/cn'

const props = defineProps<{ class?: HTMLAttributes['class'] }>()
</script>

<template>
  <h3 :class="cn('text-sm leading-none font-semibold tracking-tight', props.class)">
    <slot />
  </h3>
</template>
