<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { parseFencedSegments } from '@/features/models/markdown'

const props = defineProps<{
  content: string
  /** 流式输出中只影响空态文案，不影响解析。 */
  streaming?: boolean
}>()

const segments = computed(() => {
  const parsed = parseFencedSegments(props.content)
  return parsed.length === 0 && props.streaming === true
    ? [
        { kind: 'text' as const, text: '思考中…' },
      ]
    : parsed
})

/** 高亮结果按段索引缓存；undefined 表示尚未加载完，此时回退为纯文本。 */
const highlighted = ref<Record<number, string>>({})
let token = 0

watch(() => props.content, async (content) => {
  const myToken = ++token
  const hasCode = parseFencedSegments(content).some(segment => segment.kind === 'code')
  if (!hasCode) {
    highlighted.value = {}
    return
  }
  try {
    // 动态导入：hljs 只进入懒加载 chunk，绝不进首屏
    const { highlightCode } = await import('@/lib/highlight')
    if (myToken !== token) {
      return
    }
    const next: Record<number, string> = {}
    parseFencedSegments(content).forEach((segment, index) => {
      if (segment.kind === 'code') {
        next[index] = highlightCode(segment.code, segment.lang).html
      }
    })
    highlighted.value = next
  }
  catch {
    // 高亮模块加载失败时保持纯文本回退，不阻塞对话
  }
}, { immediate: true })
</script>

<template>
  <div class="space-y-2">
    <template v-for="(segment, index) in segments" :key="index">
      <p v-if="segment.kind === 'text'" class="whitespace-pre-wrap">
        {{ segment.text }}
      </p>
      <div v-else class="overflow-hidden rounded-md border border-border bg-background">
        <div class="flex items-center justify-between border-b border-border bg-muted/40 px-2 py-1 text-[10px] text-muted-foreground">
          <span>{{ segment.lang || 'code' }}</span>
          <span v-if="!segment.closed">输出中</span>
        </div>
        <!-- v-html 只接受 highlightCode 的转义/着色结果；未加载时回退到纯文本节点 -->
        <pre class="overflow-x-auto p-2 text-[11px] leading-relaxed"><code v-if="highlighted[index] !== undefined" class="hljs" v-html="highlighted[index]" /><code v-else class="whitespace-pre-wrap">{{ segment.code }}</code></pre>
      </div>
    </template>
  </div>
</template>
