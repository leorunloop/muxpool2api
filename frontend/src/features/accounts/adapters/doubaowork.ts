import type { ActionSpec, ImportKind, ToolbarSpec } from '../actions'
import type { AccountsFetchResult, NormalizedAccount, QuotaPackage } from '../types'
import type { ChannelAdapter } from './base'
import { fetchDoubaoworkPool } from '@/api/channels/pool'
import { endpoints } from '@/api/endpoints'
import { okMessage, resultMessage, testMessage } from '../actions'
import { asBoolean, asMilliseconds, asNumber, buildAccount, daysUntil } from '../shared/normalize'
import { summarizeAccounts } from '../shared/summarize'
import { editField, emptyResult, unavailableReason } from './base'

type Json = Record<string, unknown>

function parseDoubaoworkPackages(quota: Json): { packages: QuotaPackage[], earliestExpireAt: number | null } {
  const rawGroups = Array.isArray(quota.groups)
    ? quota.groups
    : []
  const packages: QuotaPackage[] = []
  let earliestExpireAt: number | null = null
  for (const item of rawGroups) {
    if (item === null || typeof item !== 'object' || Array.isArray(item))
      continue
    const row = item as Json
    const total = asNumber(row.total)
    const used = asNumber(row.used) ?? 0
    if ((total === null || total <= 0) && used <= 0)
      continue
    const name = typeof row.name === 'string' && row.name.trim() !== ''
      ? row.name.trim()
      : '通用额度'
    const endRaw = asNumber(row.end_time)
    const expireAt = endRaw !== null && endRaw > 0
      ? asMilliseconds(endRaw)
      : null
    if (expireAt !== null && (earliestExpireAt === null || expireAt < earliestExpireAt))
      earliestExpireAt = expireAt
    packages.push({
      name,
      limit: total !== null && total > 0
        ? total
        : null,
      remain: total !== null && total > 0
        ? Math.max(0, total - used)
        : null,
      expireAt,
    })
  }
  return { packages, earliestExpireAt }
}

/** doubaowork 后端账号视图 → 统一领域模型。 */
export function normalizeDoubaoworkAccount(value: unknown): NormalizedAccount {
  const raw = (value ?? {}) as Json
  const quota = (raw.quota ?? {}) as Json
  const checkin = (raw.checkin ?? {}) as Json
  const state = typeof raw.state === 'string'
    ? raw.state
    : ''
  const disabled = asBoolean(raw.disabled) || state === 'disabled'
  const cooling = state === 'cooling'
  const exhausted = state === 'exhausted'
  const status: NormalizedAccount['status']
    = disabled
      ? 'disabled'
      : cooling
        ? 'cooling'
        : exhausted ? 'exhausted' : 'ready'
  const coolUntil = asNumber(raw.cool_until) ?? 0
  const cooldownSeconds = coolUntil > 0
    ? Math.max(0, Math.round(coolUntil - Date.now() / 1000))
    : 0
  const checkinState = typeof checkin.status === 'string'
    ? checkin.status
    : ''
  const checkedInToday = checkinState === 'ok' || checkinState === 'already'

  const localAppId = typeof raw.local_app_id === 'string'
    ? raw.local_app_id.trim()
    : ''
  const plan = localAppId === '497858'
    ? '网页版'
    : localAppId === '582478'
      ? '桌面版'
      : 'Cookie 版'
  const { packages, earliestExpireAt } = parseDoubaoworkPackages(quota)

  return buildAccount({
    uid: raw.uid,
    channel: 'doubaowork',
    nickname: raw.name,
    label: raw.name ?? raw.uid,
    enabled: !disabled,
    status,
    quota: {
      remain: quota.remaining,
      limit: quota.total,
      used: quota.used,
      unit: 'credits',
    },
    packages,
    expiresAt: null,
    quotaExpiresAt: earliestExpireAt,
    daysRemaining: daysUntil(earliestExpireAt),
    note: raw.note,
    plan,
    checkedInToday,
    checkinCredits: checkin.reward,
    cooldownSeconds,
    lastError: raw.last_error,
    extra: {
      cookiePreview: raw.cookie_preview,
      hasCookie: raw.has_cookie,
      deviceId: raw.device_id,
      webId: raw.web_id,
      localAppId: raw.local_app_id,
      weight: raw.weight,
      disabledModels: Array.isArray(raw.disabled_models)
        ? raw.disabled_models
        : [],
      proxySlot: raw.proxy_slot,
      activeConcurrent: raw.active,
      errorCount: raw.error_count,
      quotaAt: raw.quota_at,
      checkinState,
      checkinDays: checkin.days,
      checkinReward: checkin.reward,
    },
    raw,
  })
}

function toggle(enable: boolean): ActionSpec {
  return {
    id: enable ? 'enable' : 'disable',
    label: enable ? '启用' : '停用',
    endpoint: enable ? endpoints.channels.doubaowork.account.enable : endpoints.channels.doubaowork.account.disable,
    body: account => ({ uid: account.uid }),
    describe: okMessage(enable ? '启用' : '停用'),
  }
}

const actions: ActionSpec[] = [
  {
    id: 'checkin',
    label: '签到',
    endpoint: endpoints.channels.doubaowork.account.checkin,
    body: account => ({ uid: account.uid }),
    describe: result => resultMessage('签到')(result),
  },
  {
    id: 'credits-refresh',
    label: '刷新积分',
    endpoint: endpoints.channels.doubaowork.creditsRefresh,
    body: account => ({ uid: account.uid }),
    describe: result => okMessage('积分刷新')(result),
  },
  {
    id: 'test',
    label: '测试',
    endpoint: endpoints.channels.doubaowork.account.test,
    timeoutMs: 35_000,
    body: account => ({ uid: account.uid }),
    describe: result => testMessage(result),
  },
  {
    id: 'clear-cooldown',
    label: '清除冷却',
    endpoint: endpoints.channels.doubaowork.account.clearCooldown,
    body: account => ({ uid: account.uid }),
    describe: result => okMessage('清除冷却')(result),
  },
  toggle(true),
  toggle(false),
  {
    id: 'delete',
    label: '删除',
    endpoint: endpoints.channels.doubaowork.account.delete,
    body: account => ({ uid: account.uid }),
    danger: true,
    confirm: account => `确认删除豆包工作账号「${account.label}」？`,
    describe: result => okMessage('删除')(result),
  },
]

const toolbar: ToolbarSpec[] = [
  {
    id: 'test-all',
    label: '一键测试',
    endpoint: '',
    batchActionId: 'test',
  },
  {
    id: 'credits-refresh',
    label: '刷新积分',
    endpoint: endpoints.channels.doubaowork.creditsRefresh,
    describe: result => okMessage('积分刷新')(result),
  },
  {
    id: 'checkin-all',
    label: '全员签到',
    endpoint: endpoints.channels.doubaowork.account.checkin,
    timeoutMs: 180_000,
    confirm: '将对全部启用且已配置 Cookie 的豆包工作账号执行签到，继续？',
    describe: result => resultMessage('签到')(result),
  },
  {
    id: 'models-refresh',
    label: '刷新模型',
    endpoint: endpoints.channels.doubaowork.modelsRefresh,
    describe: result => okMessage('模型刷新')(result),
  },
  {
    id: 'enable-all',
    label: '全部启用',
    endpoint: '',
    batchActionId: 'enable',
  },
  {
    id: 'disable-all',
    label: '全部停用',
    endpoint: '',
    batchActionId: 'disable',
    confirm: '将停用当前渠道全部已启用账号，确认？',
    danger: true,
  },
]

const imports: ImportKind[] = [
  {
    id: 'qr',
    label: '扫码登录',
    description: '用豆包 App 扫描二维码授权登录，自动获取 Cookie 入池（无需手动粘贴）',
    endpoint: endpoints.channels.doubaowork.qrStart,
    mode: 'oauth',
    oauth: {
      pollEndpoint: endpoints.channels.doubaowork.qrPoll,
      cancelEndpoint: endpoints.channels.doubaowork.qrCancel,
      urlFields: ['qrcode_url'],
      imageFields: ['image'],
      idFields: ['id'],
      doneValues: ['confirmed'],
      intervalMs: 6000,
      timeoutMs: 180_000,
    },
  },
  {
    id: 'cookie',
    label: '粘贴 Cookie',
    description: '粘贴 doubao.com 浏览器 Cookie（须含 sessionid / sid_tt / ttwid），可选设备 ID 与备注',
    endpoint: endpoints.channels.doubaowork.account.add,
    mode: 'secret',
    fields: [
      {
        key: 'cookie',
        label: 'Cookie',
        required: true,
        type: 'textarea',
        placeholder: 'sessionid=...; ttwid=...; sid_tt=...',
      },
      { key: 'name', label: '名称（可选）', type: 'text' },
      { key: 'device_id', label: 'device_id（可选）', type: 'text' },
      { key: 'web_id', label: 'web_id（可选）', type: 'text' },
      { key: 'local_app_id', label: 'local_app_id（可选）', type: 'text' },
      { key: 'note', label: '备注（可选）', type: 'text' },
    ],
  },
]

export const doubaoworkAdapter: ChannelAdapter = {
  id: 'doubaowork',
  label: '豆包工作',
  shortLabel: '豆包工作',
  description: '豆包工作（doubao.com）Cookie 账号池',
  async fetch(): Promise<AccountsFetchResult> {
    try {
      const pool = await fetchDoubaoworkPool()
      const accounts = pool.accounts.map(item => normalizeDoubaoworkAccount(item))
      return {
        accounts,
        summary: summarizeAccounts(accounts),
        enabled: true,
        disabledReason: null,
        health: null,
        fetchedAt: Date.now(),
      }
    }
    catch (error) {
      const reason = unavailableReason(error)
      if (reason !== null)
        return emptyResult(reason)
      throw error
    }
  },
  actions,
  toolbar,
  imports,
  columns: [
    'account',
    'status',
    'quota',
    'checkin',
    'concurrency',
    'proxy',
    'updated',
  ],
  editable: {
    note: {
      ...editField(endpoints.channels.doubaowork.account.note, 'note'),
      maxLength: 120,
    },
    proxy: editField(endpoints.channels.doubaowork.account.proxy, 'slot_id'),
    weight: editField<number>(endpoints.channels.doubaowork.account.weight, 'weight'),
    disabledModels: editField<string[]>(endpoints.channels.doubaowork.account.disabledModels, 'disabled_models'),
  },
}
