import type { ActionSpec, ImportKind, ToolbarSpec } from '../actions'
import type { AccountsFetchResult, NormalizedAccount, QuotaPackage } from '../types'
import type { ChannelAdapter } from './base'
import { fetchQuworkPool } from '@/api/channels/pool'
import { endpoints } from '@/api/endpoints'
import { okMessage, resultMessage, testMessage } from '../actions'
import { asBoolean, asNumber, buildAccount, daysUntil, parseLocalDateTime } from '../shared/normalize'
import { summarizeAccounts } from '../shared/summarize'
import { editField, emptyResult, unavailableReason } from './base'

type Json = Record<string, unknown>

export function normalizeQuworkAccount(value: unknown): NormalizedAccount {
  const raw = (value ?? {}) as Json
  const credits = (raw.credits ?? {}) as Json
  const checkin = (raw.checkin ?? {}) as Json
  const expiresAt = parseLocalDateTime(raw.expires_at)
  const disabled = asBoolean(raw.disabled)
  const expired = asBoolean(raw.expired)
  const cooling = asBoolean(raw.cooling)
  const status: NormalizedAccount['status']
    = disabled
      ? 'disabled'
      : expired
        ? 'expired'
        : cooling ? 'cooling' : 'ready'
  const limited = asNumber(credits.limited)
  const permanent = asNumber(credits.permanent)
  const limit = limited === null && permanent === null
    ? null
    : (limited ?? 0) + (permanent ?? 0)
  const packages: QuotaPackage[] = []
  if (limited !== null && limited > 0) {
    packages.push({
      name: '限时积分',
      limit: null,
      remain: limited,
      expireAt: null,
    })
  }
  if (permanent !== null && permanent > 0) {
    packages.push({
      name: '永久积分',
      limit: null,
      remain: permanent,
      expireAt: null,
    })
  }

  return buildAccount({
    uid: raw.uid,
    channel: 'quwork',
    nickname: raw.nickname ?? raw.username,
    label: raw.nickname ?? raw.username,
    enabled: !disabled,
    status,
    quota: {
      remain: credits.remain,
      limit,
      used: null,
      unit: 'points',
    },
    packages,
    expiresAt,
    quotaExpiresAt: null,
    daysRemaining: daysUntil(expiresAt),
    note: raw.note,
    plan: asBoolean(credits.subscription)
      ? '订阅版'
      : '免费版',
    checkedInToday: checkin.ok,
    checkinCredits: checkin.points,
    cooldownSeconds: 0,
    lastError: raw.reason,
    extra: {
      username: raw.username,
      phone: raw.phone,
      source: raw.source,
      apiKeyMasked: raw.api_key_masked,
      hasAccessToken: raw.has_access_token,
      limited,
      permanent,
      tokenRemaining: raw.token_remaining,
      activeConcurrent: raw.active_concurrent,
      maxConcurrent: raw.max_concurrent,
      weight: raw.weight,
      disabledModels: Array.isArray(raw.disabled_models)
        ? raw.disabled_models
        : [],
      proxySlot: raw.proxy_slot,
      tasksEnabled: asBoolean(raw.tasks_enabled, true),
      checkinGranted: checkin.granted,
      checkinPoints: checkin.points,
      checkinStreak: checkin.consecutive_days,
      checkinDate: checkin.date,
      creditsFetchedAt: credits.fetched_at,
    },
    raw,
  })
}

function toggle(enable: boolean): ActionSpec {
  return {
    id: enable ? 'enable' : 'disable',
    label: enable ? '启用' : '停用',
    endpoint: enable ? endpoints.channels.quwork.account.enable : endpoints.channels.quwork.account.disable,
    body: account => ({ uid: account.uid }),
    describe: okMessage(enable ? '启用' : '停用'),
  }
}

const actions: ActionSpec[] = [
  {
    id: 'checkin',
    label: '签到',
    endpoint: endpoints.channels.quwork.account.checkin,
    body: account => ({ uid: account.uid }),
    describe: result => resultMessage('签到')(result),
  },
  {
    id: 'credits-refresh',
    label: '刷新积分',
    endpoint: endpoints.channels.quwork.creditsRefresh,
    body: account => ({ uid: account.uid }),
    describe: result => okMessage('积分刷新')(result),
  },
  {
    id: 'test',
    label: '测试',
    endpoint: endpoints.channels.quwork.account.test,
    timeoutMs: 35_000,
    body: account => ({ uid: account.uid }),
    describe: result => testMessage(result),
  },
  {
    id: 'clear-cooldown',
    label: '清除冷却',
    endpoint: endpoints.channels.quwork.account.clearCooldown,
    body: account => ({ uid: account.uid }),
    describe: result => okMessage('清除冷却')(result),
  },
  toggle(true),
  toggle(false),
  {
    id: 'delete',
    label: '删除',
    endpoint: endpoints.channels.quwork.account.delete,
    body: account => ({ uid: account.uid }),
    danger: true,
    confirm: account => `确认删除 QuWork 账号「${account.label}」？`,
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
    endpoint: endpoints.channels.quwork.creditsRefresh,
    describe: result => okMessage('积分刷新')(result),
  },
  {
    id: 'checkin-all',
    label: '全员签到',
    endpoint: endpoints.channels.quwork.account.checkin,
    confirm: '将对全部 QuWork 账号执行签到，继续？',
    describe: result => resultMessage('签到')(result),
  },
  {
    id: 'models-refresh',
    label: '刷新模型',
    endpoint: endpoints.channels.quwork.modelsRefresh,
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
    label: '扫码授权',
    description: '用微信扫描二维码授权登录，自动获取 API Key 入池（无需手动粘贴）',
    endpoint: endpoints.channels.quwork.qrStart,
    mode: 'oauth',
    oauth: {
      pollEndpoint: endpoints.channels.quwork.qrPoll,
      cancelEndpoint: endpoints.channels.quwork.qrCancel,
      urlFields: ['qrcode_url'],
      imageFields: ['image'],
      idFields: ['id'],
      doneValues: ['confirmed'],
      intervalMs: 3000,
      timeoutMs: 180_000,
    },
  },
  {
    id: 'api-key',
    label: '粘贴密钥',
    description: '填写 QuWork API Key（必填），可附带 access_token 与备注',
    endpoint: endpoints.channels.quwork.account.add,
    mode: 'secret',
    fields: [
      {
        key: 'api_key',
        label: 'API Key',
        required: true,
        type: 'password',
      },
      { key: 'access_token', label: 'Access Token（可选）', type: 'password' },
      { key: 'nickname', label: '昵称（可选）', type: 'text' },
      { key: 'note', label: '备注（可选）', type: 'text' },
    ],
  },
]

export const quworkAdapter: ChannelAdapter = {
  id: 'quwork',
  label: 'QuWork',
  shortLabel: 'QuWork',
  description: 'QuWork 账号池（微信扫码 / API Key）',
  async fetch(): Promise<AccountsFetchResult> {
    try {
      const pool = await fetchQuworkPool()
      const accounts = pool.accounts.map(item => normalizeQuworkAccount(item))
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
    'expiry',
    'checkin',
    'concurrency',
    'proxy',
    'source',
    'updated',
  ],
  editable: {
    note: {
      ...editField(endpoints.channels.quwork.account.note, 'note'),
      maxLength: 120,
    },
    tasks: editField<boolean>(endpoints.channels.quwork.account.tasks, 'enabled'),
    proxy: editField(endpoints.channels.quwork.account.proxy, 'slot_id'),
    weight: editField<number>(endpoints.channels.quwork.account.weight, 'weight'),
    disabledModels: editField<string[]>(endpoints.channels.quwork.account.disabledModels, 'disabled_models'),
  },
}
