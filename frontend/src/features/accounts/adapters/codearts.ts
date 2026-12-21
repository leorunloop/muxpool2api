import type { ActionSpec, ImportKind, ToolbarSpec } from '../actions'
import type { AccountsFetchResult, NormalizedAccount, QuotaPackage } from '../types'
import type { ChannelAdapter } from './base'
import { fetchCodeartsPool } from '@/api/channels/pool'
import { endpoints } from '@/api/endpoints'
import { okMessage, resultMessage, testMessage } from '../actions'
import { asBoolean, asNumber, buildAccount, daysUntil, parseLocalDateTime } from '../shared/normalize'
import { summarizeAccounts } from '../shared/summarize'
import { editField, emptyResult, healthOf, unavailableReason } from './base'

type Json = Record<string, unknown>

function parseCodeartsPackages(credits: Json, fallbackEndDate: number | null): QuotaPackage[] {
  const rawList = Array.isArray(credits.packages)
    ? credits.packages
    : []
  const packages: QuotaPackage[] = []
  for (const item of rawList) {
    if (item === null || typeof item !== 'object' || Array.isArray(item))
      continue
    const row = item as Json
    const name = typeof row.name === 'string' && row.name.trim() !== ''
      ? row.name.trim()
      : '积分包'
    const limit = asNumber(row.amount ?? row.limit)
    const remain = asNumber(row.remain)
    if ((limit === null || limit <= 0) && (remain === null || remain <= 0))
      continue
    packages.push({
      name,
      limit,
      remain,
      expireAt: parseLocalDateTime(row.end_date) ?? fallbackEndDate,
    })
  }
  return packages
}

export function normalizeCodeartsAccount(value: unknown): NormalizedAccount {
  const raw = (value ?? {}) as Json
  const credits = (raw.credits ?? {}) as Json
  const checkin = (raw.checkin ?? {}) as Json
  const expiresAt = parseLocalDateTime(raw.expires_at)
  const quotaExpiresAt = parseLocalDateTime(credits.end_date)
  const disabled = asBoolean(raw.disabled)
  const cooling = asBoolean(raw.cooling)
  const status: NormalizedAccount['status'] = disabled
    ? 'disabled'
    : cooling ? 'cooling' : 'ready'

  return buildAccount({
    uid: raw.uid,
    channel: 'codearts',
    nickname: raw.nickname,
    label: raw.nickname ?? raw.name,
    enabled: !disabled,
    status,
    quota: {
      remain: credits.remain,
      limit: credits.amount,
      used: credits.used,
      unit: 'credits',
    },
    packages: parseCodeartsPackages(credits, quotaExpiresAt),
    expiresAt,
    quotaExpiresAt,
    daysRemaining: daysUntil(quotaExpiresAt ?? expiresAt),
    note: raw.note,
    plan: credits.package ?? raw.package,
    checkedInToday: asBoolean(checkin.ok),
    checkinCredits: checkin.points,
    cooldownSeconds: cooling
      ? asNumber(raw.until) ?? 0
      : 0,
    lastError: raw.last_error ?? raw.reason,
    extra: {
      tokenRemaining: raw.token_remaining,
      expiringCredits: credits.expiring,
      models: raw.models,
      activeConcurrent: raw.active_concurrent,
      maxConcurrent: raw.max_concurrent,
      weight: raw.weight,
      disabledModels: Array.isArray(raw.disabled_models)
        ? raw.disabled_models
        : [],
      proxySlot: raw.proxy_slot,
      proxy: raw.proxy,
      tasksEnabled: asBoolean(raw.tasks_enabled, true),
      errCount: raw.err_count,
      reason: raw.reason,
      coolUntil: raw.until,
      checkinDate: checkin.date,
      checkinMessage: checkin.message,
    },
    raw,
  })
}

function toggle(enable: boolean): ActionSpec {
  return {
    id: enable ? 'enable' : 'disable',
    label: enable ? '启用' : '停用',
    endpoint: enable ? endpoints.channels.codearts.account.enable : endpoints.channels.codearts.account.disable,
    body: account => ({ uid: account.uid }),
    describe: okMessage(enable ? '启用' : '停用'),
  }
}

const actions: ActionSpec[] = [
  {
    id: 'checkin',
    label: '签到',
    endpoint: endpoints.channels.codearts.account.checkin,
    body: account => ({ uid: account.uid }),
    describe: result => resultMessage('签到')(result),
  },
  {
    id: 'credits-refresh',
    label: '刷新积分',
    endpoint: endpoints.channels.codearts.creditsRefresh,
    body: account => ({ uid: account.uid }),
    describe: result => okMessage('积分刷新')(result),
  },
  {
    id: 'test',
    label: '测试',
    endpoint: endpoints.channels.codearts.account.test,
    timeoutMs: 35_000,
    body: account => ({ uid: account.uid }),
    describe: result => testMessage(result),
  },
  {
    id: 'clear-cooldown',
    label: '清除冷却',
    endpoint: endpoints.channels.codearts.account.clearCooldown,
    body: account => ({ uid: account.uid }),
    describe: result => okMessage('清除冷却')(result),
  },
  toggle(true),
  toggle(false),
  {
    id: 'delete',
    label: '删除',
    endpoint: endpoints.channels.codearts.account.delete,
    body: account => ({ uid: account.uid }),
    danger: true,
    confirm: account => `确认删除 CodeArts 账号「${account.label}」？`,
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
    endpoint: endpoints.channels.codearts.creditsRefresh,
    describe: result => okMessage('积分刷新')(result),
  },
  {
    id: 'checkin-all',
    label: '全员签到',
    endpoint: endpoints.channels.codearts.account.checkin,
    confirm: '将对全部 CodeArts 账号执行签到，继续？',
    describe: result => resultMessage('签到')(result),
  },
  {
    id: 'keepalive',
    label: '刷新凭证',
    endpoint: endpoints.channels.codearts.keepalive,
    describe: result => okMessage('凭证刷新')(result),
  },
  {
    id: 'models-refresh',
    label: '刷新模型',
    endpoint: endpoints.channels.codearts.modelsRefresh,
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
    label: 'OAuth 登录',
    description: '华为云 OAuth（PKCE），授权后自动回调本机端口',
    endpoint: endpoints.channels.codearts.account.oauthStart,
    mode: 'oauth',
    oauth: {
      pollEndpoint: endpoints.channels.codearts.account.oauthPoll,
      manualCallback: {
        endpoint: endpoints.channels.codearts.account.oauthCallback,
        fieldKey: 'callback_url',
        placeholder: '若自动回调失败，粘贴浏览器地址栏里的完整回调 URL',
        completesDirectly: false,
      },
      urlFields: ['auth_url', 'authorization_url'],
      idFields: ['session_id'],
      doneValues: ['done'],
    },
  },
]

export const codeartsAdapter: ChannelAdapter = {
  id: 'codearts',
  label: 'CodeArts',
  shortLabel: 'CodeArts',
  description: '华为云 CodeArts Snap 账号池',
  async fetch(): Promise<AccountsFetchResult> {
    try {
      const pool = await fetchCodeartsPool()
      const accounts = pool.accounts.map(item => normalizeCodeartsAccount(item))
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
    'concurrency',
    'proxy',
    'updated',
  ],
  editable: {
    note: {
      ...editField(endpoints.channels.codearts.account.note, 'note'),
      maxLength: 200,
    },
    tasks: editField<boolean>(endpoints.channels.codearts.account.tasks, 'enabled'),
    proxy: editField(endpoints.channels.codearts.account.proxy, 'slot_id'),
    weight: editField<number>(endpoints.channels.codearts.account.weight, 'weight'),
    disabledModels: editField<string[]>(endpoints.channels.codearts.account.disabledModels, 'disabled_models'),
  },
}
