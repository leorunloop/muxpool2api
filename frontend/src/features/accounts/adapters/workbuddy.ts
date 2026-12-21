import type { ActionSpec, ImportKind, ToolbarSpec } from '../actions'
import type { AccountsFetchResult, NormalizedAccount, QuotaPackage } from '../types'
import type { ChannelAdapter } from './base'
import type { ChannelId } from '@/types/api'
import { fetchWorkbuddyAccounts } from '@/api/channels/pool'
import { endpoints } from '@/api/endpoints'
import { describeResults, okMessage, testMessage } from '../actions'
import { asBoolean, asNumber, asPackages, asString, buildAccount, parseLocalDateTime } from '../shared/normalize'
import { summarizeAccounts } from '../shared/summarize'
import { editField, emptyResult, unavailableReason } from './base'

type Json = Record<string, unknown>

/**
 * 临期口径沿旧看板 `accountExpiringDays`：遍历额度包，跳过永不过期/企业包/已过期/已用完，
 * 取最小剩余天数；没有可用包时回落到 credits.earliest_expiring.days_left。
 */
function expiringInfo(rawPackages: unknown[], earliest: Json): { days: number | null, at: number | null } {
  let best: { days: number, at: number | null } | null = null
  for (const item of rawPackages) {
    if (typeof item !== 'object' || item === null)
      continue
    const pack = item as Json
    if (asBoolean(pack.no_expiry) || pack.package_code === 'enterprise' || asBoolean(pack.is_expired))
      continue
    const remain = asNumber(pack.remain)
    if (remain !== null && remain <= 0)
      continue
    const at = parseLocalDateTime(pack.expire_time ?? pack.cycle_end_time)
    const days = asNumber(pack.days_left)
    if (days === null && at === null)
      continue
    const candidate = { days: days ?? Math.ceil(((at as number) - Date.now()) / 86_400_000), at }
    if (best === null || candidate.days < best.days)
      best = candidate
  }
  if (best) {
    return {
      days: Math.ceil(best.days),
      at: best.at,
    }
  }
  const fallbackDays = asNumber(earliest.days_left)
  if (fallbackDays === null)
    return { days: null, at: null }
  return {
    days: Math.ceil(fallbackDays),
    at: parseLocalDateTime(earliest.cycle_end_time),
  }
}

function statusOf(raw: Json): NormalizedAccount['status'] {
  if (!asBoolean(raw.enabled, true))
    return 'disabled'
  if (asBoolean(raw.tokenExpired) || asBoolean(raw.needRelogin))
    return 'expired'
  if (asBoolean(raw.reserveBlocked) || asBoolean(raw.creditLimitReached) || asBoolean(raw.dailyLimitBlocked))
    return 'exhausted'
  if ((asNumber(raw.breakerFor) ?? 0) !== 0)
    return 'error'
  if (asBoolean(raw.inCooldown) || (asNumber(raw.cooldownFor) ?? 0) > 0)
    return 'cooling'
  return 'ready'
}

export function normalizeWorkbuddyAccount(value: unknown, channel: ChannelId): NormalizedAccount {
  const raw = (value ?? {}) as Json
  const credits = (raw.credits ?? {}) as Json
  const earliest = (credits.earliest_expiring ?? {}) as Json
  const rawPackages = Array.isArray(credits.packages)
    ? credits.packages
    : []
  const checkin = (credits.checkin ?? {}) as Json
  const tier = (raw.tier ?? {}) as Json
  const expiring = expiringInfo(rawPackages, earliest)
  const packages: QuotaPackage[] = asPackages(rawPackages)

  return buildAccount({
    uid: raw.uid,
    channel,
    nickname: raw.nickname,
    label: raw.nickname ?? raw.domain,
    email: null,
    enabled: raw.enabled,
    status: statusOf(raw),
    quota: {
      remain: credits.remain,
      limit: credits.size,
      used: credits.used,
      unit: 'credits',
    },
    packages,
    expiresAt: raw.expiresAt,
    quotaExpiresAt: expiring.at,
    daysRemaining: expiring.days,
    note: raw.note,
    plan: tier.package,
    checkedInToday: checkin.today_checked_in,
    checkinCredits: checkin.today_credit,
    cooldownSeconds: raw.cooldownFor,
    lastError: raw.lastError,
    extra: {
      realm: raw.realm,
      product: raw.product,
      group: raw.group,
      weight: raw.weight,
      proxySlot: raw.proxySlot,
      disabledModels: Array.isArray(raw.disabledModels)
        ? raw.disabledModels
        : [],
      source: raw.source,
      apiKey: raw.apiKey,
      platform: raw.platform,
      domain: raw.domain,
      tasksEnabled: asBoolean(raw.tasksEnabled, true),
      inCooldown: raw.inCooldown,
      breakerFor: raw.breakerFor,
      degradeFor: raw.degradeFor,
      dailyTokenLimit: raw.dailyTokenLimit,
      dailyTokensToday: raw.dailyTokensToday,
      modelCooldowns: raw.modelCooldowns,
      canCheckin: raw.canCheckin,
      canDailyChat: raw.canDailyChat,
      lastCheckin: raw.lastCheckin,
      lastDailyChat: raw.lastDailyChat,
      checkinStreak: checkin.streak_days,
    },
    raw,
  })
}

function setEnabled(enabled: boolean): ActionSpec {
  return {
    id: enabled ? 'enable' : 'disable',
    label: enabled ? '启用' : '停用',
    endpoint: endpoints.accounts.set,
    body: account => ({ uid: account.uid, enabled }),
    describe: okMessage(enabled ? '启用' : '停用'),
  }
}

const actions: ActionSpec[] = [
  {
    id: 'checkin',
    label: '签到',
    endpoint: endpoints.accounts.checkin,
    body: account => ({ uid: account.uid }),
    describe: result => describeResults(result, '签到'),
  },
  {
    id: 'credits-refresh',
    label: '刷新积分',
    endpoint: endpoints.accounts.credits,
    body: account => ({ uid: account.uid }),
    describe: result => describeResults(result, '积分刷新'),
  },
  {
    id: 'refresh',
    label: '刷新凭证',
    endpoint: endpoints.accounts.refresh,
    body: account => ({ uid: account.uid }),
    describe: result => describeResults(result, '凭证刷新'),
  },
  {
    id: 'test',
    label: '测试',
    endpoint: endpoints.accounts.test,
    timeoutMs: 35_000,
    body: account => ({ uid: account.uid }),
    describe: result => testMessage(result),
  },
  setEnabled(true),
  setEnabled(false),
  {
    id: 'delete',
    label: '删除',
    endpoint: endpoints.accounts.delete,
    body: account => ({ uid: account.uid }),
    danger: true,
    confirm: account => `确认删除账号「${account.label}」？该操作不可恢复。`,
    describe: okMessage('删除'),
  },
]

function toolbarFor(realm: 'cn' | 'intl'): ToolbarSpec[] {
  return [
    {
      id: 'test-all',
      label: '一键测试',
      endpoint: '',
      batchActionId: 'test',
    },
    {
      id: 'credits-all',
      label: '刷新积分',
      endpoint: endpoints.accounts.credits,
      body: () => ({ realm }),
      describe: () => (realm === 'cn'
        ? '已提交国内版积分刷新'
        : '已提交国际版积分刷新'),
    },
    {
      id: 'checkin-all',
      label: '全员签到',
      endpoint: endpoints.accounts.checkin,
      confirm: '将对本渠道全部启用账号执行签到，继续？',
      describe: result => describeResults(result, '签到'),
    },
    {
      id: 'refresh-all',
      label: '刷新凭证',
      endpoint: endpoints.accounts.refresh,
      body: () => ({ all: true, realm }),
      confirm: '将对本渠道全部账号刷新凭证，可能触发上游登录校验，继续？',
      describe: result => describeResults(result, '凭证刷新'),
    },
    {
      id: 'models-refresh',
      label: '刷新模型',
      endpoint: endpoints.models.refresh,
      body: () => ({ realm }),
      describe: (result) => {
        const record = (result ?? {}) as Json
        if (typeof record.msg === 'string' && record.msg.trim())
          return record.msg.trim()
        return okMessage('模型刷新')(result)
      },
    },
    {
      id: 'enable-all',
      label: '全部启用',
      endpoint: endpoints.accounts.setAll,
      body: () => ({ all: true, realm, enabled: true }),
      describe: () => '已启用全部账号',
    },
    {
      id: 'disable-all',
      label: '全部停用',
      endpoint: endpoints.accounts.setAll,
      body: () => ({ all: true, realm, enabled: false }),
      confirm: '将停用本渠道全部账号，确认？',
      danger: true,
      describe: () => '已停用全部账号',
    },
  ]
}

const imports: ImportKind[] = [
  {
    id: 'oauth',
    label: '扫码登录',
    description: '打开授权链接完成登录，前端每 2.5 秒轮询一次结果',
    endpoint: endpoints.accounts.loginStart,
    mode: 'oauth',
    oauth: {
      pollEndpoint: endpoints.accounts.loginPoll,
      cancelEndpoint: endpoints.accounts.loginCancel,
      urlFields: [
        'authUrl',
        'auth_url',
        'authorization_url',
        'url',
      ],
      idFields: ['login_id', 'state', 'session_id'],
      doneValues: ['ok', 'done', 'complete', 'success'],
    },
  },
  {
    id: 'api-key',
    label: 'API Key',
    description: '粘贴 WorkBuddy 静态 Key（ck_/pt_ 前缀），入池即验证',
    endpoint: endpoints.accounts.addApiKey,
    mode: 'secret',
    fields: [
      {
        key: 'key',
        label: 'API Key',
        placeholder: 'ck_ 或 pt_ 开头的密钥',
        required: true,
        type: 'password',
      },
      { key: 'note', label: '备注（可选）', type: 'text' },
    ],
  },
  {
    id: 'json',
    label: '导入 JSON',
    description: '支持导出文档、裸数组或单个账号对象',
    endpoint: endpoints.accounts.import,
    mode: 'json',
  },
  {
    id: 'desktop',
    label: '扫描桌面端',
    description: '读取本机 WorkBuddy 桌面客户端登录态',
    endpoint: endpoints.accounts.importDesktop,
    mode: 'scan',
  },
]

function importsFor(realm: 'cn' | 'intl'): ImportKind[] {
  return imports.map(item => ({
    ...item,
    extraBody: item.mode === 'secret' || item.mode === 'oauth'
      ? { realm }
      : item.mode === 'scan'
        ? { all: true, realm }
        : undefined,
  }))
}

function createWorkbuddyAdapter(realm: 'cn' | 'intl'): ChannelAdapter {
  const id: ChannelId = realm === 'cn'
    ? 'workbuddy-cn'
    : 'workbuddy-intl'
  const label = realm === 'cn'
    ? 'WorkBuddy 国内版'
    : 'WorkBuddy 国际版'

  return {
    id,
    label,
    shortLabel: realm === 'cn'
      ? 'WB 国内'
      : 'WB 国际',
    description: realm === 'cn'
      ? 'realm=cn 的 OAuth / API Key 账号'
      : 'realm=intl 的 OAuth / API Key 账号',
    async fetch(): Promise<AccountsFetchResult> {
      try {
        const pool = await fetchWorkbuddyAccounts('all')
        const accounts = pool.accounts
          .map(item => (item ?? {}) as Json)
          .filter(item => asString(item.realm) === realm)
          .map(item => normalizeWorkbuddyAccount(item, id))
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
    toolbar: toolbarFor(realm),
    imports: importsFor(realm),
    columns: [
      'account',
      'status',
      'quota',
      'expiry',
      'checkin',
      'plan',
      'proxy',
      'source',
      'updated',
    ],
    editable: {
      note: {
        ...editField(endpoints.accounts.set, 'note'),
        maxLength: 200,
      },
      tasks: editField<boolean>(endpoints.accounts.set, 'tasksEnabled'),
      proxy: editField(endpoints.accounts.set, 'proxySlot'),
      weight: editField<number>(endpoints.accounts.set, 'weight'),
      disabledModels: editField<string[]>(endpoints.accounts.set, 'disabledModels'),
      product: {
        endpoint: endpoints.accounts.product,
        options: [
          { value: 'workbuddy', label: 'WorkBuddy 桌面端' },
          { value: 'vscode', label: 'CodeBuddy（VSCode）' },
          { value: 'cli', label: 'CLI' },
        ],
      },
    },
  }
}

export const workbuddyCnAdapter = createWorkbuddyAdapter('cn')
export const workbuddyIntlAdapter = createWorkbuddyAdapter('intl')
