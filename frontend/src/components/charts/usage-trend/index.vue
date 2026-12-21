<script setup lang="ts">
import type { UsagePoint } from '@/features/usage/types'
import { computed } from 'vue'
import VChart from 'vue-echarts'
import { baseChartOption, chartPalette } from '@/lib/echarts'
import { formatDateTime } from '@/lib/format'
import { useAppStore } from '@/stores/app'

const props = withDefaults(defineProps<{
  points: UsagePoint[]
  mode?: 'tokens' | 'credit'
}>(), {
  mode: 'tokens',
})

const app = useAppStore()

const option = computed(() => {
  const palette = chartPalette(app.isDark)
  const isCredit = props.mode === 'credit'
  return {
    ...baseChartOption(app.isDark),
    grid: {
      left: 12,
      right: 16,
      top: 28,
      bottom: 8,
      containLabel: true,
    },
    legend: {
      top: 0,
      right: 0,
      textStyle: { color: palette.axis, fontSize: 11 },
    },
    xAxis: {
      type: 'category',
      boundaryGap: false,
      data: props.points.map(point => formatDateTime(point.at, 'MM-DD HH:mm', '')),
      axisLine: {
        lineStyle: { color: palette.split },
      },
      axisLabel: { color: palette.axis, fontSize: 10 },
    },
    // 请求数与 Token / 积分量级不同，分轴展示避免曲线被压平
    yAxis: [
      {
        type: 'value',
        splitLine: {
          lineStyle: { color: palette.split },
        },
        axisLabel: { color: palette.axis, fontSize: 10 },
      },
      {
        type: 'value',
        splitLine: { show: false },
        axisLabel: {
          color: palette.axis,
          fontSize: 10,
          formatter: (value: number) => {
            if (isCredit) {
              if (value >= 1e3) {
                return `${(value / 1e3).toFixed(1).replace(/\.0$/, '')}K`
              }
              return Number.isInteger(value)
                ? String(value)
                : value.toFixed(1)
            }
            if (value >= 1e6) {
              return `${(value / 1e6).toFixed(1).replace(/\.0$/, '')}M`
            }
            if (value >= 1e3) {
              return `${Math.round(value / 1e3)}K`
            }
            return String(value)
          },
        },
      },
    ],
    tooltip: { trigger: 'axis' },
    series: [
      {
        name: '请求数',
        type: 'line',
        yAxisIndex: 0,
        smooth: true,
        showSymbol: false,
        data: props.points.map(point => point.requests),
        areaStyle: { opacity: 0.08 },
      },
      isCredit
        ? {
            name: '积分',
            type: 'line',
            yAxisIndex: 1,
            smooth: true,
            showSymbol: false,
            data: props.points.map(point => Number(point.credit.toFixed(2))),
            areaStyle: { opacity: 0.1 },
          }
        : {
            name: 'Token',
            type: 'line',
            yAxisIndex: 1,
            smooth: true,
            showSymbol: false,
            data: props.points.map(point => point.tokens),
          },
    ],
  }
})
</script>

<template>
  <div class="h-full w-full">
    <VChart :option="option" autoresize class="h-full w-full" />
  </div>
</template>
