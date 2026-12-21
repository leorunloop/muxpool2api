<script setup lang="ts">
import type { HTMLAttributes } from 'vue'
import type { BadgeVariants } from './variants'
import { cn } from '@/lib/cn'
import { badgeVariants } from './variants'

const props = defineProps<{
  variant?: BadgeVariants['variant']
  class?: HTMLAttributes['class']
}>()
</script>

<template>
  <span :class="cn(badgeVariants({ variant: props.variant }), props.class)">
    <slot />
  </span>
</template>
