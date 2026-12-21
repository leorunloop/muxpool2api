<script setup lang="ts">
import type { AgentClient } from '@/features/agents/types'
import { computed, ref } from 'vue'
import { formatDateTime } from '@/lib/format'

const props = defineProps<{
  client: AgentClient
  expectedBaseUrl: string
  applying: boolean
  restoring: boolean
}>()

const emit = defineEmits<{
  apply: [id: string]
  restore: [id: string]
}>()

const CLIENT_DESCS: Record<string, string> = {
  'claude-code': '写入 ANTHROPIC_BASE_URL 与鉴权环境变量',
  'codex': '写入模型供应商配置与鉴权文件',
  'opencode': '注册 OpenAI 兼容供应商与模型清单',
  'dsh': '写入 profile 补丁层，保留原有 settings.yaml',
  'crush': '写入供应商配置与模型清单',
  'zcode': '写入供应商配置（写入前请先退出 ZCode）',
}

const pathsExpanded = ref(false)

function normalizeBaseUrl(raw: string, protocol: AgentClient['protocol']): string {
  const trimmed = raw.trim().replace(/\/+$/, '')
  if (!trimmed) {
    return ''
  }
  if (protocol === 'anthropic') {
    return trimmed.replace(/\/v1$/i, '')
  }
  return /\/v1$/i.test(trimmed)
    ? trimmed
    : `${trimmed}/v1`
}

const protocolLabel = computed(() => (props.client.protocol === 'anthropic'
  ? 'Anthropic'
  : 'OpenAI'))

const localizedDesc = computed(() => {
  const preset = CLIENT_DESCS[props.client.id]
  if (preset) {
    return preset
  }
  return props.client.desc
})

const isStale = computed(() => {
  const appliedUrl = props.client.applied?.baseUrl ?? ''
  if (!appliedUrl || !props.expectedBaseUrl) {
    return false
  }
  return normalizeBaseUrl(appliedUrl, props.client.protocol)
    !== normalizeBaseUrl(props.expectedBaseUrl, props.client.protocol)
})

const needsAttention = computed(() => isStale.value || Boolean(props.client.applied?.externalChange))

const status = computed(() => {
  if (props.client.applied) {
    if (isStale.value) {
      return { label: '地址已变更', tone: 'is-warn', dot: true }
    }
    return { label: '已配置', tone: 'is-ok', dot: true }
  }
  if (props.client.installed) {
    return { label: '已安装', tone: 'is-installed', dot: true }
  }
  return { label: '未检测到', tone: 'is-missing', dot: false }
})

const applyLabel = computed(() => (props.client.applied ? '重新应用' : '一键配置'))
const usePrimaryCta = computed(() => props.client.installed && needsAttention.value)

const primaryPath = computed(() => props.client.configPaths[0] ?? '')
const extraPathCount = computed(() => Math.max(0, props.client.configPaths.length - 1))

function togglePaths(): void {
  pathsExpanded.value = !pathsExpanded.value
}
</script>

<template>
  <tr
    class="ax-client"
    :class="{ 'is-muted': !client.installed && !client.applied }"
  >
    <td>
      <div class="ax-name-cell">
        <div class="ax-name-line">
          <span class="ax-client-title" :title="client.label">{{ client.label }}</span>
          <span class="ax-proto">{{ protocolLabel }}</span>
        </div>
        <span v-if="localizedDesc" class="ax-desc" :title="localizedDesc">{{ localizedDesc }}</span>
        <div v-if="primaryPath" class="ax-paths">
          <div class="ax-path-inline">
            <span class="ax-path" :title="primaryPath">{{ primaryPath }}</span>
            <span
              v-if="extraPathCount > 0"
              role="button"
              tabindex="0"
              class="ax-paths-toggle"
              @click="togglePaths"
              @keydown.enter.prevent="togglePaths"
              @keydown.space.prevent="togglePaths"
            >{{ pathsExpanded ? '收起' : `+${extraPathCount}` }}</span>
          </div>
          <template v-if="pathsExpanded && extraPathCount > 0">
            <span
              v-for="path in client.configPaths.slice(1)"
              :key="path"
              class="ax-path"
              :title="path"
            >{{ path }}</span>
          </template>
        </div>
      </div>
    </td>

    <td>
      <div v-if="client.applied" class="ax-applied-cell">
        <div class="ax-applied-url-line">
          <span
            class="ax-applied-url"
            :class="{ 'is-stale': isStale }"
            :title="client.applied.baseUrl || '—'"
          >{{ client.applied.baseUrl || '—' }}</span>
        </div>
        <span class="ax-applied-meta" :title="`${client.applied.model || '(未指定)'} · ${formatDateTime(client.applied.at, 'YYYY-MM-DD HH:mm:ss')}`">
          {{ client.applied.model || '(未指定)' }} · {{ formatDateTime(client.applied.at, 'MM-DD HH:mm') }}
        </span>
        <span v-if="client.applied.externalChange" class="ax-ext-warn">
          检测到配置文件在应用后被外部修改
        </span>
      </div>
      <span v-else class="ax-dash">—</span>
    </td>

    <td>
      <span class="mp-status" :class="status.tone">
        <span v-if="status.dot" class="mp-status-dot" />
        {{ status.label }}
      </span>
    </td>

    <td class="is-ops">
      <div class="ax-ops">
        <button
          type="button"
          class="mp-btn is-sm"
          :class="{ 'is-primary': usePrimaryCta }"
          :disabled="!client.installed || applying || restoring"
          :title="client.installed ? '' : '未检测到该客户端'"
          @click="emit('apply', client.id)"
        >
          {{ applying ? '写入中…' : applyLabel }}
        </button>
        <button
          v-if="client.configured || client.applied"
          type="button"
          class="mp-btn is-sm is-ghost ax-btn-restore"
          :disabled="applying || restoring"
          @click="emit('restore', client.id)"
        >
          {{ restoring ? '还原中…' : '还原' }}
        </button>
      </div>
    </td>
  </tr>
</template>

<style scoped>
.ax-client td {
  padding-top: 10px;
  padding-bottom: 10px;
  vertical-align: top;
}

.ax-name-cell {
  display: flex;
  flex-direction: column;
  gap: 2px;
  min-width: 0;
}

.ax-name-line {
  display: flex;
  align-items: baseline;
  gap: 7px;
  min-width: 0;
}

.ax-client-title {
  overflow: hidden;
  font-size: 13px;
  font-weight: 600;
  color: var(--text-strong);
  white-space: nowrap;
  text-overflow: ellipsis;
}

.ax-proto {
  flex-shrink: 0;
  font-family: var(--font-mono);
  font-size: 10.5px;
  color: var(--text-faint);
}

.ax-desc {
  overflow: hidden;
  font-size: 12px;
  color: var(--text-secondary);
  white-space: nowrap;
  text-overflow: ellipsis;
}

.ax-paths {
  display: flex;
  flex-direction: column;
  gap: 1px;
  margin-top: 1px;
  min-width: 0;
}

.ax-path-inline {
  display: flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
}

.ax-path {
  overflow: hidden;
  font-family: var(--font-mono);
  font-size: 11px;
  color: var(--text-faint);
  white-space: nowrap;
  text-overflow: ellipsis;
}

.ax-paths-toggle {
  flex-shrink: 0;
  font-family: var(--font-mono);
  font-size: 10.5px;
  color: var(--text-muted);
  cursor: pointer;
  user-select: none;
}

.ax-paths-toggle:hover {
  color: var(--text-primary);
  text-decoration: underline;
}

.ax-applied-cell {
  display: flex;
  flex-direction: column;
  gap: 2px;
  min-width: 0;
}

.ax-applied-url-line {
  display: flex;
  align-items: center;
  min-width: 0;
}

.ax-applied-url {
  overflow: hidden;
  font-family: var(--font-mono);
  font-size: 11.5px;
  color: var(--text-primary);
  white-space: nowrap;
  text-overflow: ellipsis;
}

.ax-applied-url.is-stale {
  color: var(--amber);
  font-weight: 500;
}

.ax-applied-meta {
  overflow: hidden;
  font-family: var(--font-mono);
  font-size: 11px;
  color: var(--text-faint);
  white-space: nowrap;
  text-overflow: ellipsis;
}

.ax-ext-warn {
  font-size: 11px;
  color: var(--amber);
}

.ax-dash {
  color: var(--text-faint);
}

.mp-status.is-ok {
  color: var(--emerald);
}

.mp-status.is-warn {
  color: var(--amber);
}

.mp-status.is-installed {
  color: var(--text-secondary);
}

.mp-status.is-missing {
  color: var(--text-faint);
  font-weight: 400;
}

.ax-ops {
  display: inline-flex;
  align-items: center;
  justify-content: flex-end;
  gap: 4px;
  width: 100%;
}

.ax-btn-restore {
  color: var(--text-muted);
}

.ax-btn-restore:hover:not(:disabled) {
  background: color-mix(in srgb, var(--red) 8%, transparent);
  color: var(--red);
}
</style>
