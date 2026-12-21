<script setup lang="ts">
import { useQuery, useQueryClient } from '@tanstack/vue-query'
import { Download, Eraser, RefreshCw, ScrollText, Search } from 'lucide-vue-next'
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { toast } from 'vue-sonner'
import {
  clearLogs,
  exportLogsText,
  fetchLogs,
} from '@/api/modules/settings'
import { queryKeys } from '@/api/queryKeys'
import { confirm } from '@/components/common/confirm-dialog/useConfirm'
import { redactJson } from '@/features/accounts/shared/redact'
import { downloadJson, downloadText } from '@/lib/download'
import { dayjs, formatDateTime } from '@/lib/format'

const LEVELS = [
  { value: '', label: '全部' },
  { value: 'ERROR', label: 'ERROR' },
  { value: 'WARN', label: 'WARN' },
  { value: 'INFO', label: 'INFO' },
] as const

const queryClient = useQueryClient()
const level = ref('')
const searchInput = ref('')
const search = ref('')
let searchTimer: ReturnType<typeof setTimeout> | null = null

function clearSearchTimer(): void {
  if (searchTimer !== null) {
    clearTimeout(searchTimer)
    searchTimer = null
  }
}

watch(searchInput, (value) => {
  clearSearchTimer()
  const next = value.trim()
  if (next === '') {
    search.value = ''
    return
  }
  searchTimer = setTimeout(() => {
    search.value = next
    searchTimer = null
  }, 200)
})

const logParams = computed(() => {
  const params: { limit: number, level?: string, search?: string } = { limit: 100 }
  if (level.value !== '') {
    params.level = level.value
  }
  if (search.value !== '') {
    params.search = search.value
  }
  return params
})

const logsQuery = useQuery({
  queryKey: computed(() => queryKeys.settings.logs(logParams.value)),
  queryFn: () => fetchLogs(logParams.value),
})

const logs = computed(() => logsQuery.data.value ?? null)

function exportDiagnostics(): void {
  const stamp = dayjs().format('YYYYMMDD-HHmmss')
  downloadJson(redactJson({
    generatedAt: dayjs().toISOString(),
    total: logs.value?.total ?? 0,
    logs: logs.value?.items ?? [],
  }), `muxpool2api-diagnostics-${stamp}.json`)
}

const LEVEL_TONE: Record<string, string> = {
  error: 'is-error',
  warn: 'is-warn',
  warning: 'is-warn',
  info: 'is-info',
  debug: 'is-debug',
  trace: 'is-debug',
}

function levelClass(itemLevel: string): string {
  return LEVEL_TONE[itemLevel] ?? 'is-debug'
}

// ------------------------------------------------------------------ 日志运维
const exporting = ref(false)
const clearing = ref(false)

async function exportLogs(): Promise<void> {
  if (exporting.value) {
    return
  }
  exporting.value = true
  try {
    const { text, filename } = await exportLogsText()
    downloadText(text, filename || `muxpool2api-logs-${dayjs().format('YYYYMMDD-HHmmss')}.log`)
    toast.success('已导出脱敏日志')
  }
  catch (error) {
    toast.error(error instanceof Error
      ? error.message
      : '导出失败')
  }
  finally {
    exporting.value = false
  }
}

async function clearAll(): Promise<void> {
  if (clearing.value) {
    return
  }
  const accepted = await confirm({
    title: '清空全部日志？',
    description: '将清空当前内存环形缓冲中的运行日志；此操作不可撤销。',
    confirmText: '清空日志',
    danger: true,
  })
  if (!accepted) {
    return
  }
  clearing.value = true
  try {
    await clearLogs()
    await queryClient.invalidateQueries({
      queryKey: ['settings', 'logs'],
    })
    toast.success('日志已清空')
  }
  catch (error) {
    toast.error(error instanceof Error
      ? error.message
      : '清空失败')
  }
  finally {
    clearing.value = false
  }
}

onBeforeUnmount(() => {
  clearSearchTimer()
})
</script>

<template>
  <div class="mp-stack">
    <section class="mp-panel">
      <header class="mp-panel-head">
        <h2 class="mp-panel-title">
          <ScrollText aria-hidden="true" />
          最近日志
          <span v-if="logs" class="mp-badge">
            共 {{ logs.total }} 条
          </span>
        </h2>
        <div class="mp-panel-actions">
          <div class="mp-tabs" role="group" aria-label="日志级别">
            <button
              v-for="item in LEVELS"
              :key="item.value || 'all'"
              type="button"
              class="mp-tab"
              :class="{ 'is-active': level === item.value }"
              :aria-pressed="level === item.value"
              @click="level = item.value"
            >
              {{ item.label }}
            </button>
          </div>
          <div class="sx-search">
            <Search aria-hidden="true" />
            <input
              v-model="searchInput"
              type="search"
              class="mp-input is-search"
              placeholder="搜索日志内容"
              aria-label="搜索日志"
            >
          </div>
          <button type="button" class="mp-btn is-compact" :disabled="exporting" @click="exportLogs">
            <Download aria-hidden="true" />
            {{ exporting ? '导出中…' : '导出 .log' }}
          </button>
          <button type="button" class="mp-btn is-compact" @click="exportDiagnostics">
            <Download aria-hidden="true" />
            脱敏 JSON
          </button>
          <button type="button" class="mp-btn is-compact" :disabled="clearing" @click="clearAll">
            <Eraser aria-hidden="true" />
            {{ clearing ? '清空中…' : '清空' }}
          </button>
          <button type="button" class="mp-btn is-compact" :disabled="logsQuery.isFetching.value" @click="logsQuery.refetch()">
            <RefreshCw aria-hidden="true" />
            刷新
          </button>
        </div>
      </header>

      <div class="mp-panel-body">
        <div v-if="logsQuery.isPending.value" class="mp-skeleton" style="height: 160px" />
        <p v-else-if="logsQuery.isError.value" class="mp-field-error">
          读取失败：{{ logsQuery.error.value instanceof Error ? logsQuery.error.value.message : '未知错误' }}
        </p>
        <div v-else-if="!logs || logs.items.length === 0" class="sx-empty">
          <p class="sx-empty-title">
            暂无日志
          </p>
          <p class="sx-empty-desc">
            {{ level !== '' || search !== '' ? '当前筛选条件下没有匹配记录。' : '后端还没有写入任何运行日志。' }}
          </p>
        </div>
        <div v-else class="sx-log-list">
          <div v-for="entry in logs.items" :key="entry.id" class="sx-log-row">
            <span class="sx-log-time">{{ formatDateTime(entry.at) }}</span>
            <span class="sx-log-level" :class="levelClass(entry.level)">{{ entry.level.toUpperCase() }}</span>
            <span v-if="entry.tag" class="sx-log-tag">{{ entry.tag }}</span>
            <span class="sx-log-msg">{{ entry.message }}</span>
          </div>
        </div>
      </div>

      <footer class="mp-panel-foot">
        <span>导出内容已自动脱敏，不含密码、Key 明文与令牌。</span>
      </footer>
    </section>
  </div>
</template>

<style scoped>
.sx-empty {
  padding: 18px 12px;
  border: 1px dashed var(--border-default);
  border-radius: 6px;
  text-align: center;
}

.sx-empty-desc {
  margin-top: 3px;
  font-size: 11px;
  color: var(--text-muted);
}

.sx-empty-title {
  font-size: 12px;
  font-weight: 500;
  color: var(--text-secondary);
}

.sx-search {
  position: relative;
  width: 200px;
}

.sx-search svg {
  position: absolute;
  top: 50%;
  left: 8px;
  width: 12px;
  height: 12px;
  color: var(--text-faint);
  transform: translateY(-50%);
  pointer-events: none;
}

.mp-input.is-search {
  padding-left: 26px;
}

.sx-log-list {
  min-height: 220px;
  max-height: calc(100vh - 250px);
  border: 1px solid var(--border-subtle);
  border-radius: 6px;
  background: var(--bg-surface);
  overflow-y: auto;
}

.sx-log-row {
  display: flex;
  align-items: baseline;
  gap: 8px;
  padding: 4px 9px;
  border-bottom: 1px solid var(--border-subtle);
  font-family: var(--font-mono);
  font-size: 11px;
}

.sx-log-row:last-child {
  border-bottom: none;
}

.sx-log-time {
  flex-shrink: 0;
  font-variant-numeric: tabular-nums;
  color: var(--text-faint);
}

.sx-log-level {
  flex-shrink: 0;
  width: 46px;
  font-weight: 600;
  font-size: 10px;
  color: var(--text-muted);
}

.sx-log-level.is-warn {
  color: var(--amber);
}

.sx-log-level.is-error {
  color: var(--red);
}

.sx-log-tag {
  flex-shrink: 0;
  padding: 0 4px;
  border-radius: 4px;
  background: var(--bg-sunken);
  font-size: 10px;
  color: var(--text-faint);
}

.sx-log-msg {
  flex: 1;
  min-width: 0;
  color: var(--text-secondary);
  overflow-wrap: anywhere;
}
</style>
