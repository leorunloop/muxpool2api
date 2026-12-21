<script setup lang="ts">
import { Pause, Play, RefreshCw } from 'lucide-vue-next'
import { computed } from 'vue'

const props = defineProps<{
  enabled: boolean
  lastRun?: string
  nextRun?: string
  runBusy: boolean
  toggleBusy: boolean
}>()

const emit = defineEmits<{
  trigger: []
  toggle: [enabled: boolean]
}>()

function clock(value?: string): string {
  if (!value) {
    return '—'
  }
  const match = /(\d{2}:\d{2})(?::\d{2})?/.exec(value)
  return match?.[1] ?? value
}

const lastLabel = computed(() => clock(props.lastRun))
const nextLabel = computed(() => clock(props.nextRun))
</script>

<template>
  <footer class="flex flex-wrap items-center justify-between gap-2 rounded-b-[8px] border-t border-[var(--border-subtle)] bg-[var(--bg-subtle)] px-4 py-2">
    <div class="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1 text-[12px] leading-none text-[var(--text-muted)]">
      <span class="flex items-center gap-1.5">
        <span class="mp-dot" :style="{ background: enabled ? 'var(--emerald)' : 'var(--amber)' }" />
        后台定时调度器：{{ enabled ? '运行中' : '已暂停' }}
      </span>
      <span class="text-[var(--text-faint)]">| 计划 {{ nextLabel }} · 上次 {{ lastLabel }}</span>
    </div>
    <div class="flex items-center gap-1.5">
      <button
        type="button"
        class="mp-btn mp-btn-sm"
        title="立即执行一轮账号巡检与保活"
        :disabled="runBusy"
        @click="emit('trigger')"
      >
        <RefreshCw :size="12" :stroke-width="2" :class="runBusy ? 'mp-spin' : ''" />
        立即巡检
      </button>
      <button type="button" class="mp-btn mp-btn-sm" :disabled="toggleBusy" @click="emit('toggle', !enabled)">
        <Pause v-if="enabled" :size="12" :stroke-width="2" />
        <Play v-else :size="12" :stroke-width="2" />
        {{ enabled ? '暂停调度' : '恢复调度' }}
      </button>
    </div>
  </footer>
</template>
