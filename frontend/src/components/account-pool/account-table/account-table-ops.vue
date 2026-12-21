<script setup lang="ts">
import type { ActionSpec } from '@/features/accounts/actions'
import type { NormalizedAccount } from '@/features/accounts/types'
import { Pencil, Play, Power, RefreshCw, Zap } from 'lucide-vue-next'

/** 行内操作列：切换启用、备注、测试、刷新与「更多」入口。 */
defineProps<{
  account: NormalizedAccount
  toggleSpec?: ActionSpec
  testSpec?: ActionSpec
  refreshSpec?: ActionSpec
  refreshLabel: string
  busy: boolean
  inspectOpen: boolean
  noteEnabled: boolean
}>()

const emit = defineEmits<{
  (event: 'run', spec?: ActionSpec): void
  (event: 'editNote'): void
  (event: 'openInspector', anchor: MouseEvent): void
}>()
</script>

<template>
  <div class="ap-ops">
    <button
      v-if="toggleSpec"
      type="button"
      class="ap-op"
      :class="account.enabled ? 'ap-op-off' : 'ap-op-enable'"
      :disabled="busy"
      @click.stop="emit('run', toggleSpec)"
    >
      <Power v-if="account.enabled" :size="12" />
      <Play v-else :size="12" />
      {{ toggleSpec.label }}
    </button>
    <button
      type="button"
      class="ap-op"
      :disabled="busy || !noteEnabled"
      @click.stop="emit('editNote')"
    >
      <Pencil :size="12" />
      备注
    </button>
    <button
      type="button"
      class="ap-op"
      :disabled="busy || !testSpec"
      @click.stop="emit('run', testSpec)"
    >
      <Zap :size="12" />
      测试
    </button>
    <button
      type="button"
      class="ap-op"
      :disabled="busy || !refreshSpec"
      @click.stop="emit('run', refreshSpec)"
    >
      <RefreshCw :size="12" />
      {{ refreshLabel }}
    </button>
    <button
      type="button"
      class="ap-op ap-op-more"
      :class="{ 'is-open': inspectOpen }"
      aria-label="更多操作"
      @click.stop="emit('openInspector', $event)"
    >
      ⋯
    </button>
  </div>
</template>

<style scoped>
/* Unified 28px Mac-Native Segmented Action Bar */
.ap-ops {
  display: inline-flex;
  align-items: stretch;
  height: 28px;
  border-radius: 6px;
  overflow: hidden;
  background: var(--bg-surface);
  border: 1px solid var(--border-default);
  box-shadow: var(--shadow-xs);
  transition: border-color 0.14s, box-shadow 0.14s;
}

.ap-table tbody tr:hover .ap-ops,
.ap-table tbody tr.is-inspecting .ap-ops {
  border-color: var(--border-strong);
  box-shadow: var(--shadow-sm);
}

.ap-op {
  height: 100%;
  padding: 0 8.5px;
  border-right: 1px solid var(--border-subtle);
  background: transparent;
  color: var(--text-secondary);
  font-size: 12px;
  font-weight: 500;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: 4px;
  cursor: pointer;
  white-space: nowrap;
  transition: background 0.12s, color 0.12s;
}

.ap-op svg {
  color: var(--text-faint);
  flex-shrink: 0;
  transition: color 0.12s;
}

.ap-op:last-child {
  border-right: 0;
}

.ap-op:hover:not(:disabled) {
  background: var(--bg-hover);
  color: var(--text-strong);
}

.ap-op:hover:not(:disabled) svg {
  color: var(--text-primary);
}

.ap-op:disabled {
  opacity: 0.45;
  cursor: default;
}

.ap-op-enable {
  color: var(--emerald);
  background: color-mix(in srgb, var(--emerald) 7%, var(--bg-surface));
}

.ap-op-enable svg {
  color: var(--emerald);
}

.ap-op-enable:hover:not(:disabled) {
  background: color-mix(in srgb, var(--emerald) 14%, var(--bg-surface));
  color: var(--emerald);
}

.ap-op-off:hover:not(:disabled) {
  background: color-mix(in srgb, var(--amber) 10%, var(--bg-surface));
  color: var(--amber);
}

.ap-op-off:hover:not(:disabled) svg {
  color: var(--amber);
}

.ap-op-more {
  width: 28px;
  padding: 0;
  background: var(--bg-subtle);
  color: var(--text-muted);
}

.ap-op-more.is-open,
.ap-op-more:hover:not(:disabled) {
  background: var(--bg-active-pill);
  color: var(--text-strong);
}
</style>
