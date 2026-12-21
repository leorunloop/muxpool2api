/**
 * ECharts 唯一注册入口：按需 tree-shaking，禁止 `import * as echarts from 'echarts'`。
 * 只注册 M3 用到的折线/柱状/饼图与网格、提示框、图例、Canvas 渲染器。
 * 路由 `/usage` 通过 `() => import('vue-echarts')` 间接加载本文件，形成独立 chunk。
 */
import { BarChart, LineChart, PieChart } from 'echarts/charts'
import {
  DatasetComponent,
  GridComponent,
  LegendComponent,
  TitleComponent,
  TooltipComponent,
  TransformComponent,
} from 'echarts/components'
import { use } from 'echarts/core'
import { CanvasRenderer } from 'echarts/renderers'

use([
  LineChart,
  BarChart,
  PieChart,
  GridComponent,
  TooltipComponent,
  LegendComponent,
  TitleComponent,
  DatasetComponent,
  TransformComponent,
  CanvasRenderer,
])

export interface ChartPalette {
  text: string
  axis: string
  split: string
  tooltipBg: string
  tooltipBorder: string
  series: readonly string[]
}

/**
 * 图表配色：随 `useAppStore().isDark` 切换，避免在图表容器里手写两套色值。
 * 前端只做展示，颜色与 Tailwind 的 chart token 保持同族。
 */
export function chartPalette(isDark: boolean): ChartPalette {
  return isDark
    ? {
        text: '#e5e7eb',
        axis: '#9ca3af',
        split: 'rgba(148, 163, 184, 0.18)',
        tooltipBg: '#1f2937',
        tooltipBorder: 'rgba(148, 163, 184, 0.35)',
        series: [
          '#60a5fa',
          '#34d399',
          '#fbbf24',
          '#f472b6',
          '#a78bfa',
          '#22d3ee',
        ],
      }
    : {
        text: '#374151',
        axis: '#6b7280',
        split: 'rgba(107, 114, 128, 0.16)',
        tooltipBg: '#ffffff',
        tooltipBorder: 'rgba(107, 114, 128, 0.3)',
        series: [
          '#2563eb',
          '#059669',
          '#d97706',
          '#db2777',
          '#7c3aed',
          '#0891b2',
        ],
      }
}

/** 图表通用 tooltip/文案样式，调用方只覆盖 series 与坐标轴数据。 */
export function baseChartOption(isDark: boolean): Record<string, unknown> {
  const palette = chartPalette(isDark)
  return {
    textStyle: { color: palette.text },
    tooltip: {
      backgroundColor: palette.tooltipBg,
      borderColor: palette.tooltipBorder,
      textStyle: { color: palette.text },
    },
    color: [...palette.series],
    animationDuration: 320,
  }
}
