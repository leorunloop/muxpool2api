<script setup lang="ts">
import type { ModelCatalogRealm } from '@/api/modules/models'
import type { ChatModel, ModelCatalog } from '@/features/models/types'
import { useMutation, useQuery } from '@tanstack/vue-query'
import { LayoutGrid, RefreshCw, Search, Table2, X } from 'lucide-vue-next'
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { toast } from 'vue-sonner'
import { fetchModels, refreshModelCatalog } from '@/api/modules/models'
import { queryKeys } from '@/api/queryKeys'
import EmptyState from '@/components/common/empty-state/index.vue'
import ChatDrawer from '@/components/models/chat-drawer/index.vue'
import ModelCardGrid from '@/components/models/model-card-grid/index.vue'
import ModelTable from '@/components/models/model-table/index.vue'
import Select from '@/components/ui/select/index.vue'
import {
  catalogStatus,
  channelShortLabel,
  creditValue,
  formatTokenCount,
  isFree,
  vendorOf,
} from '@/features/models/display'
import { normalizeCatalog } from '@/features/models/normalize'
import { useTopbarStore } from '@/stores/topbar'

type Realm = 'auto' | 'cn' | 'intl' | 'codearts' | 'quwork' | 'doubaowork' | 'trae'
type SyncRealm = Exclude<Realm, 'auto'>
type CapFilter = 'all' | 'reasoning' | 'vision' | 'tools' | 'free'
type SortKey = 'credits' | 'context'

const CHANNEL: Record<Realm, ModelCatalogRealm> = {
  auto: 'auto',
  cn: 'workbuddy-cn',
  intl: 'workbuddy-intl',
  codearts: 'codearts',
  quwork: 'quwork',
  doubaowork: 'doubaowork',
  trae: 'trae',
}

const REALMS: { value: Realm, label: string, chatLabel: string }[] = [
  { value: 'auto', label: '全局自动', chatLabel: '全局自动' },
  { value: 'cn', label: 'WorkBuddy 国内', chatLabel: 'WorkBuddy 国内' },
  { value: 'intl', label: 'WorkBuddy 国际', chatLabel: 'WorkBuddy 国际' },
  { value: 'codearts', label: 'CodeArts', chatLabel: 'CodeArts' },
  { value: 'quwork', label: 'QuWork', chatLabel: 'QuWork' },
  { value: 'doubaowork', label: '豆包工作', chatLabel: '豆包工作' },
  { value: 'trae', label: 'Trae', chatLabel: 'Trae' },
]

const topbar = useTopbarStore()
const realm = ref<Realm>('cn')
const search = ref('')
const capability = ref<CapFilter>('all')
const vendor = ref('')
const viewMode = ref<'table' | 'card'>('table')
const sortKey = ref<SortKey | null>(null)
const sortDir = ref<'asc' | 'desc'>('desc')
const COPIED_RESET_MS = 1_800
const chatOpen = ref(false)
const chatModel = ref<ChatModel | null>(null)
const copiedModelId = ref<string | null>(null)
let copiedTimer: ReturnType<typeof setTimeout> | null = null

function clearCopiedState(): void {
  if (copiedTimer !== null) {
    clearTimeout(copiedTimer)
    copiedTimer = null
  }
  copiedModelId.value = null
}

const modelsQuery = useQuery({
  queryKey: computed(() => queryKeys.models.byChannel(CHANNEL[realm.value])),
  queryFn: async () => normalizeCatalog(await fetchModels(CHANNEL[realm.value])),
  staleTime: 30_000,
})

const catalog = computed<ModelCatalog | null>(() => modelsQuery.data.value ?? null)
const models = computed<ChatModel[]>(() => catalog.value?.models ?? [])
const runtime = computed(() => catalog.value?.runtime ?? null)
const hasCredits = computed(() => models.value.some(model => creditValue(model.credits) !== null))
const hasEfforts = computed(() => models.value.some(model => model.reasoningEfforts.length > 0))
const hasTemperature = computed(() => models.value.some(model => model.temperature !== null))
const hasContext = computed(() => models.value.some(model => (model.contextLength ?? 0) > 0))
const hasCapabilities = computed(() => models.value.some(model =>
  model.supportsReasoning || model.supportsVision || model.supportsToolCalls))
const pending = computed(() => modelsQuery.isPending.value)
const fetching = computed(() => modelsQuery.isFetching.value)
const failed = computed(() => modelsQuery.isError.value && catalog.value === null)
const errorMessage = computed(() => modelsQuery.error.value instanceof Error
  ? modelsQuery.error.value.message
  : '未知错误')

const sourceStatus = computed(() => {
  if (failed.value) {
    return { text: '目录载入失败', tone: 'fallback' as const }
  }
  if (catalog.value === null) {
    return { text: '目录载入中', tone: 'muted' as const }
  }
  return catalogStatus(catalog.value.catalogSource, catalog.value.fetchedAt)
})

const activeChannel = computed(() => REALMS.find(item => item.value === realm.value) ?? REALMS[0]!)
const queryChannel = computed(() => CHANNEL[realm.value])
const canSyncUpstream = computed(() => realm.value !== 'auto' && realm.value !== 'doubaowork')
const catalogModeNote = computed(() => {
  if (realm.value === 'auto')
    return '由各已启用渠道目录聚合'
  if (realm.value === 'doubaowork')
    return '内置目录'
  return ''
})
const runtimeState = computed<{ text: string, tone: 'ok' | 'warn' | 'off' } | null>(() => {
  const info = runtime.value
  if (info === null) {
    return null
  }
  if (!info.channelEnabled) {
    return {
      text: realm.value === 'auto'
        ? '自动池未启用'
        : '渠道未启用',
      tone: 'off',
    }
  }
  if (info.healthyAccounts <= 0) {
    return { text: `暂无可用账号（${info.healthyAccounts} / ${info.totalAccounts}）`, tone: 'warn' }
  }
  return { text: `可用账号 ${info.healthyAccounts} / ${info.totalAccounts}`, tone: 'ok' }
})

const freeCount = computed(() => models.value.filter(model => isFree(model.credits)).length)
const paidCount = computed(() => Math.max(0, models.value.length - freeCount.value))
const vendorCount = computed(() => new Set(models.value.map(vendorOf)).size)
const channelCoverageCount = computed(() => new Set(models.value.flatMap(model => model.channels)).size)
const reasoningCount = computed(() => models.value.filter(model => model.supportsReasoning).length)
const effortCount = computed(() => models.value.filter(model => model.reasoningEfforts.length > 0).length)
const visionCount = computed(() => models.value.filter(model => model.supportsVision).length)
const toolsCount = computed(() => models.value.filter(model => model.supportsToolCalls).length)
const maxContext = computed(() => Math.max(0, ...models.value.map(model => model.contextLength ?? 0)))
const maxOutput = computed(() => Math.max(0, ...models.value.map(model => model.maxOutputTokens ?? 0)))

const capFilters = computed<{ id: CapFilter, label: string, count: number }[]>(() => {
  const filters: { id: CapFilter, label: string, count: number }[] = [
    { id: 'all', label: '全部', count: models.value.length },
    { id: 'reasoning', label: '推理', count: reasoningCount.value },
    { id: 'vision', label: '视觉', count: visionCount.value },
    { id: 'tools', label: '工具', count: toolsCount.value },
  ]
  if (hasCredits.value) {
    filters.push({ id: 'free', label: '免费 x0', count: freeCount.value })
  }
  return filters
})

const modelCountSub = computed(() => {
  if (hasCredits.value) {
    return `免费 x0 ${freeCount.value} · 计费 ${paidCount.value}`
  }
  if (realm.value === 'auto') {
    return `覆盖 ${channelCoverageCount.value} 个渠道`
  }
  return `覆盖 ${vendorCount.value} 个厂商`
})

const reasoningSub = computed(() => {
  if (hasEfforts.value) {
    return `${effortCount.value} 个支持思考档位调节`
  }
  if (models.value.length === 0) {
    return ''
  }
  return `${Math.round((reasoningCount.value / models.value.length) * 100)}% 模型支持深度推理`
})

type SortOptionValue = 'default' | 'credits:asc' | 'credits:desc' | 'context:asc' | 'context:desc'

const sortOptions = computed<{ value: SortOptionValue, label: string }[]>(() => [
  { value: 'default', label: '默认排序' },
  ...(hasCredits.value
    ? [
        { value: 'credits:asc' as const, label: '倍率从低到高' },
        { value: 'credits:desc' as const, label: '倍率从高到低' },
      ]
    : []),
  ...(hasContext.value
    ? [
        { value: 'context:desc' as const, label: '上下文从大到小' },
        { value: 'context:asc' as const, label: '上下文从小到大' },
      ]
    : []),
])

const sortSelectValue = computed<SortOptionValue>(() => {
  if (sortKey.value === null) {
    return 'default'
  }
  return `${sortKey.value}:${sortDir.value}`
})

const vendors = computed(() => [
  ...new Set(models.value.map(vendorOf)),
]
  .filter(item => item !== '')
  .sort((left, right) => left.localeCompare(right, 'zh-CN')))

const vendorOptions = computed(() => [
  { value: '', label: `全部厂商 (${vendors.value.length})` },
  ...vendors.value.map(item => ({ value: item, label: item })),
])

const filtered = computed(() => {
  const keyword = search.value.trim().toLowerCase()
  return models.value.filter((model) => {
    if (capability.value === 'reasoning' && !model.supportsReasoning) {
      return false
    }
    if (capability.value === 'vision' && !model.supportsVision) {
      return false
    }
    if (capability.value === 'tools' && !model.supportsToolCalls) {
      return false
    }
    if (capability.value === 'free' && !isFree(model.credits)) {
      return false
    }
    if (vendor.value !== '' && vendorOf(model) !== vendor.value) {
      return false
    }
    if (keyword === '') {
      return true
    }
    return [
      model.id,
      model.name,
      model.vendor,
      model.ownedBy,
      model.description,
      ...model.channels,
      ...model.channels.map(channelShortLabel),
    ].join(' ').toLowerCase().includes(keyword)
  })
})

const sorted = computed(() => {
  if (sortKey.value === null) {
    return filtered.value
  }
  const direction = sortDir.value === 'asc'
    ? 1
    : -1
  return [...filtered.value].sort((left, right) => {
    if (sortKey.value === 'credits') {
      const leftValue = creditValue(left.credits)
      const rightValue = creditValue(right.credits)
      if (leftValue === null && rightValue === null) {
        return 0
      }
      if (leftValue === null) {
        return 1
      }
      if (rightValue === null) {
        return -1
      }
      return (leftValue - rightValue) * direction
    }
    const leftValue = left.contextLength
    const rightValue = right.contextLength
    if (leftValue === null && rightValue === null) {
      return 0
    }
    if (leftValue === null) {
      return 1
    }
    if (rightValue === null) {
      return -1
    }
    return (leftValue - rightValue) * direction
  })
})

const footerLeft = computed(() => `共 ${filtered.value.length} / ${models.value.length} 个模型 · ${activeChannel.value.label} (${queryChannel.value})`)

const upstreamRefresh = useMutation({
  mutationFn: (target: SyncRealm) => refreshModelCatalog(target),
  onSuccess: async (reply) => {
    await modelsQuery.refetch()
    if (reply.ok) {
      toast.success(reply.msg)
    }
    else {
      toast.warning(reply.msg)
    }
  },
  onError: error => toast.error(error instanceof Error
    ? error.message
    : '同步上游目录失败'),
})

const topbarBusy = computed(() => fetching.value || upstreamRefresh.isPending.value)

function syncTopbar(): void {
  topbar.setActions({
    statusText: sourceStatus.value.text,
    statusTone: sourceStatus.value.tone,
    refresh: refreshCatalog,
    refreshLabel: '刷新目录',
    busy: topbarBusy,
  })
}

async function refreshCatalog(): Promise<void> {
  try {
    await modelsQuery.refetch()
  }
  catch (error) {
    toast.error(error instanceof Error
      ? error.message
      : '刷新目录失败')
  }
}

function syncUpstreamCatalog(): void {
  if (!canSyncUpstream.value || upstreamRefresh.isPending.value)
    return
  const target = realm.value
  if (target !== 'auto') {
    upstreamRefresh.mutate(target)
  }
}

function switchRealm(next: Realm): void {
  if (realm.value === next) {
    return
  }
  chatOpen.value = false
  chatModel.value = null
  clearCopiedState()
  realm.value = next
  search.value = ''
  capability.value = 'all'
  vendor.value = ''
  sortKey.value = null
  sortDir.value = 'desc'
}

function resetFilters(): void {
  search.value = ''
  capability.value = 'all'
  vendor.value = ''
}

function toggleSort(key: SortKey): void {
  if ((key === 'credits' && !hasCredits.value) || (key === 'context' && !hasContext.value)) {
    return
  }
  if (sortKey.value === key) {
    sortDir.value = sortDir.value === 'asc'
      ? 'desc'
      : 'asc'
    return
  }
  sortKey.value = key
  sortDir.value = key === 'credits'
    ? 'asc'
    : 'desc'
}

function onSortSelectChange(value: string | number): void {
  const raw = String(value)
  if (raw === 'default') {
    sortKey.value = null
    sortDir.value = 'desc'
    return
  }
  const [key, dir] = raw.split(':')
  if (key === 'credits' && hasCredits.value) {
    sortKey.value = 'credits'
    sortDir.value = dir === 'asc'
      ? 'asc'
      : 'desc'
    return
  }
  if (key === 'context' && hasContext.value) {
    sortKey.value = 'context'
    sortDir.value = dir === 'asc'
      ? 'asc'
      : 'desc'
  }
}

async function copyModelId(id: string): Promise<void> {
  clearCopiedState()
  try {
    await navigator.clipboard.writeText(id)
    copiedModelId.value = id
    copiedTimer = setTimeout(() => {
      copiedModelId.value = null
      copiedTimer = null
    }, COPIED_RESET_MS)
    toast.success(`已复制模型 ID：${id}`)
  }
  catch {
    toast.error('复制失败，请手动选择模型 ID')
  }
}

function openChat(model: ChatModel): void {
  chatModel.value = model
  chatOpen.value = true
}

function closeChat(): void {
  chatOpen.value = false
}

watch(
  [
    () => sourceStatus.value.text,
    () => sourceStatus.value.tone,
  ],
  syncTopbar,
  { immediate: true },
)

watch(hasCredits, (available) => {
  if (available) {
    return
  }
  if (capability.value === 'free') {
    capability.value = 'all'
  }
  if (sortKey.value === 'credits') {
    sortKey.value = null
    sortDir.value = 'desc'
  }
})

watch(hasContext, (available) => {
  if (!available && sortKey.value === 'context') {
    sortKey.value = null
    sortDir.value = 'desc'
  }
})

onMounted(syncTopbar)
onBeforeUnmount(() => {
  clearCopiedState()
  topbar.clearActions()
})
</script>

<template>
  <div class="mx-page" data-testid="models-page">
    <section class="mx-summary">
      <div class="mx-channel-bar">
        <div class="mp-tabs" role="tablist" aria-label="模型渠道">
          <button
            v-for="item in REALMS"
            :key="item.value"
            type="button"
            class="mp-tab"
            :class="{ 'is-active': realm === item.value }"
            role="tab"
            :aria-selected="realm === item.value"
            :title="`查询标识：${CHANNEL[item.value]}`"
            @click="switchRealm(item.value)"
          >
            {{ item.label }}
          </button>
        </div>
        <div class="mx-channel-meta">
          <span
            v-if="runtimeState"
            class="mx-runtime"
            :class="`is-${runtimeState.tone}`"
            data-testid="model-runtime"
          >
            <span class="mx-runtime-dot" aria-hidden="true" />
            {{ runtimeState.text }}
          </span>
          <button
            v-if="canSyncUpstream"
            type="button"
            class="mp-btn is-compact"
            :disabled="upstreamRefresh.isPending.value"
            @click="syncUpstreamCatalog"
          >
            <RefreshCw :size="13" :class="{ 'animate-spin': upstreamRefresh.isPending.value }" aria-hidden="true" />
            {{ upstreamRefresh.isPending.value ? '同步中…' : '强制同步上游' }}
          </button>
          <span v-else class="mx-catalog-note" data-testid="catalog-mode-note">{{ catalogModeNote }}</span>
        </div>
      </div>

      <div class="mp-metrics">
        <div class="mp-metric is-cell">
          <div class="mp-metric-head">
            可用模型
          </div>
          <div class="mp-metric-value mp-mono">
            {{ models.length }}
          </div>
          <div class="mp-metric-sub">
            {{ modelCountSub }}
          </div>
        </div>
        <div class="mp-metric is-cell">
          <div class="mp-metric-head">
            深度推理
          </div>
          <div class="mp-metric-value mp-mono">
            {{ reasoningCount }}
          </div>
          <div class="mp-metric-sub">
            {{ reasoningSub }}
          </div>
        </div>
        <div class="mp-metric is-cell">
          <div class="mp-metric-head">
            多模态 / 工具
          </div>
          <div class="mp-metric-value mp-mono">
            <template v-if="hasCapabilities">
              {{ visionCount }}<span class="mp-metric-sep">/</span>{{ toolsCount }}
            </template>
            <template v-else>
              —
            </template>
          </div>
          <div class="mp-metric-sub">
            {{ hasCapabilities ? `视觉理解 ${visionCount} · 工具调用 ${toolsCount}` : '上游未提供能力元数据' }}
          </div>
        </div>
        <div class="mp-metric is-cell">
          <div class="mp-metric-head">
            最大上下文
          </div>
          <div class="mp-metric-value mp-mono">
            {{ formatTokenCount(maxContext) }}
          </div>
          <div class="mp-metric-sub">
            {{ !hasContext && maxOutput === 0 ? '上游未提供上下文元数据' : `单次最大输出 ${formatTokenCount(maxOutput)}` }}
          </div>
        </div>
      </div>
    </section>

    <section class="mp-panel mp-panel-col">
      <div class="mp-toolbar">
        <div class="mp-tabs" role="group" aria-label="能力筛选">
          <button
            v-for="item in capFilters"
            :key="item.id"
            type="button"
            class="mp-tab"
            :class="{ 'is-active': capability === item.id }"
            :title="`${item.label}（${item.count}）`"
            @click="capability = item.id"
          >
            {{ item.label }}
          </button>
        </div>

        <div class="mx-toolbar-right">
          <div class="mx-search">
            <Search class="mx-search-icon" :size="14" :stroke-width="1.8" aria-hidden="true" />
            <input
              v-model="search"
              class="mp-input"
              type="text"
              aria-label="搜索模型"
              :placeholder="realm === 'auto' ? '跨全部已启用渠道搜索模型...' : '搜索模型 ID、名称或厂商...'"
            >
            <button v-if="search" type="button" class="mx-clear" aria-label="清空搜索" @click="search = ''">
              <X :size="12" :stroke-width="2" />
            </button>
          </div>

          <Select
            :model-value="vendor"
            :options="vendorOptions"
            aria-label="筛选厂商"
            trigger-class="min-w-[150px]"
            @update:model-value="(value) => { vendor = String(value) }"
          />

          <Select
            v-if="sortOptions.length > 1"
            :model-value="sortSelectValue"
            :options="sortOptions"
            aria-label="排序模型"
            trigger-class="min-w-[144px]"
            @update:model-value="onSortSelectChange"
          />

          <div class="mx-view-switch" role="group" aria-label="视图切换">
            <button type="button" class="mx-view-btn" :class="{ 'is-active': viewMode === 'table' }" title="表格视图" :aria-pressed="viewMode === 'table'" @click="viewMode = 'table'">
              <Table2 :size="14" :stroke-width="1.8" />
            </button>
            <button type="button" class="mx-view-btn" :class="{ 'is-active': viewMode === 'card' }" title="卡片视图" :aria-pressed="viewMode === 'card'" @click="viewMode = 'card'">
              <LayoutGrid :size="14" :stroke-width="1.8" />
            </button>
          </div>
        </div>
      </div>

      <div v-if="pending" class="mx-skeleton" aria-label="目录加载中">
        <div v-for="item in 6" :key="item" class="mp-skeleton-row">
          <div class="mp-skeleton" style="width: 70%" />
          <div class="mp-skeleton" style="width: 54%" />
          <div class="mp-skeleton" style="width: 82%" />
          <div class="mp-skeleton" style="width: 64%" />
          <div class="mp-skeleton" style="width: 48%" />
        </div>
      </div>

      <div v-else-if="failed" class="mp-table-state">
        <div class="mp-table-state-card">
          <strong>目录读取失败</strong>
          <span class="mx-error">{{ errorMessage }}</span>
          <button type="button" class="mp-btn is-compact" @click="refreshCatalog">
            重试
          </button>
        </div>
      </div>

      <div v-else-if="models.length === 0" class="mp-table-state">
        <EmptyState title="当前渠道没有模型" description="确认该渠道已经登录可用账号，或稍后刷新目录。" />
      </div>

      <div v-else-if="filtered.length === 0" class="mp-table-state">
        <div class="mp-table-state-card">
          <EmptyState title="没有匹配的模型" description="尝试切换能力筛选、厂商或清空搜索关键词。" />
          <button type="button" class="mp-btn is-compact" @click="resetFilters">
            清空筛选
          </button>
        </div>
      </div>

      <ModelTable
        v-else-if="viewMode === 'table'"
        :models="sorted"
        :sort-key="sortKey"
        :sort-dir="sortDir"
        :copied-id="copiedModelId"
        :healthy-accounts="runtime?.healthyAccounts ?? 0"
        :has-credits="hasCredits"
        :has-efforts="hasEfforts"
        :has-temperature="hasTemperature"
        :has-context="hasContext"
        @sort="toggleSort"
        @copy="copyModelId"
        @test="openChat"
      />
      <ModelCardGrid
        v-else
        :models="sorted"
        :copied-id="copiedModelId"
        :healthy-accounts="runtime?.healthyAccounts ?? 0"
        :has-credits="hasCredits"
        :has-temperature="hasTemperature"
        @copy="copyModelId"
        @test="openChat"
      />

      <footer class="mp-footer">
        <span>{{ footerLeft }}</span>
        <span>点击模型 ID 快速复制 · 支持流式对话测试</span>
      </footer>
    </section>

    <ChatDrawer
      :open="chatOpen"
      :model="chatModel"
      :realm="realm"
      :realm-label="activeChannel.chatLabel"
      @close="closeChat"
    />
  </div>
</template>

<style scoped src="./models.css"></style>
