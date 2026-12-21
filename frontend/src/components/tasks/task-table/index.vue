<script setup lang="ts">
import type { TaskRow } from '@/features/tasks/types'
import { Check, CirclePlay, Gift } from 'lucide-vue-next'
import { computed } from 'vue'
import DataTable from '@/components/common/data-table/index.vue'
import EmptyState from '@/components/common/empty-state/index.vue'
import { formatDateTime, formatRelative } from '@/lib/format'

const props = defineProps<{
  rows: TaskRow[]
  loading: boolean
  error: string | null
  isLocked: (key: string) => boolean
}>()

const emit = defineEmits<{
  run: [task: TaskRow]
  claim: [task: TaskRow]
  retry: []
}>()

/** 区分成长任务清单与传统 cron 调度任务，按实际数据切换列结构。 */
const isGrowthMode = computed(() =>
  props.rows.some(row => row.target > 0 || row.status !== '' || row.rewardCredit > 0 || row.rewardEnergy > 0),
)

function progressText(task: TaskRow): string {
  if (task.target > 0)
    return `${Math.min(task.current, task.target)} / ${task.target}`
  return task.schedule
}

function isProgressComplete(task: TaskRow): boolean {
  return task.target > 0 && task.current >= task.target
}

function growthStatusInfo(task: TaskRow): { label: string, tone: string } {
  const status = task.status.toLowerCase()
  if (status === 'claimed')
    return { label: '已领取', tone: 'is-done' }
  if (task.claimable || status === 'completed' || status === 'claimable')
    return { label: '可领取', tone: 'is-on' }
  if (status === 'accepted' || status === 'in_progress')
    return { label: '进行中', tone: 'is-progress' }
  if (status === 'not_accepted') {
    if (isProgressComplete(task))
      return { label: '待领取', tone: 'is-progress' }
    return { label: '待接取', tone: 'is-off' }
  }
  if (task.enabled)
    return { label: '启用', tone: 'is-on' }
  return { label: '停用', tone: 'is-off' }
}

function claimDisabled(task: TaskRow): boolean {
  return props.isLocked(`claim:${task.code || task.id}`)
}

function taskLockKey(task: TaskRow): string {
  return `task:${task.id}`
}

function isDisabled(task: TaskRow): boolean {
  return props.isLocked(taskLockKey(task))
}
</script>

<template>
  <DataTable
    :loading="loading && rows.length === 0"
    :error="error && rows.length === 0 ? error : null"
    :empty="rows.length === 0"
    aria-label="定时任务列表"
  >
    <template #loading>
      <div class="mp-skeleton" aria-hidden="true">
        <div v-for="index in 5" :key="index" class="mp-skeleton-row" />
      </div>
    </template>
    <template #error="{ message }">
      <span>{{ message }}</span>
      <button type="button" class="mp-btn is-compact" @click="emit('retry')">
        重试
      </button>
    </template>
    <template #empty>
      <EmptyState
        title="没有匹配的任务"
        description="调整状态筛选，或清空 uid 使用默认账号后再试。"
      />
    </template>

    <template #colgroup>
      <template v-if="isGrowthMode">
        <col style="width: 44%">
        <col style="width: 15%">
        <col style="width: 10%">
        <col style="width: 12%">
        <col style="width: 19%">
      </template>
      <template v-else>
        <col style="width: 34%">
        <col style="width: 16%">
        <col style="width: 11%">
        <col style="width: 15%">
        <col style="width: 13%">
        <col style="width: 11%">
      </template>
    </template>

    <template #head>
      <template v-if="isGrowthMode">
        <th scope="col">
          任务名称
        </th>
        <th scope="col">
          奖励
        </th>
        <th scope="col">
          进度
        </th>
        <th scope="col">
          状态
        </th>
        <th scope="col" class="is-num" aria-label="操作" />
      </template>
      <template v-else>
        <th scope="col">
          任务名称
        </th>
        <th scope="col">
          调度规则
        </th>
        <th scope="col">
          状态
        </th>
        <th scope="col" class="mp-num is-num">
          上次执行
        </th>
        <th scope="col" class="mp-num is-num">
          下次执行
        </th>
        <th scope="col" class="mp-num is-num" aria-label="操作" />
      </template>
    </template>

    <template v-if="isGrowthMode">
      <tr
        v-for="task in rows"
        :key="task.id"
        :class="{ 'is-muted': !task.enabled || task.status === 'claimed' }"
      >
        <td>
          <span class="mp-cell-task">
            <span class="mp-cell-task-name" :title="task.label">{{ task.label }}</span>
            <span
              v-if="task.description"
              class="tx-task-desc"
              :title="task.description"
            >
              {{ task.description }}
            </span>
          </span>
        </td>
        <td>
          <div v-if="task.rewardCredit > 0 || task.rewardEnergy > 0" class="tx-rewards">
            <span v-if="task.rewardCredit > 0" class="tx-reward-pill is-credit">
              {{ task.rewardCredit }} 积分
            </span>
            <span v-if="task.rewardEnergy > 0" class="tx-reward-pill is-energy">
              {{ task.rewardEnergy }} 能量
            </span>
          </div>
          <span v-else class="tx-muted">—</span>
        </td>
        <td>
          <span
            class="mp-pill"
            :class="{ 'tx-pill-done': isProgressComplete(task) }"
            :title="task.schedule"
          >
            {{ progressText(task) }}
          </span>
        </td>
        <td>
          <span class="mp-status" :class="growthStatusInfo(task).tone">
            <span class="mp-status-dot" aria-hidden="true" />
            {{ growthStatusInfo(task).label }}
          </span>
        </td>
        <td class="is-ops">
          <span class="mp-actions">
            <button
              v-if="task.claimable"
              type="button"
              class="mp-action is-claim"
              :disabled="claimDisabled(task)"
              :aria-label="`领取 ${task.label} 奖励`"
              @click="emit('claim', task)"
            >
              <Gift class="size-3.5" aria-hidden="true" />
              领取
            </button>
            <span v-else-if="task.status === 'claimed'" class="tx-claimed-tag">
              <Check class="size-3.5" aria-hidden="true" />
              已完成
            </span>
            <span
              v-else-if="task.unforgeable"
              class="tx-manual-tag"
              title="该任务需在微信或客户端内亲自完成，无法通过事件上报推进"
            >
              需手动完成
            </span>
            <span
              v-else
              class="tx-manual-tag"
              title="点击上方「执行成长任务」可一键推进并领取"
            >
              可批量推进
            </span>
          </span>
        </td>
      </tr>
    </template>

    <template v-else>
      <tr v-for="task in rows" :key="task.id" :class="{ 'is-muted': !task.enabled }">
        <td>
          <span class="mp-cell-task">
            <span class="mp-cell-task-name" :title="task.label">{{ task.label }}</span>
            <span class="mp-cell-task-id" :title="task.description || task.id">
              {{ task.description || task.id }}
            </span>
          </span>
        </td>
        <td>
          <span class="mp-pill" :title="task.schedule">{{ progressText(task) }}</span>
        </td>
        <td>
          <span class="mp-status" :class="task.enabled ? 'is-on' : 'is-off'">
            <span class="mp-status-dot" aria-hidden="true" />
            {{ task.enabled ? '启用' : '停用' }}
          </span>
        </td>
        <td class="mp-time mp-num">
          {{ formatDateTime(task.lastRun) }}
        </td>
        <td class="mp-time is-relative mp-num">
          {{ task.nextRun ? formatRelative(task.nextRun) : '—' }}
        </td>
        <td class="is-ops">
          <span class="mp-actions">
            <button
              v-if="task.claimable"
              type="button"
              class="mp-action is-claim"
              :disabled="claimDisabled(task)"
              :aria-label="`领取 ${task.label} 奖励`"
              @click="emit('claim', task)"
            >
              <Gift class="size-3.5" aria-hidden="true" />
              领取
            </button>
            <button
              type="button"
              class="mp-action"
              :disabled="isDisabled(task)"
              :aria-label="`立即执行 ${task.label}`"
              @click="emit('run', task)"
            >
              <CirclePlay class="size-3.5" aria-hidden="true" />
              立即执行
            </button>
          </span>
        </td>
      </tr>
    </template>
  </DataTable>
</template>

<style scoped>
.tx-task-desc {
  display: -webkit-box;
  overflow: hidden;
  -webkit-line-clamp: 2;
  -webkit-box-orient: vertical;
  font-size: 11px;
  line-height: 1.45;
  color: var(--text-muted);
}

.tx-rewards {
  display: flex;
  flex-wrap: wrap;
  gap: 4px;
}

.tx-reward-pill {
  display: inline-flex;
  align-items: center;
  padding: 1px 6px;
  border-radius: 4px;
  font-family: var(--font-mono);
  font-size: 11px;
  font-weight: 500;
  white-space: nowrap;
}

.tx-reward-pill.is-credit {
  border: 1px solid color-mix(in srgb, var(--amber) 35%, transparent);
  background: color-mix(in srgb, var(--amber) 9%, transparent);
  color: var(--amber);
}

.tx-reward-pill.is-energy {
  border: 1px solid color-mix(in srgb, var(--emerald) 35%, transparent);
  background: color-mix(in srgb, var(--emerald) 8%, transparent);
  color: var(--emerald);
}

.tx-pill-done {
  border-color: color-mix(in srgb, var(--emerald) 40%, transparent);
  background: color-mix(in srgb, var(--emerald) 8%, transparent);
  color: var(--emerald);
}

.mp-status.is-progress {
  color: var(--amber);
}

.mp-status.is-done {
  color: var(--text-faint);
}

.tx-claimed-tag,
.tx-manual-tag {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  height: 26px;
  padding: 0 8px;
  font-size: 12px;
  color: var(--text-faint);
  white-space: nowrap;
}

.tx-muted {
  color: var(--text-faint);
}

.mp-action.is-claim {
  border-color: color-mix(in srgb, var(--emerald) 45%, transparent);
  background: color-mix(in srgb, var(--emerald) 10%, transparent);
  color: var(--emerald);
  font-weight: 500;
}

.mp-action.is-claim:hover:not(:disabled) {
  border-color: color-mix(in srgb, var(--emerald) 65%, transparent);
  background: color-mix(in srgb, var(--emerald) 16%, transparent);
}
</style>
