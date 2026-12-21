<script setup lang="ts">
import type { AgentModel } from '@/features/agents/types'
import { Search } from 'lucide-vue-next'
import { computed, ref, watch } from 'vue'
import Dialog from '@/components/ui/dialog/index.vue'

const props = defineProps<{
  open: boolean
  models: AgentModel[]
  picked: string[]
  saving: boolean
}>()

const emit = defineEmits<{
  'update:open': [value: boolean]
  'save': [ids: string[]]
}>()

const keyword = ref('')
const draft = ref<Set<string>>(new Set())

watch(() => props.open, (open) => {
  if (!open) {
    return
  }
  keyword.value = ''
  draft.value = new Set(props.picked.filter(id => props.models.some(model => model.id === id)))
}, { immediate: true })

const filtered = computed(() => {
  const term = keyword.value.trim().toLowerCase()
  if (!term) {
    return props.models
  }
  return props.models.filter(model =>
    model.id.toLowerCase().includes(term) || model.name.toLowerCase().includes(term))
})

function toggle(id: string, checked: boolean): void {
  const next = new Set(draft.value)
  if (checked) {
    next.add(id)
  }
  else {
    next.delete(id)
  }
  draft.value = next
}

const allPicked = computed(() => props.models.length > 0 && props.models.every(model => draft.value.has(model.id)))
const partiallyPicked = computed(() => !allPicked.value && props.models.some(model => draft.value.has(model.id)))

function toggleAll(checked: boolean): void {
  if (checked) {
    selectAll()
  }
  else {
    clearAll()
  }
}

function selectAll(): void {
  draft.value = new Set(props.models.map(model => model.id))
}

function clearAll(): void {
  draft.value = new Set()
}

function invert(): void {
  const next = new Set<string>()
  for (const model of props.models) {
    if (!draft.value.has(model.id)) {
      next.add(model.id)
    }
  }
  draft.value = next
}

function contextLabel(window: number | null): string {
  if (!window) {
    return ''
  }
  return window >= 1000
    ? `${Math.round(window / 1000)}K`
    : String(window)
}

/** 按 models 的顺序提交，保证后端看到的清单稳定、易 diff。 */
const orderedIds = computed(() => props.models.map(model => model.id).filter(id => draft.value.has(id)))

const selectedInView = computed(() => filtered.value.filter(model => draft.value.has(model.id)).length)
</script>

<template>
  <Dialog
    :open="open"
    title="配置写入模型"
    description="勾选的模型会写进客户端配置；一个都不勾时，DSH / OpenCode 这类客户端将无法保存。"
    size="lg"
    :dismissible="!saving"
    @update:open="(value: boolean) => emit('update:open', value)"
  >
    <div class="ax-model-toolbar">
      <div class="ax-model-search">
        <Search />
        <input
          v-model="keyword"
          class="ax-input"
          placeholder="搜索模型 id 或名称"
          autocomplete="off"
        >
      </div>
      <label class="ax-check-all">
        <input
          class="ax-check"
          type="checkbox"
          :checked="allPicked"
          :indeterminate.prop="partiallyPicked"
          @change="toggleAll(($event.target as HTMLInputElement).checked)"
        >
        <span>全选</span>
      </label>
      <button type="button" class="ax-btn is-ghost" @click="invert">
        反选
      </button>
    </div>

    <div class="ax-model-list">
      <label
        v-for="model in filtered"
        :key="model.id"
        class="ax-model-row"
      >
        <input
          class="ax-check"
          type="checkbox"
          :checked="draft.has(model.id)"
          @change="toggle(model.id, ($event.target as HTMLInputElement).checked)"
        >
        <span class="ax-model-id" :title="model.id">{{ model.id }}</span>
        <span class="ax-model-meta">
          <span v-if="model.contextWindow">{{ contextLabel(model.contextWindow) }} ctx</span>
          <span v-if="model.supportsVision" class="mp-badge">Vision</span>
          <span v-if="model.reasoningEfforts.length" class="mp-badge">{{ model.reasoningEfforts.join('/') }}</span>
        </span>
      </label>
      <div v-if="!filtered.length" class="ax-empty">
        没有匹配的模型
      </div>
    </div>

    <div class="ax-model-foot">
      <span>已选 {{ draft.size }} / {{ models.length }}<template v-if="keyword.trim()">（当前筛选 {{ selectedInView }} / {{ filtered.length }}）</template></span>
      <div class="ax-model-actions">
        <button type="button" class="ax-btn" :disabled="saving" @click="emit('update:open', false)">
          取消
        </button>
        <button type="button" class="ax-btn is-primary" :disabled="saving" @click="emit('save', orderedIds)">
          {{ saving ? '保存中…' : '保存' }}
        </button>
      </div>
    </div>
  </Dialog>
</template>

<style scoped>
/* 模型选择弹窗 */
/* ------------------------------------------------------------ 模型选择弹窗 */
.ax-check-all {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  font-size: 12px;
  color: var(--text-secondary);
  cursor: pointer;
  user-select: none;
  flex-shrink: 0;
}

.ax-model-actions {
  display: flex;
  gap: 8px;
}

.ax-model-toolbar {
  display: flex;
  align-items: center;
  gap: 8px;
}

.ax-model-search {
  position: relative;
  flex: 1;
  min-width: 0;
}

.ax-model-search svg {
  position: absolute;
  top: 50%;
  left: 9px;
  width: 13px;
  height: 13px;
  color: var(--text-faint);
  transform: translateY(-50%);
  pointer-events: none;
}

.ax-model-list {
  display: flex;
  flex-direction: column;
  max-height: 360px;
  overflow-y: auto;
  border: 1px solid var(--border-subtle);
  border-radius: 6px;
}

.ax-model-row {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 6px 10px;
  border-bottom: 1px solid var(--border-subtle);
  cursor: pointer;
}

.ax-model-row:last-child {
  border-bottom: none;
}

.ax-model-row:hover {
  background: var(--bg-row-hover);
}

.ax-check {
  width: 16px;
  height: 16px;
  accent-color: var(--accent-ink);
  cursor: pointer;
}

.ax-model-id {
  overflow: hidden;
  flex: 1;
  min-width: 0;
  font-family: var(--font-mono);
  font-size: 12px;
  color: var(--text-strong);
  white-space: nowrap;
  text-overflow: ellipsis;
}

.ax-model-meta {
  display: flex;
  flex-shrink: 0;
  align-items: center;
  gap: 6px;
  font-size: 11px;
  color: var(--text-faint);
}

.ax-model-foot {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  font-size: 12px;
  color: var(--text-muted);
}
.ax-model-search .mp-input {
  padding-left: 28px;
}

.ax-model-meta .mp-badge {
  height: 16px;
  font-size: 10px;
}

.ax-btn {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  height: 24px;
  padding: 0 9px;
  border: 1px solid var(--border-default);
  border-radius: 6px;
  background: var(--bg-surface);
  font-family: inherit;
  font-size: 12px;
  font-weight: 500;
  color: var(--text-secondary);
  white-space: nowrap;
  cursor: pointer;
}

.ax-btn:hover {
  border-color: var(--border-strong);
  color: var(--text-strong);
}

.ax-btn:disabled {
  opacity: 0.55;
  cursor: default;
}

.ax-dot {
  display: inline-block;
  flex-shrink: 0;
  width: 6px;
  height: 6px;
  border-radius: 999px;
  background: var(--text-faint);
}

.ax-dot.is-on {
  background: var(--accent-ink);
}

.ax-dot.is-warn {
  background: var(--amber);
}

.ax-dot.is-off {
  background: var(--border-strong);
}

.ax-empty {
  padding: 18px 12px;
  font-size: 12px;
  color: var(--text-faint);
  text-align: center;
}

.ax-input {
  height: 28px;
  width: 100%;
  padding: 0 9px;
  border: 1px solid var(--border-default);
  border-radius: 6px;
  background: var(--bg-surface);
  font-family: inherit;
  font-size: 12px;
  color: var(--text-primary);
}

.ax-input:focus {
  border-color: var(--accent-ink);
  outline: none;
}
</style>
