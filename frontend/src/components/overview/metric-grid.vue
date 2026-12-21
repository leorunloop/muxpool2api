<script setup lang="ts">
import type { CurrentModel } from '@/features/overview/model'
import { Activity, Database, ShieldCheck, Zap } from 'lucide-vue-next'
import { computed } from 'vue'
import AnimatedNumber from '@/components/common/animated-number/index.vue'
import { formatNumber } from '@/lib/format'

const props = defineProps<{
  model: CurrentModel
  syncing?: boolean
}>()

function money(value: number): string {
  return Number.isFinite(value)
    ? value.toLocaleString('en-US', { minimumFractionDigits: 2, maximumFractionDigits: 2 })
    : '—'
}

function integer(value: number): string {
  return formatNumber(Math.round(value), { digits: 0 })
}

const creditDigits = computed(() => (Math.abs(props.model.callCredit) >= 1000
  ? 0
  : 2))

function formatCallCredit(value: number): string {
  return formatNumber(value, { digits: creditDigits.value })
}

function formatSuccessRate(value: number): string {
  return `${value.toFixed(1)}%`
}

const healthy = computed(() => props.model.credits > 0)
</script>

<template>
  <div
    class="grid grid-cols-[1.35fr_1fr_1fr_1fr] border-t border-[var(--border-subtle)] transition-opacity duration-200 max-[1120px]:grid-cols-2"
    :class="{ 'opacity-65': syncing }"
  >
    <section class="min-w-0 px-[18px] py-[15px]">
      <header class="flex items-center justify-between gap-2 text-[12px] font-medium text-[var(--text-muted)]">
        <span class="flex min-w-0 items-center gap-1.5">
          <Database :size="13" :stroke-width="1.75" class="shrink-0 text-[var(--text-faint)]" />
          <span class="truncate">可用积分 / 总积分</span>
        </span>
        <span class="mp-mono truncate text-[11px] font-normal text-[var(--text-faint)]" :title="model.domain">{{ model.domain }}</span>
      </header>
      <p class="mt-[5px] flex items-baseline gap-1.5 whitespace-nowrap">
        <span class="mp-mono text-[24px] font-semibold leading-[1.2] tracking-[-0.025em]" :class="healthy ? 'text-[var(--emerald)]' : 'text-[var(--text-faint)]'">
          <AnimatedNumber :value="model.credits" :formatter="money" />
        </span>
        <span class="mp-mono text-[12px] text-[var(--text-faint)]">
          / <AnimatedNumber :value="model.creditsTotal" :formatter="money" /> {{ model.unit }}
        </span>
      </p>
      <p class="mt-[5px] truncate text-[12px] leading-[1.4] text-[var(--text-faint)]">
        <strong class="font-medium text-[var(--text-primary)]"><AnimatedNumber :value="model.accounts" :formatter="integer" /></strong>/<AnimatedNumber :value="model.accountsTotal" :formatter="integer" /> 账号可用 · {{ model.keys }} 个 Key
      </p>
    </section>

    <section class="min-w-0 border-l border-[var(--border-subtle)] px-[18px] py-[15px]">
      <header class="flex items-center gap-1.5 text-[12px] font-medium text-[var(--text-muted)]">
        <Activity :size="13" :stroke-width="1.75" class="text-[var(--text-faint)]" />
        <span class="truncate">网关调用量</span>
      </header>
      <p class="mt-[5px] flex items-baseline gap-1 whitespace-nowrap">
        <span class="mp-mono text-[24px] font-semibold leading-[1.2] tracking-[-0.025em] text-[var(--text-strong)]">
          <AnimatedNumber :value="model.requests" :formatter="integer" />
        </span>
        <span class="text-[12px] leading-none text-[var(--text-faint)]">次</span>
      </p>
      <p class="mt-[5px] truncate text-[12px] leading-[1.4] text-[var(--text-faint)]">
        自上次额度刷新以来
      </p>
    </section>

    <section class="min-w-0 border-l border-[var(--border-subtle)] px-[18px] py-[15px] max-[1120px]:border-l-0 max-[1120px]:border-t">
      <header class="flex items-center gap-1.5 text-[12px] font-medium text-[var(--text-muted)]">
        <Zap :size="13" :stroke-width="1.75" class="text-[var(--text-faint)]" />
        <span class="truncate">积分消耗</span>
      </header>
      <p class="mt-[5px] flex items-baseline gap-1 whitespace-nowrap">
        <span class="mp-mono text-[24px] font-semibold leading-[1.2] tracking-[-0.025em] text-[var(--text-strong)]">
          <AnimatedNumber :value="model.callCredit" :formatter="formatCallCredit" />
        </span>
        <span class="text-[12px] leading-none text-[var(--text-faint)]">{{ model.unit }}</span>
      </p>
      <p class="mt-[5px] truncate text-[12px] leading-[1.4] text-[var(--text-faint)]">
        按渠道计费口径
      </p>
    </section>

    <section class="min-w-0 border-l border-[var(--border-subtle)] px-[18px] py-[15px] max-[1120px]:border-t">
      <header class="flex items-center gap-1.5 text-[12px] font-medium text-[var(--text-muted)]">
        <ShieldCheck :size="13" :stroke-width="1.75" class="text-[var(--text-faint)]" />
        <span class="truncate">请求成功率</span>
      </header>
      <p class="mt-[5px] flex items-baseline gap-1 whitespace-nowrap">
        <span class="mp-mono text-[24px] font-semibold leading-[1.2] tracking-[-0.025em] text-[var(--text-strong)]">
          <AnimatedNumber v-if="model.hasSuccessRate" :value="model.successRate" :formatter="formatSuccessRate" />
          <template v-else>—</template>
        </span>
      </p>
      <p class="mt-[5px] truncate text-[12px] leading-[1.4] text-[var(--text-faint)]">
        <template v-if="model.hasSuccessRate">
          基于最新 <AnimatedNumber :value="model.sampled" :formatter="integer" /> 次请求
        </template>
        <template v-else>
          暂无请求样本
        </template>
      </p>
    </section>
  </div>
</template>
