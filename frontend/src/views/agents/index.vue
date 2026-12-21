<script setup lang="ts">
import type { AgentClient } from '@/features/agents/types'
import { useMutation, useQuery, useQueryClient } from '@tanstack/vue-query'
import { ArrowRight, Bot, Link2, SlidersHorizontal, Terminal } from 'lucide-vue-next'
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useRouter } from 'vue-router'
import { toast } from 'vue-sonner'
import { applyAgent, fetchAgentsOverview, restoreAgent, saveModelSelection } from '@/api/modules/agents'
import { queryKeys } from '@/api/queryKeys'
import ClientCard from '@/components/agents/client-card/index.vue'
import ManualConfig from '@/components/agents/manual-config/index.vue'
import ModelSelectionDialog from '@/components/agents/model-selection-dialog/index.vue'
import { confirm } from '@/components/common/confirm-dialog/useConfirm'
import Select from '@/components/ui/select/index.vue'
import { useRowActionLock } from '@/composables/useRowActionLock'
import { pickedModelIds } from '@/features/agents/normalize'
import { useTopbarStore } from '@/stores/topbar'

const router = useRouter()
const topbar = useTopbarStore()
const queryClient = useQueryClient()
const { isLocked, run } = useRowActionLock()

// ------------------------------------------------------------------ 查询
const overviewQuery = useQuery({
  queryKey: queryKeys.agents.overview,
  queryFn: fetchAgentsOverview,
})

const data = computed(() => overviewQuery.data.value ?? null)
const enabled = computed(() => data.value?.enabled === true)
const clients = computed<AgentClient[]>(() => data.value?.clients ?? [])
const models = computed(() => data.value?.models ?? [])
const keys = computed(() => data.value?.keys ?? [])
const enabledKeys = computed(() => keys.value.filter(key => key.enabled))
const pickedModels = computed(() => pickedModelIds(data.value))

const configuredCount = computed(() => clients.value.filter(client => client.applied).length)
const installedCount = computed(() => clients.value.filter(client => client.installed).length)
const uninstalledCount = computed(() => Math.max(0, clients.value.length - installedCount.value))

const busy = computed(() => overviewQuery.isFetching.value)

function refreshAll(): void {
  void overviewQuery.refetch()
}

// ------------------------------------------------------------------ 连接配置
const baseUrl = ref('')
const baseUrlTouched = ref(false)
const keyId = ref('')
const keyIdTouched = ref(false)
const defaultModel = ref('')
const selectionOpen = ref(false)

const origin = computed(() => window.location.origin)

/** 只有用户没改过时才回填默认网关地址与首选可用自定义 Key。 */
watch(data, (value) => {
  if (!value) {
    return
  }
  if (!baseUrlTouched.value) {
    const fallback = `${origin.value}/v1`
    baseUrl.value = value.gatewayBaseUrl || fallback
  }
  if (!keyIdTouched.value && value.authRequired && !value.globalKeySet) {
    const firstEnabled = value.keys.find(item => item.enabled)
    if (firstEnabled) {
      keyId.value = firstEnabled.id
    }
  }
}, { immediate: true })

/** 默认模型只能从「已勾选」的模型里选；清单变了就把失效的选择清掉。 */
watch(pickedModels, (ids) => {
  if (defaultModel.value && !ids.includes(defaultModel.value)) {
    defaultModel.value = ''
  }
})

function onBaseUrlInput(): void {
  baseUrlTouched.value = true
}

function onKeyIdChange(value: string | number): void {
  keyIdTouched.value = true
  keyId.value = String(value)
}

const keyHint = computed(() => {
  if (!data.value || !data.value.authRequired || data.value.globalKeySet || keyId.value !== '') {
    return ''
  }
  return enabledKeys.value.length > 0
    ? '网关已开启鉴权且未设置全局 Key，请改选自定义 Key 或前往「API Key」页配置。'
    : '网关已开启鉴权且尚未配置可用 Key，请先前往「API Key」页新增。'
})

const authStatusLabel = computed(() => {
  if (!data.value) {
    return '—'
  }
  if (data.value.globalKeySet) {
    return '已设全局 Key'
  }
  if (!data.value.authRequired) {
    return '免鉴权'
  }
  if (enabledKeys.value.length > 0) {
    return '自定义 Key'
  }
  return '需配置 Key'
})

const authStatusTone = computed(() => {
  if (!data.value) {
    return ''
  }
  if (data.value.globalKeySet || !data.value.authRequired || enabledKeys.value.length > 0) {
    return 'is-live'
  }
  return 'is-off'
})

const authStatusSub = computed(() => {
  if (!keys.value.length) {
    return '自定义 Key 0 个'
  }
  if (enabledKeys.value.length === keys.value.length) {
    return `自定义 Key ${keys.value.length} 个可用`
  }
  return `自定义 Key ${enabledKeys.value.length} / ${keys.value.length} 可用`
})

function contextLabel(window: number | null): string {
  if (!window) {
    return ''
  }
  return window >= 1000
    ? `${Math.round(window / 1000)}K ctx`
    : `${window} ctx`
}

const keyOptions = computed(() => [
  { value: '', label: '全局 API Key' },
  ...keys.value.map(key => ({
    value: key.id,
    label: `${key.name || key.id}${key.realm
      ? ` · ${key.realm}`
      : ''}${key.enabled ? '' : '（已停用）'}`,
    disabled: !key.enabled,
  })),
])

const modelOptions = computed(() => [
  { value: '', label: '(不指定模型)' },
  ...models.value
    .filter(item => pickedModels.value.includes(item.id))
    .map(model => ({
      value: model.id,
      label: `${model.id}${model.contextWindow
        ? ` (${contextLabel(model.contextWindow)})`
        : ''}`,
    })),
])

// ------------------------------------------------------------------ 降级态与目标地址
/** 手动地址给的是网关自身的 origin：开发时前端与网关不同源，不能用 location.origin。 */
const gatewayOrigin = computed(() => {
  const base = data.value?.gatewayBaseUrl
  if (base) {
    try {
      return new URL(base).origin
    }
    catch {
      // 后端给的不是合法 URL 时退回当前 origin
    }
  }
  return origin.value
})

const openaiUrl = computed(() => `${gatewayOrigin.value}/v1`)
const anthropicUrl = computed(() => gatewayOrigin.value)

const expectedBaseUrl = computed(() => baseUrl.value.trim() || openaiUrl.value)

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

function isClientStale(client: AgentClient): boolean {
  const appliedUrl = client.applied?.baseUrl ?? ''
  if (!appliedUrl || !expectedBaseUrl.value) {
    return false
  }
  return normalizeBaseUrl(appliedUrl, client.protocol)
    !== normalizeBaseUrl(expectedBaseUrl.value, client.protocol)
}

function clientPriority(client: AgentClient): number {
  if (isClientStale(client) || client.applied?.externalChange) {
    return 0
  }
  if (client.applied) {
    return 1
  }
  if (client.installed) {
    return 2
  }
  return 3
}

const staleCount = computed(() => clients.value.filter(isClientStale).length)

const sortedClients = computed(() => [...clients.value].sort((a, b) => clientPriority(a) - clientPriority(b)))

const configuredSub = computed(() => {
  if (staleCount.value > 0) {
    return `其中 ${staleCount.value} 个地址已变更`
  }
  return configuredCount.value ? '配置已写入客户端' : '尚未写入任何客户端'
})

// ------------------------------------------------------------------ 顶栏
const statusText = computed(() => {
  if (!data.value) {
    return overviewQuery.isError.value ? '加载失败' : '检测中…'
  }
  if (!enabled.value) {
    return '仅限本机访问'
  }
  return `本机可用 · 已配置 ${configuredCount.value}/${clients.value.length}`
})

const statusTone = computed<'live' | 'fallback' | 'muted'>(() => {
  if (!data.value) {
    return overviewQuery.isError.value ? 'fallback' : 'muted'
  }
  return enabled.value ? 'live' : 'muted'
})

watch([statusText, statusTone], () => {
  topbar.setActions({
    statusText: statusText.value,
    statusTone: statusTone.value,
    refresh: refreshAll,
    busy,
  })
}, { immediate: true })

onBeforeUnmount(() => {
  topbar.clearActions()
})

// ------------------------------------------------------------------ 写入 / 还原
function errorMessage(error: unknown): string {
  return error instanceof Error
    ? error.message
    : String(error)
}

const applyMutation = useMutation({
  mutationFn: applyAgent,
})

const restoreMutation = useMutation({
  mutationFn: (clientId: string) => restoreAgent(clientId),
})

const selectionMutation = useMutation({
  mutationFn: (ids: string[]) => saveModelSelection(ids),
})

async function invalidateAgents(): Promise<void> {
  await Promise.all([
    queryClient.invalidateQueries({ queryKey: queryKeys.agents.overview }),
    queryClient.invalidateQueries({ queryKey: queryKeys.settings.agents }),
  ])
}

function validatesBaseUrl(): boolean {
  const value = baseUrl.value.trim()
  if (!value) {
    toast.error('请先填写网关地址')
    return false
  }
  if (!/^https?:\/\//i.test(value)) {
    toast.error('网关地址必须以 http:// 或 https:// 开头')
    return false
  }
  return true
}

async function onApply(clientId: string): Promise<void> {
  const client = clients.value.find(item => item.id === clientId)
  if (!client) {
    return
  }
  if (!validatesBaseUrl()) {
    return
  }
  const embedsModels = data.value?.modelEmbeddingClients.includes(clientId) ?? false
  if (embedsModels && !pickedModels.value.length) {
    toast.warning('请先勾选至少一个模型再配置该客户端')
    return
  }
  if (client.applied?.externalChange) {
    const ok = await confirm({
      title: `覆盖「${client.label}」的配置？`,
      description: '配置文件在应用后被外部修改过，重新应用将覆盖这些改动，是否继续？',
      confirmText: '继续应用',
      danger: true,
    })
    if (!ok) {
      return
    }
  }
  await run(`apply:${clientId}`, async () => {
    try {
      const result = await applyMutation.mutateAsync({
        clientId,
        baseUrl: baseUrl.value.trim(),
        keyId: keyId.value,
        model: defaultModel.value,
        models: pickedModels.value,
      })
      toast.success(`已配置「${result.label || client.label}」，原配置已备份`)
      for (const warning of result.warnings) {
        toast.warning(warning)
      }
      await invalidateAgents()
    }
    catch (error) {
      toast.error(`配置失败：${errorMessage(error)}`)
    }
  })
}

async function onRestore(clientId: string): Promise<void> {
  const client = clients.value.find(item => item.id === clientId)
  if (!client) {
    return
  }
  const ok = await confirm({
    title: `还原「${client.label}」的原始配置？`,
    description: '将恢复成一键配置之前的备份文件，应用之后的外部改动会一并丢失。',
    confirmText: '还原',
    danger: true,
  })
  if (!ok) {
    return
  }
  await run(`restore:${clientId}`, async () => {
    try {
      const result = await restoreMutation.mutateAsync(clientId)
      const parts = [`还原 ${result.restored.length} 个文件`]
      if (result.deleted.length) {
        parts.push(`删除 ${result.deleted.length} 个新增文件`)
      }
      toast.success(`已还原「${result.label || client.label}」：${parts.join('，')}`)
      await invalidateAgents()
    }
    catch (error) {
      toast.error(`还原失败：${errorMessage(error)}`)
    }
  })
}

// ------------------------------------------------------------------ 模型清单
async function onSaveSelection(ids: string[]): Promise<void> {
  try {
    await selectionMutation.mutateAsync(ids)
    toast.success(ids.length
      ? `模型清单已保存（${ids.length} 个）`
      : '模型清单已清空')
    selectionOpen.value = false
    await invalidateAgents()
  }
  catch (error) {
    toast.error(`保存模型清单失败：${errorMessage(error)}`)
  }
}
</script>

<template>
  <div class="ax-page">
    <!-- 本机可用：KPI + 左右分栏工作区（左侧配置与手动参考 + 右侧客户端真表格） -->
    <template v-if="enabled">
      <div class="mp-metrics ax-kpi-grid">
        <div class="mp-metric ax-kpi">
          <span class="mp-metric-head ax-kpi-label">已配置客户端</span>
          <span class="mp-metric-value" :class="configuredCount ? 'is-live' : ''">{{ configuredCount }} / {{ clients.length }}</span>
          <span class="mp-metric-sub" :class="{ 'is-warn': staleCount > 0 }">{{ configuredSub }}</span>
        </div>
        <div class="mp-metric ax-kpi">
          <span class="mp-metric-head ax-kpi-label">已检测客户端</span>
          <span class="mp-metric-value">{{ installedCount }} / {{ clients.length }}</span>
          <span class="mp-metric-sub">{{ uninstalledCount ? `未检测到 ${uninstalledCount} 个` : '全部检测到' }}</span>
        </div>
        <div class="mp-metric ax-kpi">
          <span class="mp-metric-head ax-kpi-label">写入模型清单</span>
          <span class="mp-metric-value">{{ data?.modelsConfigured ? `${pickedModels.length} / ${models.length}` : `全部 (${models.length})` }}</span>
          <span class="mp-metric-sub">{{ data?.modelsConfigured ? '仅勾选的模型会写进客户端' : '尚未保存勾选，默认写全部模型' }}</span>
        </div>
        <div class="mp-metric ax-kpi">
          <span class="mp-metric-head ax-kpi-label">网关鉴权</span>
          <span class="mp-metric-value" :class="authStatusTone">
            {{ authStatusLabel }}
          </span>
          <span class="mp-metric-sub">{{ authStatusSub }}</span>
        </div>
      </div>

      <div class="ax-workspace">
        <aside class="mp-panel mp-panel-col ax-card ax-side">
          <header class="mp-panel-head ax-card-head">
            <div class="mp-panel-title">
              <Link2 />
              连接配置
            </div>
          </header>
          <div class="ax-side-body">
            <div class="ax-side-form">
              <label class="mp-field">
                <span class="mp-field-label">Base URL</span>
                <input
                  v-model="baseUrl"
                  class="mp-input is-sm is-mono"
                  spellcheck="false"
                  autocomplete="off"
                  placeholder="http://127.0.0.1:8790/v1"
                  @input="onBaseUrlInput"
                >
              </label>
              <label class="mp-field">
                <span class="mp-field-label">API Key</span>
                <Select
                  :model-value="keyId"
                  :options="keyOptions"
                  trigger-class="w-full"
                  @update:model-value="onKeyIdChange"
                />
              </label>
              <label class="mp-field">
                <span class="mp-field-label">默认模型</span>
                <Select
                  :model-value="defaultModel"
                  :options="modelOptions"
                  trigger-class="w-full"
                  @update:model-value="(value) => { defaultModel = String(value) }"
                />
              </label>
              <div v-if="keyHint" class="ax-hint-row">
                <p class="ax-hint is-warn">
                  {{ keyHint }}
                </p>
                <button type="button" class="ax-inline-link" @click="router.push('/keys')">
                  前往设置
                  <ArrowRight />
                </button>
              </div>
            </div>

            <div class="ax-manual-section">
              <div class="ax-section-title">
                <Terminal />
                手动配置参考
              </div>
              <ManualConfig :openai-url="openaiUrl" :anthropic-url="anthropicUrl" :stacked="true" />
            </div>
          </div>
          <footer class="mp-footer">
            <span>写入前自动备份原配置文件</span>
          </footer>
        </aside>

        <section class="mp-panel mp-panel-col ax-card ax-main">
          <header class="mp-panel-head ax-card-head">
            <div class="mp-panel-title">
              <Bot />
              本地客户端
            </div>
            <button type="button" class="mp-btn is-sm is-ghost" @click="selectionOpen = true">
              <SlidersHorizontal />
              配置写入模型 · {{ pickedModels.length }}
            </button>
          </header>

          <div v-if="overviewQuery.isPending.value" class="ax-table-skeleton">
            <div v-for="n in 5" :key="n" class="mp-skeleton-row" />
          </div>

          <div v-else-if="sortedClients.length" class="mp-table-scroll">
            <table class="mp-table ax-table">
              <colgroup>
                <col class="ax-col-client">
                <col class="ax-col-applied">
                <col class="ax-col-status">
                <col class="ax-col-ops">
              </colgroup>
              <thead>
                <tr>
                  <th>客户端</th>
                  <th>已写入配置</th>
                  <th>状态</th>
                  <th class="is-num">
                    操作
                  </th>
                </tr>
              </thead>
              <tbody>
                <ClientCard
                  v-for="client in sortedClients"
                  :key="client.id"
                  :client="client"
                  :expected-base-url="expectedBaseUrl"
                  :applying="isLocked(`apply:${client.id}`)"
                  :restoring="isLocked(`restore:${client.id}`)"
                  @apply="onApply"
                  @restore="onRestore"
                />
              </tbody>
            </table>
          </div>

          <div v-else class="mp-empty ax-empty">
            <Bot />
            <span>暂未获取到客户端列表，点右上角「刷新」重新检测。</span>
          </div>

          <footer v-if="sortedClients.length" class="mp-footer">
            <span>共 {{ clients.length }} 个客户端</span>
            <span>已配置 {{ configuredCount }} · 已安装 {{ installedCount }} · 未检测到 {{ uninstalledCount }}</span>
          </footer>
        </section>
      </div>
    </template>

    <!-- 远端访问：只给命令行导出与手动地址 -->
    <template v-else-if="data">
      <section class="mp-panel mp-panel-col ax-card">
        <header class="mp-panel-head ax-card-head">
          <div class="mp-panel-title">
            <Terminal />
            仅限本机访问
          </div>
        </header>
        <div class="ax-remote">
          <p class="ax-remote-reason">
            一键配置要写入网关所在机器的配置文件，当前面板不是从本机打开的，因此不可用。
            <template v-if="data.reason">
              后端返回：<code>{{ data.reason }}</code>
            </template>
          </p>
          <p class="ax-remote-reason">
            请在网关所在机器的浏览器中打开本页，使用一键配置；或按下方「手动配置参考」自行填写客户端配置。
          </p>
        </div>
      </section>

      <section class="mp-panel mp-panel-col ax-card">
        <header class="mp-panel-head ax-card-head">
          <div class="mp-panel-title">
            <Link2 />
            手动配置参考
          </div>
        </header>
        <div class="mp-panel-body ax-card-body">
          <ManualConfig :openai-url="openaiUrl" :anthropic-url="anthropicUrl" />
        </div>
      </section>
    </template>

    <div v-else-if="overviewQuery.isPending.value" class="ax-skeleton" style="height: 160px" />

    <div v-else class="mp-empty is-boxed ax-empty">
      <Bot />
      <span>智能体配置加载失败，点右上角「刷新」重试。</span>
    </div>

    <ModelSelectionDialog
      v-model:open="selectionOpen"
      :models="models"
      :picked="pickedModels"
      :saving="selectionMutation.isPending.value"
      @save="onSaveSelection"
    />
  </div>
</template>

<style scoped src="./agents.css"></style>
