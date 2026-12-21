import type { ActionSpec, ImportKind, ToolbarSpec } from '../actions'
import type { AccountsFetchResult, NormalizedAccount } from '../types'
import type { ApiError } from '@/api/errors'
import type { ChannelId } from '@/types/api'

export type ColumnKey
  = | 'account'
    | 'status'
    | 'quota'
    | 'expiry'
    | 'checkin'
    | 'plan'
    | 'concurrency'
    | 'proxy'
    | 'source'
    | 'updated'

export interface ChannelAdapter {
  id: ChannelId
  label: string
  shortLabel: string
  description: string
  /** 拉取并归一化整池账号 */
  fetch: () => Promise<AccountsFetchResult>
  /** 行内动作（顺序即菜单顺序） */
  actions: ActionSpec[]
  /** 工具栏批量动作 */
  toolbar: ToolbarSpec[]
  /** 导入入口 */
  imports: ImportKind[]
  /** 该渠道要展示的可选列 */
  columns: ColumnKey[]
  /** 可在抽屉里就地编辑的字段（接口形态各渠道不同） */
  editable: EditableConfig
}

/**
 * 可编辑字段：endpoint 之外必须声明 body 的拼法。
 * 同一语义在不同渠道的字段名不同（WorkBuddy 用 proxySlot/tasksEnabled，
 * 其他渠道用 slot_id/enabled），不能由抽屉硬编码 body。
 */
export interface EditableField<T> {
  endpoint: string
  buildBody: (account: NormalizedAccount, value: T) => Record<string, unknown>
}

export interface EditableConfig {
  note?: EditableField<string> & { maxLength: number }
  tasks?: EditableField<boolean> & { isEnabled?: (account: NormalizedAccount) => boolean }
  proxy?: EditableField<string>
  weight?: EditableField<number>
  disabledModels?: EditableField<string[]>
  product?: { endpoint: string, options: { value: string, label: string }[] }
}

/** 最常见形态：`{uid, [key]: value}` */
export function editField<T = string>(endpoint: string, key: string): EditableField<T> {
  return {
    endpoint,
    buildBody: (account, value) => ({ uid: account.uid, [key]: value }),
  }
}

export function emptyResult(reason: string | null, accounts: NormalizedAccount[] = []): AccountsFetchResult {
  return {
    accounts,
    summary: {
      total: 0,
      enabled: 0,
      healthy: 0,
      cooling: 0,
      expired: 0,
      attention: 0,
      quotaRemain: 0,
      quotaLimit: 0,
    },
    enabled: reason === null,
    disabledReason: reason,
    health: null,
    fetchedAt: Date.now(),
  }
}

/** 渠道未启用（503）不是错误，而是「去设置页打开」的引导态 */
export function unavailableReason(error: unknown): string | null {
  if (error === null || error === undefined || typeof error !== 'object')
    return null
  const api = error as ApiError
  if (api.status === 503) {
    return api.message !== ''
      ? api.message
      : '该渠道尚未启用'
  }
  return null
}

export function healthOf(value: unknown): { ok: boolean, message: string } | null {
  if (value === null || value === undefined || typeof value !== 'object')
    return null
  const record = value as Record<string, unknown>
  const ok = record.ok === undefined
    ? true
    : Boolean(record.ok)
  const message = typeof record.message === 'string'
    ? record.message
    : ''
  return { ok, message }
}
