<script setup lang="ts">
import type { TaskGrowthSummary } from '@/features/tasks/types'
import { Cat, CirclePlay, Gift, Sparkles } from 'lucide-vue-next'
import { computed } from 'vue'

const props = defineProps<{
  growth: TaskGrowthSummary | null
  busy: boolean
  scopeHint?: string
}>()

const emit = defineEmits<{
  runAll: []
  travel: []
  streakBonus: []
}>()

const tiers = [
  { key: '7d', label: '7 天' },
  { key: '14d', label: '14 天' },
  { key: '28d', label: '28 天' },
] as const

const travelLabel = computed(() => {
  switch (props.growth?.travelState) {
    case 'traveling':
      return '猫猫正在旅行'
    case 'arrived':
      return '猫猫已归来，可领奖'
    case 'idle':
      return '猫猫在家休息'
    default:
      return '旅行状态未知'
  }
})

const travelActionLabel = computed(() => {
  if (props.growth?.travelState === 'arrived')
    return '领猫猫旅行奖励'
  if (props.growth?.travelState === 'idle')
    return '派猫猫旅行'
  return '猫猫旅行'
})

const hasReadyTier = computed(() =>
  tiers.some((tier) => {
    const status = props.growth?.tierStatuses[tier.key] ?? 'locked'
    return status !== 'locked' && status !== 'claimed'
  }) || (props.growth?.lotteryChances ?? 0) > 0,
)

function tierClass(status: string): string {
  if (status === 'claimed')
    return 'is-claimed'
  if (status === 'locked')
    return 'is-locked'
  return 'is-ready'
}

function tierText(status: string): string {
  if (status === 'claimed')
    return '已领取'
  if (status === 'locked')
    return '未解锁'
  return '可兑换'
}
</script>

<template>
  <section class="tx-growth" aria-label="国内成长福利">
    <div class="tx-growth-body">
      <div class="tx-growth-metrics">
        <span class="tx-growth-title">成长福利</span>
        <span class="tx-growth-chip">
          <Sparkles class="size-3.5 text-amber-500" aria-hidden="true" />
          能量 <b>{{ growth?.energy ?? 0 }}</b>
        </span>
        <span class="tx-growth-chip">
          连签 <b>{{ growth?.streakDays ?? 0 }}</b> 天
        </span>
        <span class="tx-growth-chip">
          补签卡 <b>{{ growth?.makeupCards ?? 0 }}</b>
        </span>
        <span class="tx-growth-chip">
          抽奖 <b>{{ growth?.lotteryChances ?? 0 }}</b> 次
        </span>
      </div>

      <div class="tx-growth-badges">
        <span class="tx-growth-travel" :class="`is-${growth?.travelState ?? 'unknown'}`">
          <Cat class="size-3.5" aria-hidden="true" />
          {{ travelLabel }}
        </span>
        <span class="tx-growth-sep" aria-hidden="true" />
        <div class="tx-growth-tiers">
          <span
            v-for="tier in tiers"
            :key="tier.key"
            class="tx-tier"
            :class="tierClass(growth?.tierStatuses[tier.key] ?? 'locked')"
          >
            {{ tier.label }}
            <em>{{ tierText(growth?.tierStatuses[tier.key] ?? 'locked') }}</em>
          </span>
        </div>
      </div>
    </div>

    <div class="tx-growth-actions">
      <button
        type="button"
        class="mp-btn is-compact"
        :title="scopeHint ? `执行成长任务（${scopeHint}）` : '执行成长任务'"
        :disabled="busy"
        @click="emit('runAll')"
      >
        <CirclePlay class="size-3.5" aria-hidden="true" />
        执行成长任务
      </button>
      <button
        type="button"
        class="mp-btn is-compact"
        :class="{ 'is-accent': growth?.travelState === 'arrived' }"
        :title="scopeHint ? `猫猫旅行（${scopeHint}）` : undefined"
        :disabled="busy || growth?.travelState === 'traveling'"
        @click="emit('travel')"
      >
        <Cat class="size-3.5" aria-hidden="true" />
        {{ travelActionLabel }}
      </button>
      <button
        type="button"
        class="mp-btn is-compact"
        :class="{ 'is-accent': hasReadyTier }"
        :title="scopeHint ? `连签福利 / 抽奖（${scopeHint}）` : undefined"
        :disabled="busy"
        @click="emit('streakBonus')"
      >
        <Gift class="size-3.5" aria-hidden="true" />
        连签福利 / 抽奖
      </button>
    </div>
  </section>
</template>

<style scoped>
.tx-growth {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 10px 16px;
  padding: 10px 16px;
  border-bottom: 1px solid var(--border-subtle);
  background: var(--bg-subtle);
}

.tx-growth-body {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px 16px;
  min-width: 0;
}

.tx-growth-metrics {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px 12px;
}

.tx-growth-title {
  font-size: 11px;
  font-weight: 600;
  letter-spacing: 0.04em;
  color: var(--text-faint);
}

.tx-growth-chip {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  font-size: 12px;
  color: var(--text-secondary);
}

.tx-growth-chip b {
  font-family: var(--font-mono);
  font-size: 12px;
  font-weight: 600;
  color: var(--text-strong);
  font-variant-numeric: tabular-nums;
}

.tx-growth-badges {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px 8px;
}

.tx-growth-sep {
  width: 1px;
  height: 12px;
  background: var(--border-default);
}

.tx-growth-travel {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 2px 8px;
  border: 1px solid var(--border-subtle);
  border-radius: 999px;
  background: var(--bg-surface);
  font-size: 11px;
  font-weight: 500;
  color: var(--text-muted);
}

.tx-growth-travel.is-arrived {
  border-color: color-mix(in srgb, var(--amber) 45%, transparent);
  background: color-mix(in srgb, var(--amber) 10%, transparent);
  color: var(--amber);
}

.tx-growth-travel.is-traveling {
  border-color: color-mix(in srgb, var(--emerald) 40%, transparent);
  background: color-mix(in srgb, var(--emerald) 8%, transparent);
  color: var(--emerald);
}

.tx-growth-tiers {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}

.tx-tier {
  display: inline-flex;
  align-items: baseline;
  gap: 4px;
  padding: 2px 7px;
  border: 1px solid var(--border-subtle);
  border-radius: 4px;
  background: var(--bg-surface);
  font-size: 11px;
  color: var(--text-secondary);
}

.tx-tier em {
  font-style: normal;
  color: var(--text-faint);
}

.tx-tier.is-ready {
  border-color: color-mix(in srgb, var(--emerald) 45%, transparent);
  background: color-mix(in srgb, var(--emerald) 8%, transparent);
  color: var(--text-strong);
}

.tx-tier.is-ready em {
  font-weight: 500;
  color: var(--emerald);
}

.tx-tier.is-claimed {
  background: var(--bg-sunken);
  color: var(--text-muted);
}

.tx-tier.is-claimed em {
  color: var(--text-faint);
}

.tx-tier.is-locked {
  opacity: 0.65;
}

.tx-growth-actions {
  display: flex;
  flex-shrink: 0;
  gap: 6px;
  margin-left: auto;
}

.mp-btn.is-accent {
  border-color: color-mix(in srgb, var(--amber) 45%, transparent);
  background: color-mix(in srgb, var(--amber) 10%, transparent);
  color: var(--amber);
}

.mp-btn.is-accent:hover:not(:disabled) {
  border-color: color-mix(in srgb, var(--amber) 65%, transparent);
  background: color-mix(in srgb, var(--amber) 16%, transparent);
}
</style>
