import type {
  AutomationSettings,
  ChannelsSettings,
  DiagnosticsSummary,
  IdentityVersionKey,
  LimitEntry,
  LimitKey,
  LogEntry,
  LogStorageSettings,
  PricingPolicy,
  ProtocolSettings,
  RoutingSettings,
  SettingsLogs,
  SettingsOverview,
  SettingsPricing,
  SettingsUpdates,
  UpdateBackupsState,
  UpdateInstallationState,
  UpdatesConfig,
} from './types'
import { asStrictBool as asBool, asNumberOrNull as asNullableNumber, asNumberFromInput as asNumber, asRecord, asRows, asTrimmedText as asText, asTrimmedTextList as asTextList } from '@/lib/coerce'

/** GET /settings：只挑设置页要用的字段，其余保持原样忽略。 */
export function normalizeSettingsOverview(input: unknown): SettingsOverview {
  const source = asRecord(input)
  const keys = asRows(source.api_keys)
  return {
    panelPasswordIsDefault: asBool(source.panel_password_is_default),
    apiKeySet: asBool(source.api_key_set),
    apiKeyMasked: asText(source.api_key_masked),
    authRequired: asBool(source.auth_required),
    authDisabled: asBool(source.auth_disabled),
    keyCount: keys.length,
    enabledKeyCount: keys.filter(entry => asRecord(entry).enabled !== false).length,
    pricingEnabled: source.pricing_enabled === undefined
      ? true
      : asBool(source.pricing_enabled),
    pricingRefreshMinutes: asNumber(source.pricing_refresh_minutes),
    pricingVariantInherit: source.pricing_variant_inherit === undefined
      ? true
      : asBool(source.pricing_variant_inherit),
  }
}

function normalizePolicy(entry: unknown, model: string): PricingPolicy {
  const source = asRecord(entry)
  return {
    model,
    id: asText(source.id),
    label: asText(source.label),
    via: asText(source.via) || 'direct',
    inheritedFrom: asText(source.inherited_from),
  }
}

/** GET /pricing：后端未运行时给占位结构，字段一律兜底。 */
export function normalizePricing(input: unknown): SettingsPricing {
  const source = asRecord(input)
  const gaps = asRecord(source.gap_summary)
  const current = Object.entries(asRecord(source.current))
    .map(([model, entry]) => normalizePolicy(entry, model))
    .sort((left, right) => left.model.localeCompare(right.model))
  const gapItems = asRows(source.gaps)
    .map((entry) => {
      const record = asRecord(entry)
      const model = asText(record.model)
      const candidates = asRows(record.candidates)
        .map(item => asText(item))
        .filter(item => item !== '')
      return {
        model,
        reason: asText(record.reason) || 'or_missing',
        candidates,
      }
    })
    .filter(item => item.model !== '' && item.reason !== 'alias')
  return {
    masterEnabled: asBool(source.master_enabled),
    enabled: asBool(source.enabled),
    running: asBool(source.running),
    intervalMinutes: asNumber(source.interval_minutes),
    policyCount: asNumber(source.policies),
    modelCount: asNumber(source.models),
    variantInherit: asBool(source.variant_inherit),
    lastRunLabel: asText(source.last_run_label),
    nextRunLabel: asText(source.next_run_label),
    lastError: asText(source.last_error),
    message: asText(source.msg),
    gaps: {
      total: asNumber(gaps.total),
      orMissing: asNumber(gaps.or_missing),
      variantUnmatched: asNumber(gaps.variant_unmatched),
      aliases: asNumber(gaps.aliases),
    },
    gapItems,
    current,
  }
}

/** GET /updates：时间字段后端给的是本地可读串，原样展示即可。 */
/** 安装任务的活跃态；非活跃态一律视为已结束（可能成功也可能失败）。 */
export const UPDATE_INSTALL_ACTIVE_STATES = [
  'queued',
  'downloading',
  'verifying',
  'backing_up',
  'stopping',
  'applying',
  'restoring',
  'restarting',
  'checking',
  'rolling_back',
] as const

export function isUpdateInstallationActive(state: string): boolean {
  return (UPDATE_INSTALL_ACTIVE_STATES as readonly string[]).includes(state)
}

function normalizeInstallation(input: unknown): UpdateInstallationState {
  const source = asRecord(input)
  return {
    state: asText(source.state) || 'idle',
    version: asText(source.version),
    message: asText(source.message),
    updatedAt: asText(source.updated_at),
  }
}

export function normalizeUpdates(input: unknown): SettingsUpdates {
  const source = asRecord(input)
  return {
    currentVersion: asText(source.current_version) || '未知',
    latestVersion: asText(source.latest_version),
    updateAvailable: asBool(source.update_available),
    enabled: asBool(source.enabled),
    checking: asBool(source.checking),
    lastAttempt: asText(source.last_attempt),
    lastSuccess: asText(source.last_success),
    lastError: asText(source.last_error),
    releaseUrl: asText(source.release_url),
    latestTag: asText(source.latest_tag),
    publishedAt: asText(source.published_at),
    message: asText(source.msg),
    installEnabled: asBool(source.install_enabled),
    installation: normalizeInstallation(source.installation),
  }
}

/** GET /settings：更新检查开关、代理槽位选项与备份保留份数。 */
export function normalizeUpdatesConfig(input: unknown): UpdatesConfig {
  const source = asRecord(input)
  const slots = asRows(source.update_check_proxy_slots)
    .map((entry) => {
      const record = asRecord(entry)
      const id = asText(record.id)
      return {
        id,
        label: asText(record.label) || id,
        enabled: record.enabled === undefined
          ? true
          : asBool(record.enabled),
      }
    })
    .filter(item => item.id !== '')
  const keepBackupsMax = asNumber(source.keep_backups_max, 3)
  return {
    updateCheckEnabled: asBool(source.update_check_enabled),
    updateCheckProxySlot: asText(source.update_check_proxy_slot),
    proxySlotOptions: slots,
    keepBackups: asNumber(source.keep_backups, 1),
    keepBackupsMax: keepBackupsMax > 0
      ? keepBackupsMax
      : 3,
  }
}

/** GET /updates/backups：本地更新器备份清单。 */
export function normalizeUpdateBackups(input: unknown): UpdateBackupsState {
  const source = asRecord(input)
  const backups = asRows(source.backups)
    .map((entry) => {
      const record = asRecord(entry)
      const version = asText(record.version) || asText(record.dir_version)
      return {
        version,
        dirVersion: asText(record.dir_version),
        createdAt: asText(record.created_at),
        files: asNumber(record.files),
        complete: record.complete === undefined
          ? true
          : asBool(record.complete),
        reason: asText(record.reason),
        sizeMb: asNumber(record.size_mb),
        source: asText(record.source),
      }
    })
    .filter(item => item.version !== '')
  const keepBackupsMax = asNumber(source.keep_backups_max, 3)
  return {
    source: asText(source.source),
    backups,
    currentVersion: asText(source.current_version),
    keepBackups: asNumber(source.keep_backups, 1),
    keepBackupsMax: keepBackupsMax > 0
      ? keepBackupsMax
      : 3,
    rollbackEnabled: asBool(source.rollback_enabled),
    message: asText(source.msg),
  }
}

/** 字节体积的人读文本：按 B/KB/MB/GB 逐级进位，保留一位小数。 */
export function formatBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) {
    return '0 B'
  }
  const units = ['B', 'KB', 'MB', 'GB', 'TB']
  let value = bytes
  let index = 0
  while (value >= 1024 && index < units.length - 1) {
    value /= 1024
    index += 1
  }
  const digits = index === 0 || value >= 100
    ? 0
    : 1
  return `${value.toFixed(digits)} ${units[index]}`
}

function nullableNumber(value: unknown): number | null {
  if (typeof value === 'number' && Number.isFinite(value)) {
    return value > 0
      ? value
      : null
  }
  if (typeof value === 'string' && value.trim() !== '') {
    const parsed = Number(value)
    return Number.isFinite(parsed) && parsed > 0
      ? parsed
      : null
  }
  return null
}

/**
 * GET /settings：日志存储参数。
 * 三档上限后端用 null 表示“不限”，空串/0 也按不限处理，统一归一为 null。
 */
export function normalizeLogStorageSettings(input: unknown): LogStorageSettings {
  const source = asRecord(input)
  return {
    logDbEnabled: asBool(source.log_db_enabled),
    logDbMaxRows: nullableNumber(source.log_db_max_rows),
    logDbMaxDays: nullableNumber(source.log_db_max_days),
    logDbMaxBytes: nullableNumber(source.log_db_max_bytes),
  }
}

/** GET /logs：只取展示需要的字段，未知 level 归一为 info。 */
export function normalizeLogs(input: unknown): SettingsLogs {
  const source = asRecord(input)
  const items: LogEntry[] = asRows(source.logs).map((entry) => {
    const record = asRecord(entry)
    const level = asText(record.level).toLowerCase()
    return {
      id: asNumber(record.id),
      level: level === ''
        ? 'info'
        : level,
      tag: asText(record.tag),
      message: asText(record.msg),
      at: asText(record.ts) || asText(record.time),
    }
  })
  return {
    total: asNumber(source.total),
    maxId: asNumber(source.max_id),
    mode: asText(source.mode) || 'memory',
    stored: asNumber(source.stored),
    dbBytes: asNumber(source.db_bytes),
    items,
  }
}

/** /agents + /console/state 只取摘要，避免把整份配置带进页面状态。 */
export function normalizeDiagnostics(agents: unknown, consoleState: unknown, logs: SettingsLogs): DiagnosticsSummary {
  const agentSource = asRecord(agents)
  const consoleSource = asRecord(consoleState)
  return {
    agentsEnabled: asBool(agentSource.enabled),
    agentsReason: asText(agentSource.reason),
    agentClients: asRows(agentSource.clients).length,
    consoleSupported: asBool(consoleSource.supported),
    consoleMode: asText(consoleSource.mode),
    logsMode: logs.mode,
    logCount: logs.total,
  }
}

// ------------------------------------------------------------------ 路由与护栏
export const LIMIT_KEYS = [
  'reserve_credits',
  'daily_token_limit',
  'daily_credit_limit',
  'model_daily_token_limit',
  'expiring_window_days',
] as const satisfies readonly LimitKey[]

export const LIMIT_DEFAULTS: Record<LimitKey, number> = {
  reserve_credits: 0,
  daily_token_limit: 0,
  daily_credit_limit: 0,
  model_daily_token_limit: 0,
  expiring_window_days: 7,
}

/** 活并发/暂停出口都是稀疏表：只保留正数，0 或脏数据不进页面。 */
function asPositiveCounts(value: unknown): Record<string, number> {
  const out: Record<string, number> = {}
  for (const [key, raw] of Object.entries(asRecord(value))) {
    const count = typeof raw === 'number'
      ? raw
      : Number(raw)
    if (Number.isFinite(count) && count > 0) {
      out[key] = count
    }
  }
  return out
}

export function normalizeRoutingSettings(input: unknown): RoutingSettings {
  const source = asRecord(input)
  const limitsSource = asRecord(source.limits)
  const limits = {} as Record<LimitKey, LimitEntry>
  for (const key of LIMIT_KEYS) {
    const entry = asRecord(limitsSource[key])
    limits[key] = {
      global: asNumber(entry.global, LIMIT_DEFAULTS[key]),
      intl: asNullableNumber(entry.intl),
      cn: asNullableNumber(entry.cn),
    }
  }
  const upstream = asRecord(source.upstream)
  const usage = asRecord(source.usage)
  return {
    limits,
    accountMaxConcurrent: asNumber(source.account_max_concurrent),
    accountMaxConcurrentMax: asNumber(source.account_max_concurrent_max, 10) || 10,
    accountInflight: asPositiveCounts(source.account_inflight),
    restrictionHoldSeconds: asNumber(source.restriction_hold_seconds, 1800),
    restrictionHolds: asPositiveCounts(source.restriction_holds),
    maxPayloadMb: asNullableNumber(source.max_payload_mb),
    maxPayloadBytesEffective: asNumber(source.max_payload_bytes_effective, 16 * 1024 * 1024),
    upstream: {
      headerTimeoutSeconds: asNumber(upstream.header_timeout_seconds, 120),
      idleTimeoutSeconds: asNumber(upstream.idle_timeout_seconds, 300),
      deviceToken: asText(upstream.device_token),
      deviceTokenFile: asText(upstream.device_token_file),
    },
    usage: {
      hourKeepHours: asNumber(usage.hour_keep_hours, 48),
      dayKeepDays: asNumber(usage.day_keep_days, 32),
    },
    switches: {
      globalExpiringFirst: asBool(source.global_expiring_first),
      remainingPriorityEnabled: asBool(source.remaining_priority_enabled),
      egressBackoffEnabled: asBool(source.egress_backoff_enabled),
      realmFallbackEnabled: asBool(source.realm_fallback_enabled),
      affinityStableKeyEnabled: asBool(source.affinity_stable_key_enabled),
      freeModelCreditFallback: asBool(source.free_model_credit_fallback),
      windowProbe: source.window_probe === undefined
        ? true
        : asBool(source.window_probe),
    },
    quotaScanModels: asRows(source.quota_scan_models)
      .map(item => asText(item))
      .filter(item => item !== ''),
    quotaScanIntervalHours: asNumber(source.quota_scan_interval_hours, 6),
    quotaScans: asRows(source.quota_scans).map((row) => {
      const record = asRecord(row)
      return {
        uid: asText(record.uid),
        uid8: asText(record.uid8) || asText(record.uid).slice(0, 8),
        model: asText(record.model),
        watched: asBool(record.watched),
        pending: asBool(record.pending),
        lastScan: asNumber(record.last_scan),
        lastResult: asText(record.last_result),
        lastDetail: asText(record.last_detail),
        dueIn: asNumber(record.due_in),
      }
    }),
  }
}

// ------------------------------------------------------------------ 协议与身份
export const IDENTITY_VERSION_KEYS = [
  'desktop_intl',
  'desktop_cn',
  'desktop_cli',
  'vscode_product',
  'vscode_ide',
  'cli',
  'sdk',
  'node',
] as const satisfies readonly IdentityVersionKey[]

export const AUTO_SWITCH_PRODUCTS = ['workbuddy', 'vscode', 'cli'] as const

export function normalizeProtocolSettings(input: unknown): ProtocolSettings {
  const source = asRecord(input)
  const identity = asRecord(source.identity)
  const versionsSource = asRecord(identity.versions)
  const fallbackVersions = asRecord(source.identity_versions)
  const defaultsSource = asRecord(source.identity_version_defaults)
  const versions = {} as Record<IdentityVersionKey, string>
  const defaults = {} as Record<IdentityVersionKey, string>
  for (const key of IDENTITY_VERSION_KEYS) {
    const stored = Object.keys(versionsSource).length
      ? versionsSource[key]
      : fallbackVersions[key]
    versions[key] = asText(stored)
    defaults[key] = asText(defaultsSource[key])
  }
  const rawProducts = source.auto_switch_products
  const products = Array.isArray(rawProducts)
    ? rawProducts.map(item => asText(item)).filter(item => (AUTO_SWITCH_PRODUCTS as readonly string[]).includes(item))
    : [...AUTO_SWITCH_PRODUCTS]
  const rawPrivate = asText(identity.private_data) || asText(source.identity_private_data)
  const prompt = asRecord(source.prompt)
  const mode = asText(prompt.mode)
  const promptMode = mode === 'custom' || mode === 'append'
    ? mode
    : 'passthrough'
  return {
    switches: {
      enableAnthropicMessages: asBool(source.enable_anthropic_messages),
      reasoningEffortMap: source.reasoning_effort_map === undefined
        ? true
        : asBool(source.reasoning_effort_map),
      filterModelsByKey: asBool(source.filter_models_by_key),
      modelsOnlyAvailable: asBool(source.models_only_available),
      localWebTools: asBool(source.local_web_tools),
    },
    prompt: {
      mode: promptMode,
      file: asText(prompt.file),
      text: typeof prompt.text === 'string'
        ? prompt.text
        : '',
    },
    autoSwitchProduct: asBool(source.auto_switch_product),
    autoSwitchProducts: products,
    privateData: rawPrivate === 'true' || rawPrivate === 'false'
      ? rawPrivate
      : 'auto',
    identityVersions: versions,
    identityVersionDefaults: defaults,
  }
}

// ------------------------------------------------------------------ 扩展渠道

function asHourList(value: unknown, fallback: number[]): number[] {
  const hours = asRows(value)
    .map(item => asNumber(item, -1))
    .filter(item => Number.isInteger(item) && item >= 0 && item <= 23)
  return hours.length > 0
    ? hours
    : [...fallback]
}

export function formatChannelHealth(value: unknown): string {
  if (typeof value === 'string') {
    return value.trim()
  }
  const record = asRecord(value)
  if (Object.keys(record).length === 0) {
    return ''
  }
  const detail = asText(record.error) || asText(record.message) || asText(record.detail)
  const base = detail !== ''
    ? detail
    : typeof record.ok === 'boolean'
      ? (record.ok ? '正常' : '异常')
      : asText(record.status)
  const latency = asNullableNumber(record.latency_ms ?? record.latencyMs)
  if (base !== '' && latency !== null && latency >= 0) {
    return `${base} (${Math.round(latency)}ms)`
  }
  return base
}

export function normalizeChannelsSettings(input: unknown): ChannelsSettings {
  const source = asRecord(input)
  const codearts = asRecord(source.codearts)
  const quwork = asRecord(source.quwork)
  const doubaowork = asRecord(source.doubaowork)
  const trae = asRecord(source.trae)
  const stats = asRecord(trae.stats)
  return {
    codearts: {
      enabled: asBool(codearts.enabled),
      timeoutSeconds: asNumber(codearts.timeout_seconds, 30),
      streamTimeoutSeconds: asNumber(codearts.stream_timeout_seconds, 600),
      modelsTtlSeconds: asNumber(codearts.models_ttl_seconds, 300),
      maxConcurrent: asNumber(codearts.max_concurrent, 1),
      benefitAutoClaim: codearts.benefit_auto_claim === undefined
        ? true
        : asBool(codearts.benefit_auto_claim),
      creditsAutoClaim: asBool(codearts.credits_auto_claim),
      configured: asBool(codearts.configured),
      accounts: asNumber(codearts.accounts),
      healthy: asNumber(codearts.healthy),
    },
    quwork: {
      enabled: asBool(quwork.enabled),
      autoCheckin: asBool(quwork.auto_checkin),
      maxConcurrent: asNumber(quwork.max_concurrent, 2),
      timeoutSeconds: asNumber(quwork.timeout_seconds, 30),
      streamTimeoutSeconds: asNumber(quwork.stream_timeout_seconds, 600),
      modelsTtlSeconds: asNumber(quwork.models_ttl_seconds, 300),
      balanceTtlSeconds: asNumber(quwork.balance_ttl_seconds, 60),
      configured: asBool(quwork.configured),
      baseUrl: asText(quwork.base_url),
      accounts: asNumber(quwork.accounts),
      healthy: asNumber(quwork.healthy),
    },
    doubaowork: {
      enabled: asBool(doubaowork.enabled),
      autoCheckin: asBool(doubaowork.auto_checkin),
      maxConcurrent: asNumber(doubaowork.max_concurrent, 2),
      timeoutSeconds: asNumber(doubaowork.timeout_seconds, 60),
      streamTimeoutSeconds: asNumber(doubaowork.stream_timeout_seconds, 600),
      modelsTtlSeconds: asNumber(doubaowork.models_ttl_seconds, 300),
      balanceTtlSeconds: asNumber(doubaowork.balance_ttl_seconds, 60),
      defaultModel: asText(doubaowork.default_model),
      checkinHour: asNumber(doubaowork.checkin_hour, 9),
      configured: asBool(doubaowork.configured),
      baseUrl: asText(doubaowork.base_url),
      accounts: asNumber(doubaowork.accounts),
      healthy: asNumber(doubaowork.healthy),
    },
    trae: {
      enabled: asBool(trae.enabled),
      autoCheckin: asBool(trae.auto_checkin),
      maxConcurrent: asNumber(trae.max_concurrent, 2),
      timeoutSeconds: asNumber(trae.timeout_seconds, 30),
      streamTimeoutSeconds: asNumber(trae.stream_timeout_seconds, 600),
      modelsTtlSeconds: asNumber(trae.models_ttl_seconds, 300),
      balanceTtlSeconds: asNumber(trae.balance_ttl_seconds, 60),
      configured: asBool(trae.configured),
      coreUrl: asText(trae.core_url),
      stats: {
        total: asNumber(stats.total),
        enabled: asNumber(stats.enabled),
        ready: asNumber(stats.ready),
      },
    },
  }
}

// ------------------------------------------------------------------ 任务与打卡
export const AUTOMATION_DEFAULTS = {
  creditsRefreshHours: 12,
  dailyChatBudget: 600,
  dailyChatWebTimeout: 120,
  dailyChatWebRetryBackoff: 5,
  dailyChatWebConcurrency: 1,
} as const

export function normalizeAutomationSettings(input: unknown): AutomationSettings {
  const source = asRecord(input)
  const schedule = asRecord(source.schedule)
  return {
    creditsRefreshHours: asNumber(source.credits_refresh_hours, AUTOMATION_DEFAULTS.creditsRefreshHours),
    schedule: {
      checkin: asHourList(schedule.checkin, [9, 21]),
      travel: asHourList(schedule.travel, [9, 21]),
      keepalive: asHourList(schedule.keepalive, [22]),
      cat: asHourList(schedule.cat, [1]),
      dailyChat: asTextList(schedule.daily_chat),
      dailyChatEffective: asTextList(schedule.daily_chat_effective),
      dailyChatRandom: asBool(schedule.daily_chat_random),
    },
    dailyActivity: source.daily_activity === undefined
      ? true
      : asBool(source.daily_activity),
    dailyChatWeb: source.daily_chat_web === undefined
      ? true
      : asBool(source.daily_chat_web),
    dailyChatStartupCatchup: source.daily_chat_startup_catchup === undefined
      ? true
      : asBool(source.daily_chat_startup_catchup),
    dailyChatWebFallbackActivity: asBool(source.daily_chat_web_fallback_activity),
    dailyChatWebRandomPrompt: asBool(source.daily_chat_web_random_prompt),
    dailyChatBudget: asNumber(source.daily_chat_budget, AUTOMATION_DEFAULTS.dailyChatBudget),
    dailyChatBudgetDefault: asNumber(source.daily_chat_budget_default, AUTOMATION_DEFAULTS.dailyChatBudget),
    dailyChatBudgetMax: asNumber(source.daily_chat_budget_max, 7200),
    dailyChatWebTimeout: asNumber(source.daily_chat_web_timeout, AUTOMATION_DEFAULTS.dailyChatWebTimeout),
    dailyChatWebTimeoutDefault: asNumber(source.daily_chat_web_timeout_default, AUTOMATION_DEFAULTS.dailyChatWebTimeout),
    dailyChatWebTimeoutMax: asNumber(source.daily_chat_web_timeout_max, 3600),
    dailyChatWebRetryBackoff: asNumber(source.daily_chat_web_retry_backoff, AUTOMATION_DEFAULTS.dailyChatWebRetryBackoff),
    dailyChatWebRetryBackoffDefault: asNumber(source.daily_chat_web_retry_backoff_default, AUTOMATION_DEFAULTS.dailyChatWebRetryBackoff),
    dailyChatWebRetryBackoffMax: asNumber(source.daily_chat_web_retry_backoff_max, 60),
    dailyChatWebConcurrency: asNumber(source.daily_chat_web_concurrency, AUTOMATION_DEFAULTS.dailyChatWebConcurrency),
    dailyChatWebConcurrencyDefault: asNumber(source.daily_chat_web_concurrency_default, AUTOMATION_DEFAULTS.dailyChatWebConcurrency),
    dailyChatWebConcurrencyMax: asNumber(source.daily_chat_web_concurrency_max, 10) || 10,
    dailyChatModels: asTextList(source.daily_chat_models),
    dailyChatModelsMax: asNumber(source.daily_chat_models_max, 8) || 8,
    dailyChatWebPrompts: asTextList(source.daily_chat_web_prompts),
    dailyChatWebPromptsMax: asNumber(source.daily_chat_web_prompts_max, 500) || 500,
    dailyChatWebBuiltinPrompts: asTextList(source.daily_chat_web_builtin_prompts),
  }
}
