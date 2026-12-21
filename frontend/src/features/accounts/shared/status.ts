import type { AccountStatus } from '../types'

export interface StatusView {
  label: string
  variant: 'default' | 'success' | 'warning' | 'danger' | 'muted' | 'outline'
}

const STATUS_VIEW: Record<AccountStatus, StatusView> = {
  ready: { label: '可用', variant: 'success' },
  cooling: { label: '冷却中', variant: 'warning' },
  exhausted: { label: '额度耗尽', variant: 'warning' },
  expired: { label: '已过期', variant: 'danger' },
  disabled: { label: '已停用', variant: 'muted' },
  error: { label: '异常', variant: 'danger' },
  unknown: { label: '未知', variant: 'outline' },
}

export function statusView(status: AccountStatus): StatusView {
  return STATUS_VIEW[status] ?? STATUS_VIEW.unknown
}
