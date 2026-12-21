<script setup lang="ts">
import { TriangleAlert } from 'lucide-vue-next'
import { onErrorCaptured, ref } from 'vue'
import Button from '@/components/ui/button/index.vue'

const error = ref<Error | null>(null)
const info = ref<string>('')

onErrorCaptured((captured, _instance, details) => {
  error.value = captured instanceof Error
    ? captured
    : new Error(String(captured))
  info.value = details
  // 拦截后不再向上冒泡，避免整页白屏
  return false
})

function reset(): void {
  error.value = null
  info.value = ''
}

function reload(): void {
  window.location.reload()
}
</script>

<template>
  <div
    v-if="error"
    class="m-4 rounded-lg border border-destructive/40 bg-destructive/5 p-6"
    role="alert"
  >
    <div class="flex items-start gap-3">
      <TriangleAlert class="mt-0.5 size-5 text-destructive" aria-hidden="true" />
      <div class="min-w-0 flex-1">
        <h2 class="text-sm font-semibold text-foreground">
          该模块渲染失败
        </h2>
        <p class="mt-1 text-xs text-muted-foreground">
          已阻止错误继续传播，其余页面仍可正常使用。
        </p>
        <pre class="mt-3 max-h-64 overflow-auto rounded-md bg-background/80 p-3 text-xs text-destructive">{{ error.message }}</pre>
        <details v-if="info" class="mt-2 text-xs text-muted-foreground">
          <summary class="cursor-pointer select-none">
            组件调用栈
          </summary>
          <pre class="mt-1 whitespace-pre-wrap">{{ info }}</pre>
        </details>
        <div class="mt-4 flex gap-2">
          <Button size="sm" variant="outline" @click="reset">
            重试渲染
          </Button>
          <Button size="sm" variant="ghost" @click="reload">
            刷新页面
          </Button>
        </div>
      </div>
    </div>
  </div>
  <slot v-else />
</template>
