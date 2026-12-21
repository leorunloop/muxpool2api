<script setup lang="ts">
import { Copy } from 'lucide-vue-next'
import { useCopyFeedback } from '@/composables/useCopyFeedback'

defineProps<{
  openaiUrl: string
  anthropicUrl: string
  stacked?: boolean
}>()

const { copy } = useCopyFeedback()
</script>

<template>
  <div class="ax-manual-grid" :class="{ 'is-stacked': stacked }">
    <div class="ax-manual-row">
      <div class="ax-manual-text">
        <span class="ax-manual-label">OpenAI 兼容 Base URL</span>
        <span class="ax-manual-url" :title="openaiUrl">{{ openaiUrl }}</span>
      </div>
      <button
        type="button"
        class="mp-btn is-sm is-ghost ax-copy-btn"
        title="复制地址"
        @click="copy(openaiUrl, 'OpenAI Base URL')"
      >
        <Copy :size="12" aria-hidden="true" />
        复制
      </button>
    </div>
    <div class="ax-manual-row">
      <div class="ax-manual-text">
        <span class="ax-manual-label">Anthropic Messages Base URL</span>
        <span class="ax-manual-url" :title="anthropicUrl">{{ anthropicUrl }}</span>
      </div>
      <button
        type="button"
        class="mp-btn is-sm is-ghost ax-copy-btn"
        title="复制地址（不带 /v1）"
        @click="copy(anthropicUrl, 'Anthropic Base URL')"
      >
        <Copy :size="12" aria-hidden="true" />
        复制
      </button>
    </div>
  </div>
</template>

<style scoped>
.ax-manual-grid {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(260px, 1fr));
  gap: 8px;
}

.ax-manual-grid.is-stacked {
  display: flex;
  flex-direction: column;
}

.ax-manual-row {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
  padding: 8px 10px;
  border: 1px solid var(--border-subtle);
  border-radius: 6px;
  background: var(--bg-subtle);
}

.ax-manual-text {
  display: flex;
  flex: 1;
  flex-direction: column;
  gap: 2px;
  min-width: 0;
}

.ax-manual-label {
  font-size: 11px;
  color: var(--text-muted);
  white-space: nowrap;
}

.ax-manual-url {
  overflow: hidden;
  font-family: var(--font-mono);
  font-size: 11.5px;
  color: var(--text-strong);
  white-space: nowrap;
  text-overflow: ellipsis;
}

.ax-copy-btn {
  flex-shrink: 0;
  gap: 4px;
}

.ax-copy-btn > svg {
  width: 12px;
  height: 12px;
}
</style>
