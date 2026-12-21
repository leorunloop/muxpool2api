<script setup lang="ts">
import type { KeyFormSubmitValue } from '@/components/keys/key-form-dialog/index.vue'
import type { KeyRecord } from '@/features/keys/types'
import { useMutation, useQuery, useQueryClient } from '@tanstack/vue-query'
import { Search } from 'lucide-vue-next'
import { computed, onBeforeUnmount, ref, watchEffect } from 'vue'
import { toast } from 'vue-sonner'
import { listKeys, revealKey, saveKeys } from '@/api/modules/keys'
import { queryKeys } from '@/api/queryKeys'
import { confirm } from '@/components/common/confirm-dialog/useConfirm'
import IntegrationGuideDrawer from '@/components/keys/integration-guide-drawer/index.vue'
import KeyFormDialog from '@/components/keys/key-form-dialog/index.vue'
import KeyTable from '@/components/keys/key-table/index.vue'
import Select from '@/components/ui/select/index.vue'
import { useCopyFeedback } from '@/composables/useCopyFeedback'
import { useRowActionLock } from '@/composables/useRowActionLock'
import { normalizeKeys } from '@/features/keys/normalize'
import { buildCreateEntry, buildUpdateEntry } from '@/features/keys/payload'
import { REALM_OPTIONS } from '@/features/keys/schema'
import { useTopbarStore } from '@/stores/topbar'

type StatusFilter = 'all' | 'enabled' | 'disabled'

const topbar = useTopbarStore()
const queryClient = useQueryClient()
const { copy } = useCopyFeedback()
const { isLocked, run } = useRowActionLock()

const listQuery = useQuery({
  queryKey: queryKeys.keys,
  queryFn: async () => {
    const result = await listKeys()
    return normalizeKeys(result.keys)
  },
})

const activeKeys = computed<KeyRecord[]>(() => listQuery.data.value ?? [])

const enabledCount = computed(() => activeKeys.value.filter(item => item.enabled).length)
const disabledCount = computed(() => activeKeys.value.length - enabledCount.value)
const boundCount = computed(() => activeKeys.value.filter(item => item.realm !== '').length)
const followCount = computed(() => activeKeys.value.length - boundCount.value)
const constrainedCount = computed(() => activeKeys.value.filter(item =>
  item.models.length > 0 || item.accounts.length > 0 || item.concurrencyLimit !== null,
).length)

const baseUrl = computed(() => {
  const origin = typeof window === 'undefined'
    ? ''
    : window.location?.origin ?? ''
  return origin !== '' && origin !== 'null'
    ? `${origin}/v1`
    : 'http://127.0.0.1:18080/v1'
})

// ---------------------------------------------------------------- 视图状态
const search = ref('')
const status = ref<StatusFilter>('all')
const realmFilter = ref('all')
const realmFilterOptions = computed(() => [
  { value: 'all', label: '全部出口' },
  ...REALM_OPTIONS,
])

function realmLabel(value: string): string {
  return REALM_OPTIONS.find(option => option.value === value)?.label ?? '全部渠道（跟随面板）'
}

const filteredKeys = computed(() => {
  const keyword = search.value.trim().toLowerCase()
  return activeKeys.value.filter((record) => {
    if (status.value === 'enabled' && !record.enabled)
      return false
    if (status.value === 'disabled' && record.enabled)
      return false
    if (realmFilter.value !== 'all' && record.realm !== realmFilter.value)
      return false
    if (keyword !== '') {
      const haystack = `${record.name} ${record.masked} ${realmLabel(record.realm)}`.toLowerCase()
      if (!haystack.includes(keyword))
        return false
    }
    return true
  })
})

// ---------------------------------------------------------------- 顶栏注册
const guideOpen = ref(false)

watchEffect(() => {
  topbar.setActions({
    statusText: `${enabledCount.value} 个生效 · ${disabledCount.value} 个已停用`,
    statusTone: enabledCount.value > 0
      ? 'live'
      : 'muted',
    extraAction: {
      label: '接入示例',
      onClick: () => {
        guideOpen.value = true
      },
    },
    refresh: async () => {
      await listQuery.refetch()
    },
    busy: listQuery.isFetching,
  })
})

onBeforeUnmount(() => {
  topbar.clearActions()
})

// ---------------------------------------------------------------- 新建 / 编辑
const formOpen = ref(false)
const editing = ref<KeyRecord | null>(null)

function openCreate(): void {
  editing.value = null
  formOpen.value = true
}

function openEdit(record: KeyRecord): void {
  editing.value = record
  formOpen.value = true
}

async function invalidate(): Promise<void> {
  await queryClient.invalidateQueries({ queryKey: queryKeys.keys })
}

const saveMutation = useMutation({
  mutationFn: async (value: KeyFormSubmitValue) => {
    if (editing.value !== null) {
      return saveKeys({
        apiKeys: [
          buildUpdateEntry(editing.value, value),
        ],
        deletedIds: [],
      })
    }
    return saveKeys({
      apiKeys: [
        buildCreateEntry(value),
      ],
      deletedIds: [],
    })
  },
  onSuccess: async () => {
    const wasEdit = editing.value !== null
    await invalidate()
    formOpen.value = false
    toast.success(wasEdit ? '已更新密钥' : '已创建密钥')
  },
  onError: (error: unknown) => {
    toast.error(error instanceof Error
      ? error.message
      : '保存失败')
  },
})

function submitForm(value: KeyFormSubmitValue): void {
  saveMutation.mutate(value)
}

// ---------------------------------------------------------------- 行级操作
async function toggleRow(record: KeyRecord): Promise<void> {
  await run(`toggle:${record.id}`, async () => {
    try {
      await saveKeys({
        apiKeys: [
          buildUpdateEntry(record, {
            name: record.name,
            realm: record.realm,
            enabled: !record.enabled,
          }),
        ],
        deletedIds: [],
      })
      await invalidate()
      toast.success(record.enabled ? '已停用密钥' : '已启用密钥')
    }
    catch (error) {
      toast.error(error instanceof Error
        ? error.message
        : '切换失败')
    }
  })
}

async function removeRow(record: KeyRecord): Promise<void> {
  const ok = await confirm({
    title: `删除密钥「${record.name}」？`,
    description: '删除后该密钥立即失效且无法恢复。此操作无法撤销。',
    danger: true,
    confirmText: '确认删除',
  })
  if (!ok)
    return
  await run(`remove:${record.id}`, async () => {
    try {
      await saveKeys({
        apiKeys: [],
        deletedIds: [record.id],
      })
      await invalidate()
      toast.success('已删除密钥')
    }
    catch (error) {
      toast.error(error instanceof Error
        ? error.message
        : '删除失败')
    }
  })
}

// ---------------------------------------------------------------- 复制明文
/**
 * 复制真实明文：列表里的掩码带 `******`，粘到第三方客户端会直接 401，
 * 因此这里按行加锁读取 `/keys/reveal`，把明文写入剪贴板。
 */
function copyPlain(record: KeyRecord): void {
  void run(`copy:${record.id}`, async () => {
    try {
      const secret = await revealKey(record.id)
      if (secret.trim() === '') {
        toast.error('返回的密钥为空，请重新生成')
        return
      }
      await copy(secret, '密钥明文', '已复制密钥明文')
    }
    catch (error) {
      toast.error(error instanceof Error
        ? error.message
        : '明文读取失败')
    }
  })
}

function copyBaseUrl(): void {
  void copy(baseUrl.value, '网关地址')
}
</script>

<template>
  <div class="kx-page" data-testid="keys-page">
    <section class="mp-metrics">
      <div class="mp-metric">
        <div class="mp-metric-head">
          <span>生效密钥</span>
        </div>
        <div class="mp-metric-value" data-testid="kpi-enabled">
          {{ enabledCount }}
        </div>
        <div class="mp-metric-sub">
          共 {{ activeKeys.length }} 个 · {{ disabledCount }} 个已停用
        </div>
      </div>

      <div class="mp-metric">
        <div class="mp-metric-head">
          <span>专属出口绑定</span>
        </div>
        <div class="mp-metric-value" data-testid="kpi-bound">
          {{ boundCount }}
        </div>
        <div class="mp-metric-sub">
          {{ followCount }} 个跟随面板默认出口
        </div>
      </div>

      <div class="mp-metric">
        <div class="mp-metric-head">
          <span>含访问约束</span>
        </div>
        <div class="mp-metric-value" data-testid="kpi-constrained">
          {{ constrainedCount }}
        </div>
        <div class="mp-metric-sub">
          模型白名单 · 账号绑定 · 并发上限
        </div>
      </div>

      <button type="button" class="mp-metric kx-kpi-copy" title="点击复制网关地址" @click="copyBaseUrl">
        <div class="mp-metric-head">
          <span>网关入口</span>
          <span class="kx-kpi-badge">复制</span>
        </div>
        <div class="kx-kpi-mono" data-testid="kpi-base-url">
          {{ baseUrl }}
        </div>
        <div class="mp-metric-sub">
          兼容 OpenAI / Responses / Anthropic 协议
        </div>
      </button>
    </section>

    <section class="mp-panel mp-panel-col">
      <div class="mp-toolbar">
        <div class="mp-seg" role="group" aria-label="状态筛选">
          <button type="button" class="mp-seg-btn" :class="{ 'is-active': status === 'all' }" data-status="all" @click="status = 'all'">
            全部
          </button>
          <button type="button" class="mp-seg-btn" :class="{ 'is-active': status === 'enabled' }" data-status="enabled" @click="status = 'enabled'">
            启用
          </button>
          <button type="button" class="mp-seg-btn" :class="{ 'is-active': status === 'disabled' }" data-status="disabled" @click="status = 'disabled'">
            停用
          </button>
        </div>

        <div class="kx-controls">
          <div class="kx-search">
            <Search :size="13" aria-hidden="true" />
            <input
              v-model="search"
              class="mp-input"
              type="search"
              placeholder="搜索名称、掩码或渠道..."
              aria-label="搜索密钥"
            >
          </div>

          <Select
            :model-value="realmFilter"
            :options="realmFilterOptions"
            aria-label="作用出口筛选"
            @update:model-value="(value) => { realmFilter = String(value) }"
          />

          <button type="button" class="mp-btn is-compact is-primary" @click="openCreate">
            + 新建密钥
          </button>
        </div>
      </div>

      <div v-if="listQuery.isPending.value" class="mp-table-scroll" data-testid="keys-skeleton">
        <div v-for="item in 6" :key="item" class="mp-skeleton-row" />
      </div>

      <div v-else-if="listQuery.isError.value" class="mp-empty">
        <div class="mp-empty-title">
          密钥列表读取失败
        </div>
        <div class="mp-empty-desc">
          {{ listQuery.error.value instanceof Error ? listQuery.error.value.message : '未知错误' }}
        </div>
        <button type="button" class="mp-btn is-compact is-primary" @click="listQuery.refetch()">
          重试
        </button>
      </div>

      <KeyTable
        v-else
        :rows="filteredKeys"
        :is-locked="isLocked"
        @create="openCreate"
        @copy-plain="copyPlain"
        @edit="openEdit"
        @remove="removeRow"
        @toggle="toggleRow"
      />

      <footer class="mp-footer">
        <span>共 {{ filteredKeys.length }} / {{ activeKeys.length }} 条密钥</span>
        <span>启用 {{ enabledCount }} · 停用 {{ disabledCount }}</span>
      </footer>
    </section>

    <KeyFormDialog
      v-model:open="formOpen"
      :record="editing"
      :submitting="saveMutation.isPending.value"
      @submit="submitForm"
    />

    <IntegrationGuideDrawer
      v-model:open="guideOpen"
      :base-url="baseUrl"
      :keys="activeKeys.filter(item => item.enabled)"
    />
  </div>
</template>

<style scoped src="./keys.css"></style>
