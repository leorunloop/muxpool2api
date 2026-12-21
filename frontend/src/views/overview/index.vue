<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted } from 'vue'
import { toast } from 'vue-sonner'
import GatewayControl from '@/components/overview/gateway-control.vue'
import MetricGrid from '@/components/overview/metric-grid.vue'
import RealmTabs from '@/components/overview/realm-tabs.vue'
import RecentRequests from '@/components/overview/recent-requests.vue'
import SchedulerBar from '@/components/overview/scheduler-bar.vue'
import { OVERVIEW_INTERVAL, useOverview } from '@/features/overview/useOverview'
import { useTopbarStore } from '@/stores/topbar'

const topbar = useTopbarStore()

const {
  accountsQuery,
  activeMeta,
  activeRealm,
  activeView,
  current,
  defaultRealm,
  realmLabels,
  recentLimit,
  recentPage,
  total: recentTotal,
  totalPages: recentTotalPages,
  rows,
  schedulerBusy,
  schedulerEnabled,
  schedulerQuery,
  setDefaultRealm,
  setRealm,
  setRecentLimit,
  setRecentPage,
  toggleScheduler,
  refreshAll,
  refreshing,
  runSchedulerNow,
} = useOverview()

const accountNames = computed<Record<string, string>>(() => {
  const names: Record<string, string> = {}
  for (const row of (accountsQuery.data.value?.accounts ?? [])) {
    if (row.uid) {
      names[row.uid] = row.nickname || row.uid.slice(0, 8)
    }
  }
  return names
})

const schedulerTimes = computed(() => {
  const raw = schedulerQuery.data.value
  return {
    lastRun: raw?.last_run_time,
    nextRun: raw?.next_run_time,
  }
})

async function onManualRefresh(): Promise<void> {
  try {
    await refreshAll({ syncUpstream: true })
  }
  catch (error) {
    toast.error(error instanceof Error
      ? `上游积分刷新失败（已重载本地数据）：${error.message}`
      : '上游积分刷新失败（已重载本地数据）')
  }
}

function syncTopbar(): void {
  topbar.setActions({
    syncLabel: `实时 · ${OVERVIEW_INTERVAL / 1000}s`,
    refresh: onManualRefresh,
    busy: refreshing,
  })
}

async function switchDefaultRealm(realm: string): Promise<void> {
  try {
    await setDefaultRealm(realm)
    toast.success('默认出口已切换')
  }
  catch (error) {
    toast.error(error instanceof Error
      ? error.message
      : '切换默认出口失败')
  }
}

async function onRunNow(): Promise<void> {
  try {
    await runSchedulerNow()
    toast.success('账号巡检已触发')
  }
  catch (error) {
    toast.error(error instanceof Error
      ? error.message
      : '账号巡检触发失败')
  }
}

async function onToggleScheduler(next: boolean): Promise<void> {
  try {
    const actual = await toggleScheduler(next)
    toast.success(actual ? '调度器已恢复' : '调度器已暂停')
  }
  catch (error) {
    toast.error(error instanceof Error
      ? error.message
      : '调度器状态更新失败')
  }
}

onMounted(syncTopbar)
onBeforeUnmount(() => topbar.clearActions())
</script>

<template>
  <div class="flex h-full min-h-0 flex-col gap-4 overflow-hidden px-4 py-5 lg:px-6" data-testid="overview-page">
    <section class="flex min-h-0 w-full min-w-0 flex-col overflow-visible rounded-[8px] border border-[var(--border-default)] bg-[var(--bg-surface)] shadow-[var(--shadow-xs)]">
      <header class="flex flex-wrap items-center justify-between gap-4 rounded-t-[8px] px-[18px] py-[10px] max-[860px]:gap-2">
        <div class="-ml-2.5 flex min-w-0 flex-1 items-center">
          <RealmTabs :views="realmLabels" :active="activeRealm" @select="setRealm" />
        </div>
        <GatewayControl :views="realmLabels" :current="defaultRealm" :key-count="current.keys" @select="switchDefaultRealm" />
      </header>

      <MetricGrid :model="current" :syncing="refreshing" />

      <SchedulerBar
        :enabled="schedulerEnabled"
        :last-run="schedulerTimes.lastRun"
        :next-run="schedulerTimes.nextRun"
        :run-busy="schedulerBusy"
        :toggle-busy="schedulerBusy"
        @trigger="onRunNow"
        @toggle="onToggleScheduler"
      />
    </section>

    <RecentRequests
      :rows="rows"
      :total="recentTotal"
      :page="recentPage"
      :total-pages="Math.max(1, recentTotalPages)"
      :limit="recentLimit"
      :realm-label="activeView?.label ?? activeMeta.label"
      :source="current.source"
      :account-names="accountNames"
      :loading="refreshing"
      @update:page="setRecentPage"
      @update:limit="setRecentLimit"
    />
  </div>
</template>
