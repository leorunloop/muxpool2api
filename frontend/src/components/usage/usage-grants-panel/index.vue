<script setup lang="ts">
import type { CreditGrantRow, CreditGrantsSnapshot } from '@/features/usage/types'
import { RefreshCw, Search } from 'lucide-vue-next'
import { computed, ref } from 'vue'
import DataTable from '@/components/common/data-table/index.vue'
import EmptyState from '@/components/common/empty-state/index.vue'
import Select from '@/components/ui/select/index.vue'
import { grantStatusLabel } from '@/features/usage/normalize'
import { formatDateTime, formatNumber } from '@/lib/format'

const props = defineProps<{
  snapshot: CreditGrantsSnapshot | null
  loading: boolean
  refreshing: boolean
  error: string | null
}>()

const emit = defineEmits<{
  retry: []
  refresh: []
}>()

type StatusFilter = '' | 'active' | 'available' | 'used_up' | 'expired'

const STATUS_OPTIONS: { value: StatusFilter, label: string }[] = [
  { value: '', label: '全部状态' },
  { value: 'active', label: '使用中' },
  { value: 'available', label: '可用' },
  { value: 'used_up', label: '已用完' },
  { value: 'expired', label: '已过期' },
]

const REALM_LABELS: Record<string, string> = {
  intl: '国际',
  cn: '国内',
  codearts: 'CodeArts',
  quwork: 'QuWork',
  doubaowork: '豆包工作',
  trae: 'Trae',
}

const keyword = ref('')
const status = ref<StatusFilter>('')

const rows = computed<CreditGrantRow[]>(() => props.snapshot?.rows ?? [])
const summary = computed(() => props.snapshot?.summary ?? {
  count: 0,
  size: 0,
  remain: 0,
  used: 0,
  accounts: 0,
})

const filteredRows = computed(() => {
  const needle = keyword.value.trim().toLowerCase()
  return rows.value.filter((row) => {
    if (status.value !== '' && row.status !== status.value)
      return false
    if (needle === '')
      return true
    return `${row.nickname} ${row.uid} ${row.name} ${row.product} ${row.grantReason}`
      .toLowerCase()
      .includes(needle)
  })
})

const usedShare = computed(() => {
  if (summary.value.size <= 0)
    return null
  return Math.min(100, (summary.value.used / summary.value.size) * 100)
})

function realLabel(value: string): string {
  return REALM_LABELS[value] ?? value
}

function statusTone(value: string): string {
  if (value === 'active')
    return 'is-active'
  if (value === 'available')
    return 'is-available'
  if (value === 'used_up')
    return 'is-used'
  if (value === 'expired')
    return 'is-expired'
  return 'is-unknown'
}

function expiryText(row: CreditGrantRow): string {
  if (row.noExpiry)
    return '永久有效'
  if (row.daysLeft !== null && row.daysLeft > 0)
    return `${row.expireIso || '—'} · 剩 ${row.daysLeft} 天`
  return row.expireIso || '—'
}
</script>

<template>
  <div class="ux-grants">
    <section class="ux-grant-summary" aria-label="积分发放汇总">
      <article class="ux-grant-stat">
        <p class="ux-grant-stat-label">
          积分包
        </p>
        <p class="ux-grant-stat-value">
          {{ formatNumber(summary.count) }}
        </p>
        <p class="ux-grant-stat-sub">
          {{ formatNumber(summary.accounts) }} 个账号
        </p>
      </article>
      <article class="ux-grant-stat">
        <p class="ux-grant-stat-label">
          已发放
        </p>
        <p class="ux-grant-stat-value">
          {{ formatNumber(summary.size) }}
        </p>
        <p class="ux-grant-stat-sub">
          累计总额度
        </p>
      </article>
      <article class="ux-grant-stat">
        <p class="ux-grant-stat-label">
          已消耗
        </p>
        <p class="ux-grant-stat-value">
          {{ formatNumber(summary.used) }}
        </p>
        <p class="ux-grant-stat-sub">
          {{ usedShare === null ? '占比未知' : `占总额 ${usedShare.toFixed(1)}%` }}
        </p>
      </article>
      <article class="ux-grant-stat">
        <p class="ux-grant-stat-label">
          仍可用
        </p>
        <p class="ux-grant-stat-value">
          {{ formatNumber(summary.remain) }}
        </p>
        <p class="ux-grant-stat-sub">
          快照 {{ snapshot?.fetchedIso ?? '从未刷新' }}
        </p>
      </article>
    </section>

    <section class="ux-grants-card" aria-label="积分发放记录">
      <header class="ux-grant-toolbar">
        <div class="ux-grant-toolbar-left">
          <span class="ux-panel-title">发放明细</span>
          <span class="ux-panel-hint">只读账号积分快照 · 不发上游请求</span>
        </div>
        <div class="ux-controls">
          <div class="ux-search">
            <Search aria-hidden="true" />
            <input
              v-model="keyword"
              class="ux-input"
              type="search"
              placeholder="按账号或积分包过滤"
              aria-label="按账号或积分包过滤"
            >
          </div>
          <Select
            :model-value="status"
            :options="STATUS_OPTIONS"
            aria-label="积分包状态"
            @update:model-value="(value) => { status = String(value) as StatusFilter }"
          />
          <button type="button" class="ux-btn is-primary" :disabled="refreshing" @click="emit('refresh')">
            <RefreshCw class="size-3.5" :class="{ 'is-spinning': refreshing }" aria-hidden="true" />
            {{ refreshing ? '刷新中…' : '刷新积分' }}
          </button>
        </div>
      </header>

      <DataTable
        :loading="loading && rows.length === 0"
        :error="error"
        :empty="filteredRows.length === 0"
        :min-width="1120"
        aria-label="积分发放记录"
      >
        <template #loading>
          <div class="ux-skeleton" aria-busy="true">
            <div v-for="index in 6" :key="index" class="ux-skeleton-line" />
          </div>
        </template>
        <template #error="{ message }">
          <span>积分发放记录读取失败：{{ message }}</span>
          <button type="button" class="ux-btn" @click="emit('retry')">
            重试
          </button>
        </template>
        <template #empty>
          <EmptyState
            v-if="rows.length === 0"
            title="还没有积分包快照"
            description="先点「刷新积分」从上游拉一次账号积分，之后这里会列出每一笔发放。"
          />
          <EmptyState
            v-else
            title="没有匹配的积分包"
            description="清空关键字或切换状态再看。"
          />
        </template>
        <template #colgroup>
          <col style="width: 136px">
          <col style="width: 170px">
          <col>
          <col style="width: 64px">
          <col style="width: 64px">
          <col style="width: 64px">
          <col style="width: 168px">
          <col style="width: 236px">
          <col style="width: 72px">
        </template>
        <template #head>
          <th scope="col">
            账号
          </th>
          <th scope="col">
            积分包
          </th>
          <th scope="col">
            来源
          </th>
          <th scope="col" class="ux-num">
            总额
          </th>
          <th scope="col" class="ux-num">
            已用
          </th>
          <th scope="col" class="ux-num">
            剩余
          </th>
          <th scope="col">
            获得时间
          </th>
          <th scope="col">
            有效期
          </th>
          <th scope="col">
            状态
          </th>
        </template>
        <tr v-for="(row, index) in filteredRows" :key="`${row.uid}:${row.name}:${row.createIso}:${index}`">
          <td>
            <span class="ux-grant-account" :title="row.uid">
              {{ row.nickname || row.uid.slice(0, 8) }}
              <span class="ux-grant-realm">{{ realLabel(row.realm) }}</span>
            </span>
          </td>
          <td>
            <span class="ux-grant-name" :title="row.product || row.name">{{ row.name }}</span>
          </td>
          <td>
            <span class="ux-grant-reason" :title="row.grantReason || row.product">{{ row.grantReason || row.product || '—' }}</span>
          </td>
          <td class="ux-num">
            {{ formatNumber(row.size) }}
          </td>
          <td class="ux-num">
            {{ formatNumber(row.used) }}
          </td>
          <td class="ux-num is-remain">
            {{ formatNumber(row.remain) }}
          </td>
          <td class="ux-grant-time">
            {{ row.createIso || formatDateTime(row.createAt) }}
          </td>
          <td class="ux-grant-time">
            {{ expiryText(row) }}
          </td>
          <td>
            <span class="ux-grant-badge" :class="statusTone(row.status)">
              {{ grantStatusLabel(row.status) }}
            </span>
          </td>
        </tr>
      </DataTable>
    </section>
  </div>
</template>

<style scoped>
.ux-controls {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
}

.ux-search {
  position: relative;
  width: 180px;
}

.ux-search svg {
  position: absolute;
  top: 50%;
  left: 9px;
  width: 13px;
  height: 13px;
  color: var(--text-faint);
  pointer-events: none;
  transform: translateY(-50%);
}

.ux-input {
  width: 100%;
  height: 28px;
  padding: 0 10px 0 26px;
  border: 1px solid var(--border-default);
  border-radius: 6px;
  background: var(--bg-surface);
  font-family: inherit;
  font-size: 12px;
  color: var(--text-primary);
  outline: none;
}

.ux-input::placeholder {
  color: var(--text-faint);
}

.ux-input:focus {
  border-color: var(--dot-ring-active);
  box-shadow: 0 0 0 3px color-mix(in srgb, var(--text-strong) 5%, transparent);
}

.ux-btn {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  height: 28px;
  padding: 0 10px;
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

.ux-btn:hover:not(:disabled) {
  border-color: var(--border-strong);
  background: var(--bg-row-hover);
  color: var(--text-primary);
}

.ux-btn:disabled {
  opacity: 0.55;
  cursor: default;
}

.ux-num {
  font-variant-numeric: tabular-nums;
  text-align: right;
  white-space: nowrap;
}

/* ---------------------------------------------------------------- 状态块 */
.ux-state {
  display: flex;
  flex: 1;
  min-height: 0;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 8px;
  padding: 24px;
  font-size: 12px;
  color: var(--text-muted);
  text-align: center;
}

.ux-state.is-error {
  color: var(--red);
}

.ux-skeleton {
  display: flex;
  flex: 1;
  min-height: 0;
  flex-direction: column;
  gap: 8px;
  padding: 12px 16px;
  overflow: hidden;
}

.ux-skeleton-line {
  height: 24px;
  border-radius: 4px;
  background: var(--bg-sunken);
}

.ux-panel-title {
  font-size: 13px;
  font-weight: 600;
  color: var(--text-primary);
}

.ux-panel-hint {
  padding: 1px 7px;
  border: 1px solid var(--border-default);
  border-radius: 999px;
  background: var(--bg-subtle);
  font-size: 11px;
  color: var(--text-faint);
  white-space: nowrap;
}

.ux-num.is-bad {
  font-weight: 600;
  color: var(--amber);
}

/* ---------------------------------------------------------------- 积分发放 */
.ux-grants {
  display: flex;
  flex: 1;
  min-height: 0;
  flex-direction: column;
  gap: 12px;
  padding: 12px 16px;
  overflow: hidden;
}

.ux-grant-summary {
  display: grid;
  flex-shrink: 0;
  grid-template-columns: repeat(4, minmax(0, 1fr));
  gap: 10px;
}

.ux-grant-stat {
  min-width: 0;
  padding: 10px 12px;
  border: 1px solid var(--border-subtle);
  border-radius: 8px;
  background: var(--bg-surface);
}

.ux-grant-stat-label {
  font-size: 12px;
  font-weight: 500;
  color: var(--text-faint);
}

.ux-grant-stat-value {
  margin-top: 3px;
  font-size: 20px;
  font-weight: 650;
  font-variant-numeric: tabular-nums;
  color: var(--text-strong);
}

.ux-grant-stat-sub {
  margin-top: 2px;
  overflow: hidden;
  font-size: 11px;
  color: var(--text-muted);
  white-space: nowrap;
  text-overflow: ellipsis;
}

.ux-grants-card {
  display: flex;
  flex: 1;
  min-height: 0;
  flex-direction: column;
  overflow: hidden;
  border: 1px solid var(--border-subtle);
  border-radius: 8px;
  background: var(--bg-surface);
}

.ux-grant-toolbar {
  display: flex;
  flex-shrink: 0;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px 12px;
  padding: 10px 12px;
  border-bottom: 1px solid var(--border-subtle);
}

.ux-grant-toolbar-left {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
}

.ux-btn.is-primary {
  border-color: var(--accent-ink);
  background: var(--accent-ink);
  color: var(--accent-ink-fg);
}

.ux-btn.is-primary:hover:not(:disabled) {
  opacity: 0.9;
}

.is-spinning {
  animation: ux-spin 900ms linear infinite;
}

.ux-grant-account {
  overflow: hidden;
  color: var(--text-primary);
  white-space: nowrap;
  text-overflow: ellipsis;
}

.ux-grant-name {
  overflow: hidden;
  font-size: 12px;
  color: var(--text-strong);
  white-space: nowrap;
  text-overflow: ellipsis;
}

.ux-grant-reason {
  overflow: hidden;
  font-size: 12px;
  color: var(--text-muted);
  white-space: nowrap;
  text-overflow: ellipsis;
}

.ux-num.is-remain {
  font-weight: 600;
  color: var(--text-strong);
}

.ux-grant-time {
  overflow: hidden;
  font-family: var(--font-mono);
  font-size: 11px;
  color: var(--text-muted);
  white-space: nowrap;
  text-overflow: ellipsis;
}

.ux-grant-badge {
  display: inline-block;
  padding: 0 6px;
  border: 1px solid var(--border-default);
  border-radius: 999px;
  font-size: 11px;
  line-height: 17px;
  white-space: nowrap;
}

.ux-grant-badge.is-active {
  border-color: color-mix(in srgb, var(--accent-ink) 30%, transparent);
  background: color-mix(in srgb, var(--accent-ink) 8%, transparent);
  color: var(--text-strong);
}

.ux-grant-badge.is-available {
  border-color: color-mix(in srgb, var(--accent-ink) 26%, transparent);
  color: var(--text-secondary);
}

.ux-grant-badge.is-used,
.ux-grant-badge.is-expired {
  color: var(--text-faint);
}

.ux-grant-badge.is-unknown {
  color: var(--text-muted);
}

.ux-grant-realm {
  flex-shrink: 0;
  padding: 0 5px;
  border-radius: 4px;
  background: var(--bg-sunken);
  font-size: 10px;
  color: var(--text-faint);
}
</style>
