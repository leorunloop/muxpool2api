<script setup lang="ts">
import { useQueryClient } from '@tanstack/vue-query'
import { CirclePlay, Play, Plus, Radar, RefreshCw, Search } from 'lucide-vue-next'
import { computed, onBeforeUnmount, watch } from 'vue'
import GrowthBanner from '@/components/tasks/growth-banner/index.vue'
import IntlDailyPanel from '@/components/tasks/intl-daily-panel/index.vue'
import ProxySlotDialog from '@/components/tasks/proxy-slot-dialog/index.vue'
import ProxySlotTable from '@/components/tasks/proxy-slot-table/index.vue'
import TaskTable from '@/components/tasks/task-table/index.vue'
import { useRowActionLock } from '@/composables/useRowActionLock'
import { formatDateTime, formatRelative } from '@/lib/format'
import { useTopbarStore } from '@/stores/topbar'
import { useTasksActions } from './useTasksActions'
import { useTasksData } from './useTasksData'

const topbar = useTopbarStore()
const queryClient = useQueryClient()
const { isLocked, run } = useRowActionLock()

// ------------------------------------------------------------------ 数据
const {
  uidInput,
  uid,
  tab,
  tasksQuery,
  dailyQuery,
  schedulerQuery,
  slotsQuery,
  snapshot,
  tasks,
  growth,
  taskAccounts,
  tasksMessage,
  scheduler,
  slots,
  dailyAccounts,
  dailyBusyUids,
  dailyRunning,
  busy,
  refreshAll,
  isGrowthTasks,
  enabledTasks,
  completedTasks,
  pendingTasks,
  enabledSlots,
  totalBound,
  testedCount,
  connectedCount,
  taskScope,
  taskFilter,
  growthFilter,
  slotFilter,
  slotKeyword,
  filteredTasks,
  filteredSlots,
  disabledTasks,
  clearUidTimer,
} = useTasksData()

// ------------------------------------------------------------------ 顶栏
const statusText = computed(() => {
  const enabled = scheduler.value?.enabled === true
  return `${enabled ? '调度器运行中' : '调度器已停用'} · ${tasks.value.length} 项任务`
})

watch([
  statusText,
  () => scheduler.value?.enabled,
], () => {
  topbar.setActions({
    statusText: statusText.value,
    statusTone: scheduler.value?.enabled ? 'live' : 'muted',
    refresh: refreshAll,
    busy,
  })
}, { immediate: true })

onBeforeUnmount(() => {
  clearUidTimer()
  topbar.clearActions()
})

// ------------------------------------------------------------------ 动作
const {
  toggleMutation,
  triggerMutation,
  executeScheduler,
  toggleSchedulerState,
  executeTask,
  growthBusy,
  executeGrowthAll,
  executeClaim,
  executeTravel,
  executeStreak,
  runDailyOne,
  runDailyAll,
  slotOpen,
  editingSlot,
  openSlot,
  saveSlotMutation,
  submitSlot,
  discoverMutation,
  testSlot,
  removeSlot,
  errorText,
} = useTasksActions({
  run,
  queryClient,
  uid,
  snapshot,
  scheduler,
  slots,
  dailyAccounts,
  dailyBusyUids,
  dailyRunning,
})

function onSlotOpen(value: boolean): void {
  slotOpen.value = value
}

function onSlotSubmit(value: { name: string, url: string, enabled: boolean }): void {
  submitSlot(value)
}
</script>

<template>
  <div class="tx-page">
    <!-- 4 格 KPI -->
    <section class="mp-metrics" aria-label="定时任务概览">
      <article class="mp-metric">
        <header class="mp-metric-head">
          <span>调度器</span>
          <button
            type="button"
            class="tx-kpi-toggle"
            :class="{ 'is-start': !scheduler?.enabled }"
            :disabled="toggleMutation.isPending.value"
            @click="toggleSchedulerState"
          >
            {{ scheduler?.enabled ? '停用' : '启用' }}
          </button>
        </header>
        <p v-if="schedulerQuery.isPending.value" class="tx-kpi-skeleton" />
        <p v-else class="mp-metric-value" :class="scheduler?.enabled ? 'is-live' : 'is-off'">
          {{ scheduler?.enabled ? '运行中' : '已停用' }}
        </p>
        <p class="mp-metric-sub">
          上次 {{ formatDateTime(scheduler?.lastRun ?? null) }} · 下次 {{ scheduler?.nextRun ? formatRelative(scheduler.nextRun) : '—' }}
        </p>
      </article>

      <article class="mp-metric">
        <header class="mp-metric-head">
          <span>{{ isGrowthTasks ? '成长任务' : '定时任务' }}</span>
        </header>
        <p v-if="tasksQuery.isPending.value" class="tx-kpi-skeleton" />
        <p v-else-if="isGrowthTasks" class="mp-metric-value">
          {{ completedTasks }} <span class="text-[15px] font-medium text-muted-foreground">/ {{ tasks.length }}</span>
        </p>
        <p v-else class="mp-metric-value">
          {{ enabledTasks }} <span class="text-[15px] font-medium text-muted-foreground">/ {{ tasks.length }}</span>
        </p>
        <p class="mp-metric-sub">
          {{ isGrowthTasks ? `${taskScope} · 待处理 ${pendingTasks}` : taskScope }}
        </p>
      </article>

      <article class="mp-metric">
        <header class="mp-metric-head">
          <span>代理槽位</span>
        </header>
        <p v-if="slotsQuery.isPending.value" class="tx-kpi-skeleton" />
        <p v-else class="mp-metric-value">
          {{ enabledSlots }} <span class="text-[15px] font-medium text-muted-foreground">/ {{ slots.length }}</span>
        </p>
        <p class="mp-metric-sub">
          共绑定 {{ totalBound }} 个账号
        </p>
      </article>

      <article class="mp-metric">
        <header class="mp-metric-head">
          <span>槽位连通性</span>
        </header>
        <p v-if="slotsQuery.isPending.value" class="tx-kpi-skeleton" />
        <p v-else-if="testedCount === 0" class="mp-metric-value is-off">
          未检测
        </p>
        <p v-else class="mp-metric-value">
          可连通 {{ connectedCount }} <span class="text-[15px] font-medium text-muted-foreground">/ {{ testedCount }}</span>
        </p>
        <p class="mp-metric-sub">
          支持 HTTP(S) / SOCKS5 代理出口
        </p>
      </article>
    </section>

    <!-- 主卡片 -->
    <section class="mp-panel mp-panel-col">
      <div class="mp-toolbar">
        <div class="mp-tabs" role="tablist">
          <button
            type="button"
            class="mp-tab"
            :class="{ 'is-active': tab === 'tasks' }"
            role="tab"
            :aria-selected="tab === 'tasks'"
            @click="tab = 'tasks'"
          >
            定时任务
          </button>
          <button
            type="button"
            class="mp-tab"
            :class="{ 'is-active': tab === 'slots' }"
            role="tab"
            :aria-selected="tab === 'slots'"
            @click="tab = 'slots'"
          >
            代理槽位
          </button>
          <button
            type="button"
            class="mp-tab"
            :class="{ 'is-active': tab === 'daily' }"
            role="tab"
            :aria-selected="tab === 'daily'"
            @click="tab = 'daily'"
          >
            每日打卡
          </button>
        </div>

        <div v-if="tab === 'tasks'" class="tx-controls">
          <input
            v-model="uidInput"
            class="mp-input is-plain"
            list="tx-task-accounts"
            placeholder="选择账号或输入 UID（默认账号）"
            aria-label="uid 过滤"
          >
          <datalist id="tx-task-accounts">
            <option v-for="account in taskAccounts" :key="account.uid" :value="account.uid">
              {{ account.nickname }}
            </option>
          </datalist>
          <div v-if="isGrowthTasks" class="mp-seg" role="group" aria-label="任务进度筛选">
            <button type="button" class="mp-seg-btn" :class="{ 'is-active': growthFilter === 'all' }" @click="growthFilter = 'all'">
              全部
            </button>
            <button type="button" class="mp-seg-btn" :class="{ 'is-active': growthFilter === 'pending' }" @click="growthFilter = 'pending'">
              待处理
            </button>
            <button type="button" class="mp-seg-btn" :class="{ 'is-active': growthFilter === 'done' }" @click="growthFilter = 'done'">
              已完成
            </button>
          </div>
          <div v-else class="mp-seg" role="group" aria-label="任务状态筛选">
            <button type="button" class="mp-seg-btn" :class="{ 'is-active': taskFilter === 'all' }" @click="taskFilter = 'all'">
              全部
            </button>
            <button type="button" class="mp-seg-btn" :class="{ 'is-active': taskFilter === 'enabled' }" @click="taskFilter = 'enabled'">
              启用
            </button>
            <button type="button" class="mp-seg-btn" :class="{ 'is-active': taskFilter === 'disabled' }" @click="taskFilter = 'disabled'">
              停用
            </button>
          </div>
          <button
            type="button"
            class="mp-btn is-compact is-primary"
            title="立即触发一轮后台调度（自动签到 / 每日打卡 / 成长任务）"
            :disabled="isLocked('scheduler') || triggerMutation.isPending.value"
            @click="executeScheduler"
          >
            <CirclePlay class="size-3.5" aria-hidden="true" />
            立即触发
          </button>
        </div>

        <div v-else-if="tab === 'slots'" class="tx-controls">
          <label class="tx-search">
            <Search aria-hidden="true" />
            <input
              v-model="slotKeyword"
              class="mp-input"
              placeholder="按名称或代理地址搜索"
              aria-label="搜索代理槽位"
            >
          </label>
          <div class="mp-seg" role="group" aria-label="槽位状态筛选">
            <button type="button" class="mp-seg-btn" :class="{ 'is-active': slotFilter === 'all' }" @click="slotFilter = 'all'">
              全部
            </button>
            <button type="button" class="mp-seg-btn" :class="{ 'is-active': slotFilter === 'enabled' }" @click="slotFilter = 'enabled'">
              启用
            </button>
            <button type="button" class="mp-seg-btn" :class="{ 'is-active': slotFilter === 'disabled' }" @click="slotFilter = 'disabled'">
              停用
            </button>
          </div>
          <button
            type="button"
            class="mp-btn is-compact"
            :disabled="discoverMutation.isPending.value"
            @click="discoverMutation.mutate()"
          >
            <Radar class="size-3.5" :class="{ 'animate-spin': discoverMutation.isPending.value }" aria-hidden="true" />
            {{ discoverMutation.isPending.value ? '扫描中…' : '自动发现' }}
          </button>
          <button type="button" class="mp-btn is-compact is-primary" @click="openSlot()">
            <Plus class="size-3.5" aria-hidden="true" />
            新增槽位
          </button>
        </div>

        <div v-else-if="tab === 'daily'" class="tx-controls">
          <button
            type="button"
            class="mp-btn is-compact"
            :disabled="dailyQuery.isPending.value || dailyQuery.isFetching.value"
            @click="dailyQuery.refetch()"
          >
            <RefreshCw
              class="size-3.5"
              :class="{ 'animate-spin': dailyQuery.isFetching.value }"
              aria-hidden="true"
            />
            刷新账号
          </button>
          <button
            type="button"
            class="mp-btn is-compact is-primary"
            :disabled="dailyRunning || dailyAccounts.length === 0"
            @click="runDailyAll"
          >
            <Play class="size-3.5" aria-hidden="true" />
            {{ dailyRunning ? '打卡中…' : '一键打卡' }}
          </button>
        </div>
      </div>

      <template v-if="tab === 'tasks'">
        <GrowthBanner
          :growth="growth"
          :busy="growthBusy"
          :scope-hint="uid ? '仅当前选中账号' : '全部国内任务账号'"
          @run-all="executeGrowthAll"
          @travel="executeTravel"
          @streak-bonus="executeStreak"
        />
        <p v-if="tasksMessage" class="tx-notice">
          {{ tasksMessage }}
        </p>
        <TaskTable
          :rows="filteredTasks"
          :loading="tasksQuery.isPending.value || tasksQuery.isFetching.value"
          :error="tasksQuery.isError.value ? errorText(tasksQuery.error.value) : null"
          :is-locked="isLocked"
          @run="executeTask"
          @claim="executeClaim"
          @retry="tasksQuery.refetch()"
        />
      </template>
      <IntlDailyPanel
        v-else-if="tab === 'daily'"
        :accounts="dailyAccounts"
        :loading="dailyQuery.isPending.value || dailyQuery.isFetching.value"
        :error="dailyQuery.isError.value ? errorText(dailyQuery.error.value) : null"
        :busy-uids="dailyBusyUids"
        :running-all="dailyRunning"
        hide-actions
        @refresh="dailyQuery.refetch()"
        @run-one="account => runDailyOne(account)"
        @run-all="runDailyAll"
      />
      <ProxySlotTable
        v-else
        :rows="filteredSlots"
        :loading="slotsQuery.isPending.value || slotsQuery.isFetching.value"
        :error="slotsQuery.isError.value ? errorText(slotsQuery.error.value) : null"
        :is-locked="isLocked"
        @test="testSlot"
        @edit="openSlot"
        @remove="removeSlot"
        @create="openSlot()"
        @retry="slotsQuery.refetch()"
      />

      <footer class="mp-footer">
        <template v-if="tab === 'tasks'">
          <span>
            共 <span class="tx-foot-mono">{{ filteredTasks.length }}</span> /
            <span class="tx-foot-mono">{{ tasks.length }}</span> 项任务
          </span>
          <span v-if="isGrowthTasks">待处理 {{ pendingTasks }} · 已完成 {{ completedTasks }}</span>
          <span v-else>启用 {{ enabledTasks }} · 停用 {{ disabledTasks }}</span>
        </template>
        <template v-else-if="tab === 'daily'">
          <span>
            共 <span class="tx-foot-mono">{{ dailyAccounts.length }}</span> 个国际账号 ·
            今日已打 <span class="tx-foot-mono">{{ dailyAccounts.filter(item => item.status === 'done').length }}</span>
          </span>
          <span>待打卡 {{ dailyAccounts.filter(item => item.status === 'pending').length }}</span>
        </template>
        <template v-else>
          <span>
            共 <span class="tx-foot-mono">{{ filteredSlots.length }}</span> /
            <span class="tx-foot-mono">{{ slots.length }}</span> 个槽位
          </span>
          <span>启用 {{ enabledSlots }} · 已绑定 {{ totalBound }} 个账号</span>
        </template>
      </footer>
    </section>

    <ProxySlotDialog
      :open="slotOpen"
      :target="editingSlot"
      :pending="saveSlotMutation.isPending.value"
      @update:open="onSlotOpen"
      @submit="onSlotSubmit"
    />
  </div>
</template>

<style scoped src="./tasks.css"></style>
