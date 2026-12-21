import type { UsageRow } from './types'
import { dayjs } from '@/lib/format'
import { formatCost, formatCredit } from './normalize'

const CSV_HEADER = [
  '时间',
  '模型',
  '渠道',
  '结果',
  'Token',
  '积分',
  '费用(CNY)',
  '耗时(ms)',
]

function csvCell(value: string | number): string {
  const text = String(value)
  return /[",\n]/.test(text)
    ? `"${text.replace(/"/g, '""')}"`
    : text
}

export function toCsv(rows: UsageRow[]): string {
  const lines = [
    CSV_HEADER.join(','),
  ]
  for (const row of rows) {
    lines.push([
      row.at === null
        ? ''
        : dayjs.unix(row.at).toISOString(),
      row.model,
      row.realm,
      row.outcome,
      row.tokens,
      formatCredit(row.credit),
      formatCost(row.costCny),
      row.latencyMs ?? '',
    ].map(csvCell).join(','))
  }
  return lines.join('\n')
}

export function toJson(rows: UsageRow[]): string {
  return JSON.stringify(rows.map(row => ({
    ...row,
    creditText: formatCredit(row.credit),
    costText: formatCost(row.costCny),
  })), null, 2)
}
