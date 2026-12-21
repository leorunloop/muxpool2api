<script setup lang="ts">
import type { ChatMessage, ChatModel } from '@/features/models/types'
import { Copy, Send, Square, X } from 'lucide-vue-next'
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { toast } from 'vue-sonner'
import MessageContent from '@/components/chat/message-content/index.vue'
import Select from '@/components/ui/select/index.vue'
import { streamChat } from '@/features/models/api'
import { channelShortLabel, creditLabel, creditTone, vendorOf } from '@/features/models/display'
import { parseChatData } from '@/features/models/parseChat'

const props = defineProps<{
  open: boolean
  model: ChatModel | null
  realm: string
  realmLabel: string
}>()

const emit = defineEmits<{
  close: []
}>()

const QUICK_PROMPTS = [
  { label: '自我介绍', prompt: '请用一句话介绍你自己，并说明你当前的能力特点。' },
  { label: '代码生成', prompt: '用 TypeScript 写一个带防抖和取消功能的 debounce 函数。' },
  { label: '逻辑推理', prompt: '9.11 和 9.8 哪个大？请简短推理并给出结论。' },
] as const

const messages = ref<ChatMessage[]>([])
const draft = ref('')
const streaming = ref(false)
const streamingId = ref<string | null>(null)
const selectedEffort = ref('')
const effortOptions = computed(() => [
  { value: '', label: '默认' },
  ...(props.model?.reasoningEfforts ?? []).map(effort => ({ value: effort, label: effort })),
])
const scroller = ref<HTMLElement | null>(null)
const input = ref<HTMLTextAreaElement | null>(null)
let controller: AbortController | null = null
let nextId = 0

const canSend = computed(() => props.model !== null
  && !streaming.value
  && draft.value.trim() !== '')

const modelSubtitle = computed(() => {
  if (props.model === null) {
    return ''
  }
  return `${props.model.name} · ${vendorOf(props.model)}`
})
const autoRouteCandidates = computed(() => {
  if (props.realm !== 'auto' || props.model === null) {
    return ''
  }
  return props.model.channels.map(channelShortLabel).join('、')
})

function makeMessage(role: 'user' | 'assistant', content: string): ChatMessage {
  nextId += 1
  return {
    id: `chat-${nextId}`,
    role,
    content,
    createdAt: Date.now(),
  }
}

function patchMessage(id: string, patch: Partial<ChatMessage>): void {
  messages.value = messages.value.map(message => message.id === id
    ? {
        ...message,
        ...patch,
      }
    : message)
}

function appendMessage(id: string, key: 'content' | 'reasoning', chunk: string): void {
  if (chunk === '') {
    return
  }
  messages.value = messages.value.map((message) => {
    if (message.id !== id) {
      return message
    }
    return {
      ...message,
      [key]: `${message[key] ?? ''}${chunk}`,
    }
  })
}

async function scrollBottom(): Promise<void> {
  await nextTick()
  scroller.value?.scrollTo({ top: scroller.value.scrollHeight })
}

function abortStream(): void {
  controller?.abort()
}

function clearChat(): void {
  abortStream()
  messages.value = []
  streaming.value = false
  streamingId.value = null
}

function closeDrawer(): void {
  abortStream()
  emit('close')
}

async function copyModelId(): Promise<void> {
  if (props.model === null) {
    return
  }
  try {
    await navigator.clipboard.writeText(props.model.id)
    toast.success(`已复制模型 ID：${props.model.id}`)
  }
  catch {
    toast.error('复制失败，请手动选择模型 ID')
  }
}

function metricText(message: ChatMessage): string {
  const parts: string[] = []
  if (message.ttftMs !== undefined) {
    parts.push(`TTFT ${message.ttftMs}ms`)
  }
  if (message.durationMs !== undefined) {
    parts.push(`耗时 ${(message.durationMs / 1_000).toFixed(2)}s`)
  }
  if (message.usage !== undefined) {
    parts.push(`输入 ${message.usage.promptTokens} → 输出 ${message.usage.completionTokens} tokens`)
  }
  if (message.error !== undefined) {
    parts.push(`错误：${message.error}`)
  }
  return parts.join(' · ')
}

async function send(promptOverride?: string): Promise<void> {
  if (props.model === null || streaming.value) {
    return
  }
  const prompt = (promptOverride ?? draft.value).trim()
  if (prompt === '') {
    return
  }
  const userMessage = makeMessage('user', prompt)
  const assistantMessage = makeMessage('assistant', '')
  messages.value = [...messages.value, userMessage, assistantMessage]
  draft.value = ''
  streaming.value = true
  streamingId.value = assistantMessage.id
  const localController = new AbortController()
  controller = localController
  const startedAt = performance.now()
  let firstTokenAt: number | null = null
  let invalidNotified = false

  await scrollBottom()

  try {
    for await (const event of streamChat({
      model: props.model.id,
      messages: messages.value.slice(0, -1),
      realm: props.realm,
      reasoningEffort: selectedEffort.value || undefined,
    }, localController.signal)) {
      for (const parsed of parseChatData(event.data)) {
        if (parsed.kind === 'delta') {
          if (firstTokenAt === null && (parsed.delta.content !== '' || parsed.delta.reasoning !== '')) {
            firstTokenAt = Math.max(0, Math.round(performance.now() - startedAt))
            patchMessage(assistantMessage.id, { ttftMs: firstTokenAt })
          }
          appendMessage(assistantMessage.id, 'reasoning', parsed.delta.reasoning)
          appendMessage(assistantMessage.id, 'content', parsed.delta.content)
        }
        else if (parsed.kind === 'usage') {
          patchMessage(assistantMessage.id, { usage: parsed.usage })
        }
        else if (parsed.kind === 'invalid' && !invalidNotified) {
          invalidNotified = true
          patchMessage(assistantMessage.id, { error: parsed.message })
          toast.error(parsed.message)
        }
      }
      await scrollBottom()
    }
  }
  catch (error) {
    if (!(error instanceof DOMException && error.name === 'AbortError')) {
      const message = error instanceof Error
        ? error.message
        : '对话失败'
      patchMessage(assistantMessage.id, { error: message })
      toast.error(message)
    }
  }
  finally {
    patchMessage(assistantMessage.id, {
      durationMs: Math.max(0, Math.round(performance.now() - startedAt)),
    })
    if (controller === localController) {
      streaming.value = false
      streamingId.value = null
      controller = null
    }
    await scrollBottom()
  }
}

function onWindowKeydown(event: KeyboardEvent): void {
  if (event.key === 'Escape' && props.open) {
    event.stopPropagation()
    closeDrawer()
  }
}

watch([
  () => props.model?.id,
  () => props.realm,
], () => {
  clearChat()
  selectedEffort.value = ''
  draft.value = ''
})

watch(() => props.open, async (open) => {
  if (open) {
    window.addEventListener('keydown', onWindowKeydown)
    await nextTick()
    input.value?.focus()
  }
  else {
    window.removeEventListener('keydown', onWindowKeydown)
    abortStream()
  }
}, { immediate: true })

onBeforeUnmount(() => {
  window.removeEventListener('keydown', onWindowKeydown)
  abortStream()
})
</script>

<template>
  <Teleport to="body">
    <template v-if="open && model">
      <div class="mx-drawer-backdrop" @click="closeDrawer" />
      <aside
        class="mx-drawer"
        role="dialog"
        aria-modal="true"
        :aria-label="`测试 ${model.id}`"
      >
        <header class="mx-drawer-header">
          <div class="min-w-0">
            <div class="mx-drawer-title">
              <span>{{ model.id }}</span>
              <button type="button" class="mx-btn is-icon" title="复制模型 ID" @click="copyModelId">
                <Copy :size="12" :stroke-width="1.8" />
              </button>
            </div>
            <div class="mx-drawer-sub">
              <span
                class="mx-channel-label"
                data-testid="chat-realm"
                :title="`当前渠道：${realmLabel}（${realm}）`"
              >
                渠道：{{ realmLabel }}
              </span>
              <span class="mx-sep">·</span>
              <span>{{ modelSubtitle }}</span>
              <span class="mx-sep">·</span>
              <span class="mx-credit" :class="`is-${creditTone(model.credits)}`">{{ creditLabel(model.credits) }}</span>
              <span v-if="model.supportsReasoning" class="mx-cap is-reasoning">推理</span>
              <span v-if="model.supportsVision" class="mx-cap is-vision">视觉</span>
              <span v-if="model.supportsToolCalls" class="mx-cap">工具</span>
            </div>
            <div v-if="autoRouteCandidates" class="mx-auto-route" data-testid="chat-auto-route">
              自动路由（候选：{{ autoRouteCandidates }}）
            </div>
          </div>
          <div class="mx-drawer-actions">
            <button type="button" class="mx-btn" @click="clearChat">
              清空对话
            </button>
            <button type="button" class="mx-btn is-icon" aria-label="关闭对话测试" @click="closeDrawer">
              <X :size="14" :stroke-width="1.8" />
            </button>
          </div>
        </header>

        <div class="mx-drawer-config">
          <div class="mx-quick-prompts">
            <span class="mx-quick-label">快捷测试：</span>
            <button v-for="item in QUICK_PROMPTS" :key="item.label" type="button" class="mx-quick" @click="send(item.prompt)">
              {{ item.label }}
            </button>
          </div>
          <label v-if="model.reasoningEfforts.length > 0" class="mx-effort-select">
            <span>思考档位</span>
            <Select
              :model-value="selectedEffort"
              :options="effortOptions"
              size="sm"
              trigger-class="max-w-[145px]"
              @update:model-value="(value) => { selectedEffort = String(value) }"
            />
          </label>
        </div>

        <div ref="scroller" class="mx-chat-body mp-scroll">
          <div v-if="messages.length === 0" class="mx-chat-empty">
            <strong>在线测试 {{ model.id }}</strong>
            <div>点击上方快捷测试或直接输入问题，实时验证该渠道下的模型连通性、首字延迟（TTFT）与推理输出。</div>
          </div>

          <template v-for="message in messages" :key="message.id">
            <div v-if="message.role === 'user'" class="mx-msg is-user">
              <div class="mx-bubble">
                {{ message.content }}
              </div>
            </div>
            <div v-else-if="message.role === 'assistant'" class="mx-msg is-assistant">
              <div class="mx-bubble">
                <details v-if="message.reasoning" class="mx-reasoning">
                  <summary>思考过程</summary>
                  <div class="mx-reasoning-body">
                    {{ message.reasoning }}
                  </div>
                </details>
                <MessageContent :content="message.content" :streaming="streamingId === message.id" />
              </div>
              <div v-if="metricText(message)" class="mx-metrics">
                {{ metricText(message) }}
              </div>
            </div>
          </template>
        </div>

        <footer class="mx-composer">
          <textarea
            ref="input"
            v-model="draft"
            class="mx-composer-input"
            aria-label="对话输入"
            placeholder="输入测试消息，按 Enter 发送，Shift+Enter 换行..."
            @keydown.enter.exact.prevent="send()"
          />
          <div class="mx-composer-foot">
            <span>通过 /v1/chat/completions?realm={{ realm }} 流式调用当前模型</span>
            <div class="mx-composer-actions">
              <button v-if="streaming" type="button" class="mx-btn is-danger" @click="abortStream">
                <Square :size="11" :stroke-width="2" />
                停止生成
              </button>
              <button type="button" class="mx-btn is-primary" :disabled="!canSend" @click="send()">
                <Send :size="11" :stroke-width="2" />
                发送
              </button>
            </div>
          </div>
        </footer>
      </aside>
    </template>
  </Teleport>
</template>

<style scoped src="../shared.css"></style>

<style scoped>
.mx-channel-label {
  color: var(--text-primary);
  font-weight: 500;
}

.mx-auto-route {
  margin-top: 4px;
  color: var(--text-muted);
  font-size: 11px;
  line-height: 1.4;
}

@keyframes mx-fade-in {
  from { opacity: 0; }
  to { opacity: 1; }
}

@keyframes mx-slide-in {
  from { transform: translateX(100%); }
  to { transform: translateX(0); }
}

/* 对话抽屉 */
.mx-drawer-backdrop {
  position: fixed;
  inset: 0;
  z-index: 40;
  background: color-mix(in srgb, var(--accent-ink) 24%, transparent);
  animation: mx-fade-in 0.16s ease;
}

.mx-drawer {
  position: fixed;
  top: 0;
  right: 0;
  bottom: 0;
  z-index: 50;
  display: flex;
  flex-direction: column;
  width: 540px;
  max-width: 100vw;
  border-left: 1px solid var(--border-default);
  background: var(--bg-surface);
  box-shadow: var(--shadow-popover);
  animation: mx-slide-in 0.2s cubic-bezier(0.22, 1, 0.36, 1);
}

.mx-drawer-header {
  display: flex;
  flex-shrink: 0;
  align-items: flex-start;
  justify-content: space-between;
  gap: 12px;
  padding: 14px 18px;
  border-bottom: 1px solid var(--border-default);
}

.mx-drawer-title {
  display: flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
  color: var(--text-strong);
  font-family: var(--font-mono);
  font-size: 14px;
  font-weight: 600;
}

.mx-drawer-title span {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.mx-drawer-sub {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
  margin-top: 5px;
  color: var(--text-muted);
  font-size: 12px;
}

.mx-drawer-actions {
  display: flex;
  flex-shrink: 0;
  align-items: center;
  gap: 6px;
}

.mx-drawer-config {
  display: flex;
  flex-shrink: 0;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 9px 18px;
  border-bottom: 1px solid var(--border-subtle);
  background: var(--bg-subtle);
}

.mx-quick-prompts {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
}

.mx-quick-label {
  color: var(--text-faint);
  font-size: 12px;
}

.mx-quick {
  height: 24px;
  padding: 0 8px;
  border: 1px solid var(--border-default);
  border-radius: 999px;
  background: var(--bg-surface);
  color: var(--text-secondary);
  font-family: inherit;
  font-size: 11px;
  cursor: pointer;
}

.mx-quick:hover {
  border-color: var(--border-strong);
  background: var(--bg-hover);
  color: var(--text-strong);
}

.mx-effort-select {
  display: flex;
  align-items: center;
  gap: 6px;
  color: var(--text-muted);
  font-size: 12px;
}

.mx-chat-body {
  display: flex;
  flex: 1;
  flex-direction: column;
  gap: 14px;
  min-height: 0;
  overflow-y: auto;
  padding: 18px;
}

.mx-chat-empty {
  max-width: 320px;
  margin: auto;
  color: var(--text-muted);
  font-size: 12px;
  line-height: 1.6;
  text-align: center;
}

.mx-chat-empty strong {
  display: block;
  margin-bottom: 4px;
  color: var(--text-strong);
  font-size: 13px;
}

.mx-msg {
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.mx-msg.is-user {
  align-items: flex-end;
}

.mx-msg.is-assistant {
  align-items: flex-start;
}

.mx-bubble {
  max-width: 92%;
  padding: 9px 12px;
  border-radius: 8px;
  font-size: 13px;
  line-height: 1.6;
  white-space: pre-wrap;
  word-break: break-word;
}

.mx-msg.is-user .mx-bubble {
  border-bottom-right-radius: 3px;
  background: var(--accent-ink);
  color: var(--accent-ink-fg);
}

.mx-msg.is-assistant .mx-bubble {
  width: 100%;
  max-width: 100%;
  border: 1px solid var(--border-default);
  border-bottom-left-radius: 3px;
  background: var(--bg-subtle);
  color: var(--text-primary);
}

.mx-reasoning {
  overflow: hidden;
  margin-bottom: 8px;
  border: 1px solid var(--border-default);
  border-radius: 6px;
  background: var(--bg-surface);
}

.mx-reasoning summary {
  padding: 6px 10px;
  color: var(--text-muted);
  font-size: 11px;
  font-weight: 500;
  list-style: none;
  cursor: pointer;
}

.mx-reasoning summary::after {
  float: right;
  color: var(--text-faint);
  content: '展开';
}

.mx-reasoning[open] summary::after {
  content: '收起';
}

.mx-reasoning-body {
  padding: 7px 10px 8px;
  border-top: 1px solid var(--border-subtle);
  color: var(--text-muted);
  font-size: 12px;
  line-height: 1.55;
  white-space: pre-wrap;
}

.mx-metrics {
  padding-left: 2px;
  color: var(--text-faint);
  font-family: var(--font-mono);
  font-size: 11px;
}

.mx-composer {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 9px 12px;
  border-top: 1px solid var(--border-subtle);
  background: var(--bg-surface);
}

.mx-composer-input {
  width: 100%;
  min-height: 64px;
  padding: 7px 9px;
  border: 1px solid var(--border-default);
  border-radius: 8px;
  background: var(--bg-surface);
  font-family: inherit;
  font-size: 12px;
  line-height: 1.5;
  color: var(--text-primary);
  resize: none;
}

.mx-composer-input:focus {
  border-color: var(--accent-ink);
  outline: none;
}

.mx-composer-foot {
  display: flex;
  align-items: center;
  gap: 8px;
  font-size: 11px;
  color: var(--text-faint);
}

.mx-composer-actions {
  display: flex;
  gap: 6px;
  margin-left: auto;
}
</style>
