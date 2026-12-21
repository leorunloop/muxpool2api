/** /settings 里与设置页相关的字段（其余大量配置不在本页承载）。 */
export interface SettingsOverview {
  panelPasswordIsDefault: boolean
  apiKeySet: boolean
  apiKeyMasked: string
  authRequired: boolean
  authDisabled: boolean
  keyCount: number
  enabledKeyCount: number
  pricingEnabled: boolean
  pricingRefreshMinutes: number
  pricingVariantInherit: boolean
}

export interface PricingPolicy {
  model: string
  id: string
  label: string
  via: string
  inheritedFrom: string
}

export interface PricingGapItem {
  model: string
  reason: string
  candidates: string[]
}

export interface SettingsPricing {
  masterEnabled: boolean
  enabled: boolean
  running: boolean
  intervalMinutes: number
  policyCount: number
  modelCount: number
  variantInherit: boolean
  lastRunLabel: string
  nextRunLabel: string
  lastError: string
  message: string
  gaps: {
    total: number
    orMissing: number
    variantUnmatched: number
    aliases: number
  }
  gapItems: PricingGapItem[]
  current: PricingPolicy[]
}

export interface UpdateInstallationState {
  state: string
  version: string
  message: string
  updatedAt: string
}

export interface SettingsUpdates {
  currentVersion: string
  latestVersion: string
  updateAvailable: boolean
  enabled: boolean
  checking: boolean
  lastAttempt: string
  lastSuccess: string
  lastError: string
  releaseUrl: string
  latestTag: string
  publishedAt: string
  message: string
  installEnabled: boolean
  installation: UpdateInstallationState
}

export interface UpdateProxySlotOption {
  id: string
  label: string
  enabled: boolean
}

export interface UpdatesConfig {
  updateCheckEnabled: boolean
  updateCheckProxySlot: string
  proxySlotOptions: UpdateProxySlotOption[]
  keepBackups: number
  keepBackupsMax: number
}

export interface UpdateBackupEntry {
  version: string
  dirVersion: string
  createdAt: string
  files: number
  complete: boolean
  reason: string
  sizeMb: number
  source: string
}

export interface UpdateBackupsState {
  source: string
  backups: UpdateBackupEntry[]
  currentVersion: string
  keepBackups: number
  keepBackupsMax: number
  rollbackEnabled: boolean
  message: string
}

export interface UpdateActionResult {
  ok: boolean
  state: string
  version: string
  message: string
}

export interface LogStorageSettings {
  logDbEnabled: boolean
  logDbMaxRows: number | null
  logDbMaxDays: number | null
  logDbMaxBytes: number | null
}

export interface LogEntry {
  id: number
  level: string
  tag: string
  message: string
  at: string
}

export interface SettingsLogs {
  total: number
  maxId: number
  mode: string
  stored: number
  dbBytes: number
  items: LogEntry[]
}

export interface DiagnosticsSummary {
  agentsEnabled: boolean
  agentsReason: string
  agentClients: number
  consoleSupported: boolean
  consoleMode: string
  logsMode: string
  logCount: number
}

// ------------------------------------------------------------------ 路由与护栏
export type LimitKey = 'reserve_credits' | 'daily_token_limit' | 'daily_credit_limit' | 'model_daily_token_limit' | 'expiring_window_days'

export interface LimitEntry {
  global: number
  intl: number | null
  cn: number | null
}

export interface RoutingSwitches {
  globalExpiringFirst: boolean
  remainingPriorityEnabled: boolean
  egressBackoffEnabled: boolean
  realmFallbackEnabled: boolean
  affinityStableKeyEnabled: boolean
  freeModelCreditFallback: boolean
  windowProbe: boolean
}

export interface RoutingUpstream {
  headerTimeoutSeconds: number
  idleTimeoutSeconds: number
  deviceToken: string
  deviceTokenFile: string
}

export interface RoutingUsageRetention {
  hourKeepHours: number
  dayKeepDays: number
}

export interface QuotaScanRow {
  uid: string
  uid8: string
  model: string
  watched: boolean
  pending: boolean
  lastScan: number
  lastResult: string
  lastDetail: string
  dueIn: number
}

export interface RoutingSettings {
  limits: Record<LimitKey, LimitEntry>
  accountMaxConcurrent: number
  accountMaxConcurrentMax: number
  accountInflight: Record<string, number>
  restrictionHoldSeconds: number
  restrictionHolds: Record<string, number>
  maxPayloadMb: number | null
  maxPayloadBytesEffective: number
  upstream: RoutingUpstream
  usage: RoutingUsageRetention
  switches: RoutingSwitches
  quotaScanModels: string[]
  quotaScanIntervalHours: number
  quotaScans: QuotaScanRow[]
}

// ------------------------------------------------------------------ 协议与身份
export type PromptMode = 'passthrough' | 'custom' | 'append'
export type PrivateDataMode = 'auto' | 'true' | 'false'
export type IdentityVersionKey = 'desktop_intl' | 'desktop_cn' | 'desktop_cli' | 'vscode_product' | 'vscode_ide' | 'cli' | 'sdk' | 'node'

export interface ProtocolSwitches {
  enableAnthropicMessages: boolean
  reasoningEffortMap: boolean
  filterModelsByKey: boolean
  modelsOnlyAvailable: boolean
  localWebTools: boolean
}

export interface ProtocolPrompt {
  mode: PromptMode
  file: string
  text: string
}

export interface ProtocolSettings {
  switches: ProtocolSwitches
  prompt: ProtocolPrompt
  autoSwitchProduct: boolean
  autoSwitchProducts: string[]
  privateData: PrivateDataMode
  identityVersions: Record<IdentityVersionKey, string>
  identityVersionDefaults: Record<IdentityVersionKey, string>
}

// ------------------------------------------------------------------ 扩展渠道
export type ChannelId = 'codearts' | 'quwork' | 'doubaowork' | 'trae'

export interface ChannelStatusBase {
  configured: boolean
}

export interface CodeArtsSettings extends ChannelStatusBase {
  enabled: boolean
  timeoutSeconds: number
  streamTimeoutSeconds: number
  modelsTtlSeconds: number
  maxConcurrent: number
  benefitAutoClaim: boolean
  creditsAutoClaim: boolean
  accounts: number
  healthy: number
}

export interface QuWorkSettings extends ChannelStatusBase {
  enabled: boolean
  autoCheckin: boolean
  maxConcurrent: number
  timeoutSeconds: number
  streamTimeoutSeconds: number
  modelsTtlSeconds: number
  balanceTtlSeconds: number
  baseUrl: string
  accounts: number
  healthy: number
}

export interface DoubaoworkSettings extends ChannelStatusBase {
  enabled: boolean
  autoCheckin: boolean
  maxConcurrent: number
  timeoutSeconds: number
  streamTimeoutSeconds: number
  modelsTtlSeconds: number
  balanceTtlSeconds: number
  defaultModel: string
  checkinHour: number
  baseUrl: string
  accounts: number
  healthy: number
}

export interface TraeStats {
  total: number
  enabled: number
  ready: number
}

export interface TraeSettings extends ChannelStatusBase {
  enabled: boolean
  autoCheckin: boolean
  maxConcurrent: number
  timeoutSeconds: number
  streamTimeoutSeconds: number
  modelsTtlSeconds: number
  balanceTtlSeconds: number
  coreUrl: string
  stats: TraeStats
}

export interface ChannelsSettings {
  codearts: CodeArtsSettings
  quwork: QuWorkSettings
  doubaowork: DoubaoworkSettings
  trae: TraeSettings
}

/** POST /{channel}/test 的归一化结果：ok 以响应体为准（Trae 可能出现 HTTP 200 + ok:false）。 */
export interface ChannelTestResult {
  ok: boolean
  status: number
  health: string
  models: number
  stats: unknown
  ready: number
  total: number
  enabledCount: number
  message: string
  coreUrl: string
}

// ------------------------------------------------------------------ 任务与打卡
export interface ScheduleSettings {
  checkin: number[]
  travel: number[]
  keepalive: number[]
  cat: number[]
  dailyChat: string[]
  dailyChatEffective: string[]
  dailyChatRandom: boolean
}

export interface AutomationSettings {
  creditsRefreshHours: number
  schedule: ScheduleSettings
  dailyActivity: boolean
  dailyChatWeb: boolean
  dailyChatStartupCatchup: boolean
  dailyChatWebFallbackActivity: boolean
  dailyChatWebRandomPrompt: boolean
  dailyChatBudget: number
  dailyChatBudgetDefault: number
  dailyChatBudgetMax: number
  dailyChatWebTimeout: number
  dailyChatWebTimeoutDefault: number
  dailyChatWebTimeoutMax: number
  dailyChatWebRetryBackoff: number
  dailyChatWebRetryBackoffDefault: number
  dailyChatWebRetryBackoffMax: number
  dailyChatWebConcurrency: number
  dailyChatWebConcurrencyDefault: number
  dailyChatWebConcurrencyMax: number
  dailyChatModels: string[]
  dailyChatModelsMax: number
  dailyChatWebPrompts: string[]
  dailyChatWebPromptsMax: number
  /** 只读：内置词库预览，提交时绝不回传。 */
  dailyChatWebBuiltinPrompts: string[]
}
