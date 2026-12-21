<script setup lang="ts">
import { useRouter } from 'vue-router'
import Button from '@/components/ui/button/index.vue'

const router = useRouter()
</script>

<template>
  <div class="grid min-h-[50vh] place-items-center text-center">
    <div>
      <p class="font-mono text-4xl font-semibold text-muted-foreground">
        404
      </p>
      <p class="mt-2 text-sm text-foreground">
        该页面不存在或已移动
      </p>
      <Button class="mt-4" size="sm" @click="router.replace('/accounts')">
        回到账号池
      </Button>
    </div>
  </div>
</template>
