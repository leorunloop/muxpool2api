import type { ActionSpec, ImportKind, ToolbarSpec } from '../actions'
import type { AccountsFetchResult, NormalizedAccount } from '../types'
import type { ChannelAdapter } from './base'
import { fetchTraePool } from '@/api/channels/pool'
import { endpoints } from '@/api/endpoints'
import { describeResults, okMessage, resultMessage, testMessage } from '../actions'
import { asBoolean, asMilliseconds, asString, buildAccount, daysUntil } from '../shared/normalize'
import { summarizeAccounts } from '../shared/summarize'
import { editField, emptyResult, healthOf, unavailableReason } from './base'

type Json = Record<string, unknown>

const STATUS_MAP: Record<string, NormalizedAccount['status']> = {
  ready: 'ready',
  cooldown: 'cooling',
  cooling: 'cooling',
  exhausted: 'exhausted',
  expired: 'expired',
  disabled: 'disabled',
  no_token: 'error',
}

export function normalizeTraeAccount(value: unknown): NormalizedAccount {
  const raw = (value ?? {}) as Json
  const rawStatus = asString(raw.status) ?? ''
  // 后端字段是「秒」；用 asMilliseconds 自动区分秒/毫秒，避免毫秒值再乘 1000 溢出
  const quotaExpiresAt = asMilliseconds(raw.quota_expire_at)

  return buildAccount({
    uid: raw.uid,
    channel: 'trae',
    nickname: raw.nickname,
    label: raw.nickname,
    enabled: raw.enabled,
    status: STATUS_MAP[rawStatus] ?? 'unknown',
    quota: {
      remain: raw.quota_remain,
      limit: raw.quota_limit,
      used: raw.quota_used,
      unit: 'credits',
    },
    packages: raw.quota_packs,
    expiresAt: asMilliseconds(raw.expires_at),
    quotaExpiresAt,
    daysRemaining: daysUntil(quotaExpiresAt),
    note: raw.note,
    plan: raw.plan,
    checkedInToday: raw.checked_in_today,
    checkinCredits: raw.checkin_credits,
    cooldownSeconds: raw.cooldown_left,
    lastError: raw.last_error,
    extra: {
      source: raw.source,
      statusLabel: rawStatus,
      weight: raw.weight,
      disabledModels: Array.isArray(raw.disabled_models)
        ? raw.disabled_models
        : [],
      proxySlot: raw.proxy_slot,
      inFlight: raw.in_flight,
      tokenMask: raw.token_mask,
      hasRefreshToken: raw.has_refresh_token,
      quotaEarliest: raw.quota_earliest,
      quotaCheckedAt: raw.quota_checked_at,
      tasksEnabled: asBoolean(raw.tasks_enabled, true),
      updatedAt: raw.updated_at,
    },
    raw,
  })
}

function toggle(enable: boolean): ActionSpec {
  return {
    id: enable ? 'enable' : 'disable',
    label: enable ? '启用' : '停用',
    endpoint: enable ? endpoints.channels.trae.account.enable : endpoints.channels.trae.account.disable,
    body: account => ({ uid: account.uid }),
    describe: okMessage(enable ? '启用' : '停用'),
  }
}

const actions: ActionSpec[] = [
  {
    id: 'checkin',
    label: '签到',
    endpoint: endpoints.channels.trae.account.checkin,
    body: account => ({ uid: account.uid }),
    describe: result => resultMessage('签到')(result),
  },
  {
    id: 'credits-refresh',
    label: '刷新积分',
    endpoint: endpoints.channels.trae.creditsRefresh,
    body: account => ({ uid: account.uid }),
    describe: result => describeResults(result, '积分刷新'),
  },
  {
    id: 'refresh',
    label: '刷新凭证',
    endpoint: endpoints.channels.trae.account.refresh,
    body: account => ({ uid: account.uid }),
    describe: result => describeResults(result, '凭证刷新'),
  },
  {
    id: 'test',
    label: '测试',
    endpoint: endpoints.channels.trae.account.test,
    timeoutMs: 35_000,
    body: account => ({ uid: account.uid }),
    describe: result => testMessage(result),
  },
  {
    id: 'clear-cooldown',
    label: '清除冷却',
    endpoint: endpoints.channels.trae.account.clearCooldown,
    body: account => ({ uid: account.uid }),
    describe: result => okMessage('清除冷却')(result),
  },
  toggle(true),
  toggle(false),
  {
    id: 'delete',
    label: '删除',
    endpoint: endpoints.channels.trae.account.delete,
    body: account => ({ uid: account.uid }),
    danger: true,
    confirm: account => `确认删除 Trae 账号「${account.label}」？`,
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
    endpoint: endpoints.channels.trae.creditsRefresh,
    describe: result => describeResults(result, '积分刷新'),
  },
  {
    id: 'checkin-all',
    label: '全员签到',
    endpoint: endpoints.channels.trae.account.checkin,
    timeoutMs: 180_000,
    confirm: '将对全部启用且开启任务的 Trae 账号执行签到，继续？',
    describe: result => resultMessage('签到')(result),
  },
  {
    id: 'refresh-all',
    label: '刷新凭证',
    endpoint: endpoints.channels.trae.account.refresh,
    confirm: '将对全部 Trae 账号刷新 access_token，继续？',
    describe: result => describeResults(result, '凭证刷新'),
  },
  {
    id: 'models-refresh',
    label: '刷新模型',
    endpoint: endpoints.channels.trae.modelsRefresh,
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
    id: 'oauth',
    label: '授权登录',
    description: '生成 trae.cn 授权链接（PKCE），完成登录后自动入池',
    endpoint: endpoints.channels.trae.account.oauthStart,
    mode: 'oauth',
    oauth: {
      pollEndpoint: endpoints.channels.trae.account.oauthStatus,
      cancelEndpoint: endpoints.channels.trae.account.oauthCancel,
      manualCallback: {
        endpoint: endpoints.channels.trae.account.oauthComplete,
        fieldKey: 'callback',
        placeholder: '若自动回调失败，粘贴浏览器地址栏里的回调链接或授权码',
        completesDirectly: true,
      },
      urlFields: ['authorization_url', 'auth_url'],
      idFields: ['state'],
      doneValues: ['complete'],
    },
  },
  {
    id: 'token',
    label: '手动导入 Token',
    description: '粘贴 access_token（可选 refresh_token / 备注）',
    endpoint: endpoints.channels.trae.account.add,
    mode: 'secret',
    fields: [
      {
        key: 'access_token',
        label: 'Access Token',
        required: true,
        type: 'password',
      },
      { key: 'refresh_token', label: 'Refresh Token（可选）', type: 'password' },
      { key: 'nickname', label: '昵称（可选）', type: 'text' },
      { key: 'note', label: '备注（可选）', type: 'text' },
    ],
  },
]

export const traeAdapter: ChannelAdapter = {
  id: 'trae',
  label: 'Trae 国内版',
  shortLabel: 'Trae',
  description: 'Trae CN 账号池（OAuth / 手动 Token）',
  async fetch(): Promise<AccountsFetchResult> {
    try {
      const pool = await fetchTraePool()
      const accounts = pool.accounts.map(item => normalizeTraeAccount(item))
      return {
        accounts,
        summary: summarizeAccounts(accounts),
        enabled: true,
        disabledReason: null,
        health: healthOf(pool.health),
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
    'plan',
    'concurrency',
    'proxy',
    'source',
    'updated',
  ],
  editable: {
    note: {
      ...editField(endpoints.channels.trae.account.note, 'note'),
      maxLength: 128,
    },
    tasks: editField<boolean>(endpoints.channels.trae.account.tasks, 'enabled'),
    proxy: editField(endpoints.channels.trae.account.proxy, 'slot_id'),
    weight: editField<number>(endpoints.channels.trae.account.weight, 'weight'),
    disabledModels: editField<string[]>(endpoints.channels.trae.account.disabledModels, 'disabled_models'),
  },
}
