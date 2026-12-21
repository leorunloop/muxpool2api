<script setup lang="ts">
import type { KeyRecord } from '@/features/keys/types'
import { Copy, X } from 'lucide-vue-next'
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import Select from '@/components/ui/select/index.vue'
import { useCopyFeedback } from '@/composables/useCopyFeedback'

const props = withDefaults(defineProps<{
  open: boolean
  baseUrl: string
  keys?: KeyRecord[]
}>(), {
  keys: () => [],
})

const emit = defineEmits<{
  'update:open': [value: boolean]
}>()

const { copy } = useCopyFeedback()
const lang = ref<'http' | 'openai' | 'anthropic'>('http')
const selectedKeyId = ref('')

const keyOptions = computed(() => [
  { value: '', label: '使用占位符（YOUR_API_KEY）' },
  ...props.keys.map(item => ({ value: item.id, label: `${item.name}（${item.masked}）` })),
])

const LANG_OPTIONS = [
  { value: 'http', label: 'cURL' },
  { value: 'openai', label: 'OpenAI SDK' },
  { value: 'anthropic', label: 'Anthropic SDK' },
] as const

const ENDPOINTS = [
  { method: 'GET', path: '/v1/models', desc: '拉取可用模型列表' },
  { method: 'POST', path: '/v1/chat/completions', desc: 'OpenAI Chat 协议' },
  { method: 'POST', path: '/v1/responses', desc: 'OpenAI Responses 协议' },
  { method: 'POST', path: '/v1/messages', desc: 'Anthropic Messages 协议' },
] as const

const selectedKey = computed(() => props.keys.find(item => item.id === selectedKeyId.value) ?? null)
const tokenHint = computed(() => selectedKey.value?.masked ?? 'YOUR_API_KEY')

const snippet = computed(() => {
  const base = props.baseUrl
  const token = tokenHint.value
  if (lang.value === 'openai') {
    return `import OpenAI from "openai";

const client = new OpenAI({
  baseURL: "${base}",
  apiKey: "${token}"
});

const reply = await client.chat.completions.create({
  model: "deepseek-v4.1-flash",
  messages: [{ role: "user", content: "Hello" }]
});`
  }
  if (lang.value === 'anthropic') {
    const anthropicBase = base.replace(/\/v1\/?$/, '')
    return `import Anthropic from "@anthropic-ai/sdk";

const client = new Anthropic({
  baseURL: "${anthropicBase}",
  apiKey: "${token}"
});

const reply = await client.messages.create({
  model: "deepseek-v4.1-flash",
  max_tokens: 512,
  messages: [{ role: "user", content: "Hello" }]
});`
  }
  return `curl ${base}/chat/completions \\
  -H "Content-Type: application/json" \\
  -H "Authorization: Bearer ${token}" \\
  -d '{
    "model": "deepseek-v4.1-flash",
    "messages": [{ "role": "user", "content": "Hello" }]
  }'`
})

function close(): void {
  emit('update:open', false)
}

function copyBaseUrl(): void {
  void copy(props.baseUrl, '网关地址')
}

function copySnippet(): void {
  void copy(snippet.value, '接入代码')
}

function onKeydown(event: KeyboardEvent): void {
  if (event.key === 'Escape' && props.open) {
    event.stopPropagation()
    close()
  }
}

watch(() => props.keys, (list) => {
  if (selectedKeyId.value !== '' && !list.some(item => item.id === selectedKeyId.value)) {
    selectedKeyId.value = ''
  }
})

watch(() => props.open, (open) => {
  if (open) {
    window.addEventListener('keydown', onKeydown)
    return
  }
  window.removeEventListener('keydown', onKeydown)
}, { immediate: true })

onBeforeUnmount(() => {
  window.removeEventListener('keydown', onKeydown)
})
</script>

<template>
  <Teleport to="body">
    <div v-if="open" class="mp-drawer-backdrop" data-testid="guide-drawer" @click.self="close">
      <aside class="mp-drawer" role="dialog" aria-modal="true" aria-label="快速接入示例">
        <header class="mp-drawer-head">
          <div>
            <div class="mp-drawer-title">
              快速接入示例
            </div>
            <div class="mp-drawer-sub">
              将客户端 Base URL 指向本地网关并携带任意已启用的 API Key
            </div>
          </div>
          <button type="button" class="mp-icon-btn" aria-label="关闭" @click="close">
            <X :size="15" />
          </button>
        </header>

        <div class="mp-drawer-body">
          <section>
            <div class="kx-section-title">
              <span>网关地址（Base URL）</span>
              <button type="button" class="mp-btn mp-btn-sm" @click="copyBaseUrl">
                <Copy :size="12" />
                复制地址
              </button>
            </div>
            <div class="kx-endpoint">
              <span class="kx-endpoint-left">{{ baseUrl }}</span>
              <span class="kx-endpoint-desc">本地监听</span>
            </div>
          </section>

          <section>
            <div class="kx-section-title">
              <span>兼容协议端点</span>
            </div>
            <div class="flex flex-col gap-1.5">
              <div v-for="item in ENDPOINTS" :key="item.path" class="kx-endpoint">
                <span class="kx-endpoint-left">
                  <span class="kx-method" :class="{ 'is-post': item.method === 'POST' }">{{ item.method }}</span>
                  {{ item.path }}
                </span>
                <span class="kx-endpoint-desc">{{ item.desc }}</span>
              </div>
            </div>
          </section>

          <section>
            <div class="kx-section-title">
              <span>调用示例</span>
              <div class="mp-seg" role="tablist">
                <button
                  v-for="option in LANG_OPTIONS"
                  :key="option.value"
                  type="button"
                  class="mp-seg-btn"
                  :class="{ 'is-active': lang === option.value }"
                  :data-lang="option.value"
                  @click="lang = option.value"
                >
                  {{ option.label }}
                </button>
              </div>
            </div>
            <div class="mb-2 flex items-center gap-2">
              <Select
                :model-value="selectedKeyId"
                :options="keyOptions"
                aria-label="选择密钥"
                trigger-class="flex-1"
                @update:model-value="(value) => { selectedKeyId = String(value) }"
              />
              <button type="button" class="mp-btn mp-btn-sm" @click="copySnippet">
                <Copy :size="12" />
                复制代码
              </button>
            </div>
            <pre class="kx-code" data-testid="guide-snippet">{{ snippet }}</pre>
          </section>
        </div>
      </aside>
    </div>
  </Teleport>
</template>

<style scoped>
/* 集成指南抽屉 */
.kx-section-title {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  margin-bottom: 8px;
  font-size: 12px;
  font-weight: 600;
  color: var(--text-strong);
}

.kx-endpoint {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 7px 10px;
  border: 1px solid var(--border-default);
  border-radius: 6px;
  background: var(--bg-subtle);
  font-size: 12px;
}

.kx-endpoint-left {
  display: flex;
  align-items: center;
  gap: 7px;
  font-family: var(--font-mono);
  font-size: 12px;
  color: var(--text-primary);
}

.kx-method {
  padding: 1px 5px;
  border-radius: 4px;
  background: var(--bg-badge);
  font-size: 10px;
  font-weight: 600;
  color: var(--text-secondary);
}

.kx-method.is-post {
  background: color-mix(in srgb, var(--emerald) 12%, transparent);
  color: var(--emerald);
}

.kx-endpoint-desc {
  font-size: 11px;
  color: var(--text-faint);
}

.kx-code {
  overflow-x: auto;
  padding: 12px;
  border-radius: 8px;
  background: var(--accent-ink);
  font-family: var(--font-mono);
  font-size: 12px;
  line-height: 1.6;
  color: var(--bg-surface);
  white-space: pre;
}
</style>
