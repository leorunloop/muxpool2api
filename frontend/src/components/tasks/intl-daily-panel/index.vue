<script setup lang="ts">
import type { IntlDailyChatAccount } from '@/features/tasks/types'
import { Play, RefreshCw } from 'lucide-vue-next'
import DataTable from '@/components/common/data-table/index.vue'
import EmptyState from '@/components/common/empty-state/index.vue'
import { formatDateTime, formatRelative } from '@/lib/format'

const props = defineProps<{
  accounts: IntlDailyChatAccount[]
  loading: boolean
  error: string | null
  busyUids: string[]
  runningAll: boolean
  hideActions?: boolean
}>()

const emit = defineEmits<{
  refresh: []
  runOne: [account: IntlDailyChatAccount]
  runAll: []
}>()

const statusMeta = {
  done: { label: '今日已打', className: 'is-on' },
  pending: { label: '待打卡', className: 'is-off' },
  disabled: { label: '未参与', className: 'is-unknown' },
} as const

function isBusy(account: IntlDailyChatAccount): boolean {
  return props.runningAll || props.busyUids.includes(account.uid)
}
</script>

<template>
  <div class="tx-daily">
    <div class="tx-daily-head">
      <p class="tx-daily-hint">
        国际每日打卡按本地零点翻页：「一键打卡」仅对今日待打卡账号按 <code>uids</code> 精确补打，不重复消耗已打卡账号额度。
      </p>
      <div v-if="!hideActions" class="tx-daily-actions">
        <button type="button" class="mp-btn is-compact" :disabled="loading" @click="emit('refresh')">
          <RefreshCw class="size-3.5" :class="{ 'tx-spin': loading }" aria-hidden="true" />
          刷新账号
        </button>
        <button
          type="button"
          class="mp-btn is-compact is-primary"
          :disabled="runningAll || accounts.length === 0"
          @click="emit('runAll')"
        >
          <Play class="size-3.5" aria-hidden="true" />
          {{ runningAll ? '打卡中…' : '一键打卡' }}
        </button>
      </div>
    </div>

    <DataTable
      :loading="loading && accounts.length === 0"
      :error="error && accounts.length === 0 ? error : null"
      :empty="accounts.length === 0"
      aria-label="国际版每日打卡账号"
    >
      <template #loading>
        <div class="mp-skeleton" aria-hidden="true">
          <div v-for="index in 4" :key="index" class="mp-skeleton-row" />
        </div>
      </template>
      <template #error="{ message }">
        <span>{{ message }}</span>
        <button type="button" class="mp-btn is-compact" @click="emit('refresh')">
          重试
        </button>
      </template>
      <template #empty>
        <EmptyState title="没有国际版账号" description="先在账号池里导入国际版账号，再回来打卡。" />
      </template>
      <template #colgroup>
        <col style="width: 34%">
        <col style="width: 18%">
        <col style="width: 20%">
        <col style="width: 28%">
      </template>
      <template #head>
        <th scope="col">
          账号
        </th>
        <th scope="col">
          状态
        </th>
        <th scope="col" class="mp-num is-num">
          上次打卡
        </th>
        <th scope="col" class="mp-num is-num">
          操作
        </th>
      </template>
      <tr v-for="account in accounts" :key="account.uid" :class="{ 'is-muted': account.status === 'disabled' }">
        <td>
          <span class="mp-cell-task">
            <span class="mp-cell-task-name">{{ account.nickname || account.uid.slice(0, 8) }}</span>
            <span class="mp-cell-task-id" :title="account.uid">{{ account.uid }}</span>
          </span>
        </td>
        <td>
          <span class="mp-status" :class="statusMeta[account.status].className">
            <span class="mp-status-dot" aria-hidden="true" />
            {{ statusMeta[account.status].label }}
          </span>
        </td>
        <td class="mp-time mp-num" :title="account.lastDailyChat ? formatDateTime(account.lastDailyChat) : ''">
          {{ account.lastDailyChat ? formatRelative(account.lastDailyChat) : '—' }}
        </td>
        <td class="is-ops">
          <span class="mp-actions">
            <button
              type="button"
              class="mp-action"
              :disabled="isBusy(account) || account.status === 'disabled'"
              :aria-label="`打卡 ${account.nickname || account.uid}`"
              @click="emit('runOne', account)"
            >
              <Play class="size-3.5" aria-hidden="true" />
              打卡
            </button>
          </span>
        </td>
      </tr>
    </DataTable>
  </div>
</template>

<style scoped>
/* 国际账号每日打点 */
/* ---------------------------------------------------------------- 每日打卡 */
.tx-daily {
  display: flex;
  min-height: 0;
  flex: 1;
  flex-direction: column;
}

.tx-daily-head {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px 12px;
  padding: 8px 16px;
  border-bottom: 1px solid var(--border-subtle);
}

.tx-daily-hint {
  min-width: 0;
  flex: 1;
  margin: 0;
  font-size: 11px;
  line-height: 1.5;
  color: var(--text-faint);
}

.tx-daily-actions {
  display: flex;
  gap: 6px;
}

.tx-spin {
  animation: tx-spin 0.9s linear infinite;
}

@keyframes tx-spin {
  to {
    transform: rotate(360deg);
  }
}
</style>
