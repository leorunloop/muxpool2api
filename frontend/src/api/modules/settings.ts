import type {
  ChannelId,
  ChannelTestResult,
  SettingsLogs,
  SettingsOverview,
  SettingsPricing,
  SettingsUpdates,
  UpdateBackupsState,
} from '@/features/settings/types'
import { endpoints } from '@/api/endpoints'
import { ApiError } from '@/api/errors'
import { apiGet, apiPost, http } from '@/api/http'
import {
  formatChannelHealth,
  normalizeLogs,
  normalizePricing,
  normalizeSettingsOverview,
  normalizeUpdateBackups,
  normalizeUpdates,
} from '@/features/settings/normalize'

/** GET /settings：整页配置视图（含 api_keys 列表、pricing 开关等）。 */
export async function fetchSettingsOverview(): Promise<SettingsOverview> {
  return normalizeSettingsOverview(await apiGet<unknown>(endpoints.settings.root))
}

/** GET /pricing：当前定价运行状态与生效策略；未运行时后端给占位结构。 */
export async function fetchPricing(): Promise<SettingsPricing> {
  return normalizePricing(await apiGet<unknown>(endpoints.settings.pricing))
}

/** GET /updates：只读本地缓存的上次检查结果，不会触发网络检查。 */
export async function fetchUpdates(): Promise<SettingsUpdates> {
  return normalizeUpdates(await apiGet<unknown>(endpoints.settings.updates))
}

/** POST /updates/check（endpoints.settings.updatesCheck）：面板会话内手动触发一次检查，无请求体。 */
export async function checkUpdates(): Promise<SettingsUpdates> {
  return normalizeUpdates(await apiPost<unknown>(endpoints.settings.updatesCheck))
}

/**
 * POST /settings/save：只提交发生变化的字段。
 * 定价相关字段（pricing_enabled / pricing_refresh_minutes / pricing_variant_inherit）
 * 与其它设置共用同一个入口，后端按出现的 key 逐项校验。
 */
export async function savePricingSettings(patch: {
  pricingEnabled?: boolean
  pricingRefreshMinutes?: number
  pricingVariantInherit?: boolean
}): Promise<SettingsOverview> {
  const body: Record<string, unknown> = {}
  if (patch.pricingEnabled !== undefined) {
    body.pricing_enabled = patch.pricingEnabled
  }
  if (patch.pricingRefreshMinutes !== undefined) {
    body.pricing_refresh_minutes = patch.pricingRefreshMinutes
  }
  if (patch.pricingVariantInherit !== undefined) {
    body.pricing_variant_inherit = patch.pricingVariantInherit
  }
  return normalizeSettingsOverview(await apiPost<unknown>(endpoints.settings.save, body))
}

export interface PricingActionReply {
  ok: boolean
  msg: string
  known?: boolean
}

/** POST /pricing/refresh：手动触发一次后台 OpenRouter 定价抓取。 */
export async function refreshPricing(): Promise<PricingActionReply> {
  const raw = recordOf(await apiPost<unknown>(endpoints.settings.pricingRefresh, {}))
  return {
    ok: raw.ok !== false,
    msg: textOf(raw.msg) || textOf(raw.message) || (raw.ok === false
      ? '触发取价失败'
      : '已开始抓取，稍候刷新查看结果'),
  }
}

/** POST /pricing/mapping：手动设置或清除一条「模型 → OpenRouter ID」映射（orId 留空表示清除）。 */
export async function savePricingMapping(model: string, orId: string): Promise<PricingActionReply> {
  const raw = recordOf(await apiPost<unknown>(endpoints.settings.pricingMapping, {
    model: model.trim(),
    or_id: orId.trim(),
  }))
  return {
    ok: raw.ok !== false,
    known: raw.known === true,
    msg: textOf(raw.msg) || textOf(raw.message) || (raw.ok === false
      ? '保存映射失败'
      : '映射已更新'),
  }
}

/** GET /logs：面板日志（数据库模式给完整历史，内存模式只留最新 2000 条）。 */
export async function fetchLogs(params: { limit?: number, level?: string, search?: string } = {}): Promise<SettingsLogs> {
  return normalizeLogs(await apiGet<unknown>(endpoints.settings.logs, { params }))
}

/** GET /agents：本机 Agent 配置概览；远程看板会返回 enabled:false 与原因。 */
export async function fetchAgents(): Promise<unknown> {
  return apiGet<unknown>(endpoints.settings.agents)
}

/** GET /console/state：控制台窗口是否可用的只读状态。 */
export async function fetchConsoleState(): Promise<unknown> {
  return apiGet<unknown>(endpoints.settings.console)
}

/** GET /settings 的原始响应：各设置页签共用同一个 detail key，各取所需再归一化。 */
export async function fetchSettingsDetail(): Promise<unknown> {
  return apiGet<unknown>(endpoints.settings.root)
}

/** POST /settings/save：路由/协议共用的部分更新入口，后端按出现的 key 逐项校验。 */
export async function saveSettingsPatch(patch: Record<string, unknown>): Promise<unknown> {
  return apiPost<unknown>(endpoints.settings.save, patch)
}

/** POST /quota-scan/run：立即巡检一次已勾选模型的额度线。 */
export async function runQuotaScan(): Promise<unknown> {
  return apiPost<unknown>(endpoints.settings.quotaScanRun)
}

/** POST /settings/restriction/reset：立即解除当前所有风控连坐暂停状态。 */
export async function resetRestrictionHold(): Promise<{ ok: boolean, message: string }> {
  const raw = recordOf(await apiPost<unknown>(endpoints.settings.restrictionReset, {}))
  return {
    ok: raw.ok !== false,
    message: textOf(raw.message) || textOf(raw.msg) || '风控连坐暂停已立即解除',
  }
}

/** POST /shutdown：请求后端优雅退出网关服务。 */
export async function shutdownGateway(): Promise<{ ok: boolean, shuttingDown: boolean }> {
  const raw = recordOf(await apiPost<unknown>(endpoints.settings.shutdown, {}))
  return {
    ok: raw.ok !== false,
    shuttingDown: raw.shutting_down === true,
  }
}

function recordOf(value: unknown): Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
    ? value as Record<string, unknown>
    : {}
}

function textOf(value: unknown): string {
  return typeof value === 'string'
    ? value.trim()
    : ''
}

function numberOf(value: unknown): number {
  if (typeof value === 'number' && Number.isFinite(value)) {
    return value
  }
  if (typeof value === 'string' && value.trim() !== '') {
    const parsed = Number(value)
    return Number.isFinite(parsed)
      ? parsed
      : 0
  }
  return 0
}

/**
 * POST /{channel}/test：无请求体。
 * 通道未启用为 503、健康检查失败为 502，都归一化为 ok:false 的结果；
 * Trae 在 ready=0 时仍返回 HTTP 200 但 ok:false，因此成功判定必须看 ok 字段而不是状态码。
 */
export async function testChannel(channel: ChannelId): Promise<ChannelTestResult> {
  try {
    const source = recordOf(await apiPost<unknown>(endpoints.channels[channel].test))
    return {
      ok: source.ok === true,
      status: 200,
      health: formatChannelHealth(source.health),
      models: numberOf(source.models),
      stats: source.stats ?? null,
      ready: numberOf(source.ready),
      total: numberOf(source.total),
      enabledCount: numberOf(source.enabled),
      message: textOf(source.message),
      coreUrl: textOf(source.core_url),
    }
  }
  catch (error) {
    if (error instanceof ApiError) {
      const raw = recordOf(error.raw)
      const health = formatChannelHealth(raw.health)
      return {
        ok: false,
        status: error.status,
        health,
        models: numberOf(raw.models),
        stats: raw.stats ?? null,
        ready: numberOf(raw.ready),
        total: numberOf(raw.total),
        enabledCount: numberOf(raw.enabled),
        message: textOf(raw.message) || health || error.message,
        coreUrl: textOf(raw.core_url),
      }
    }
    throw error
  }
}

// ------------------------------------------------------------------ 更新与备份
export interface UpdateActionOutcome {
  ok: boolean
  state: string
  version: string
  message: string
}

/** GET /updates/backups：导入器/更新器备份清单与回退开关。 */
export async function fetchUpdateBackups(): Promise<UpdateBackupsState> {
  return normalizeUpdateBackups(await apiGet<unknown>(endpoints.settings.updatesBackups))
}

/** 后端用 {ok:false,msg} + 409/503 表达“不可执行”，这里统一收敛成结果对象。 */
function messageFromError(error: unknown, fallback: string): string {
  if (error instanceof ApiError) {
    const raw = recordOf(error.raw)
    return textOf(raw.msg) || textOf(raw.message) || error.message || fallback
  }
  return error instanceof Error
    ? error.message
    : fallback
}

async function runUpdateAction(
  request: () => Promise<unknown>,
  fallback: string,
): Promise<UpdateActionOutcome> {
  try {
    const source = recordOf(await request())
    return {
      ok: source.ok !== false,
      state: textOf(source.state),
      version: textOf(source.version),
      message: textOf(source.message) || textOf(source.msg),
    }
  }
  catch (error) {
    return {
      ok: false,
      state: '',
      version: '',
      message: messageFromError(error, fallback),
    }
  }
}

/** POST /updates/install：交给后端更新执行器，202 表示任务已排队。 */
export async function requestUpdateInstall(): Promise<UpdateActionOutcome> {
  return runUpdateAction(
    async () => apiPost<unknown>(endpoints.settings.updatesInstall),
    '安装更新失败',
  )
}

/** POST /updates/rollback：回退到指定备份版本。 */
export async function requestUpdateRollback(version: string): Promise<UpdateActionOutcome> {
  return runUpdateAction(
    async () => apiPost<unknown>(endpoints.settings.updatesRollback, { version }),
    '回退失败',
  )
}

// ------------------------------------------------------------------ 日志存储与运维
/** POST /logs/clear：清空日志（数据库模式会删表内容，内存模式清空环形缓冲）。 */
export async function clearLogs(): Promise<void> {
  await apiPost<unknown>(endpoints.settings.logsClear)
}

function filenameFromDisposition(value: string): string {
  const encoded = /filename\*=UTF-8''([^;]+)/i.exec(value)?.[1]
  if (typeof encoded === 'string' && encoded.trim() !== '') {
    try {
      return decodeURIComponent(encoded.trim())
    }
    catch {
      // 编码异常时退回普通 filename
    }
  }
  const plain = /filename="?([^";]+)"?/i.exec(value)
  return plain?.[1]?.trim() ?? ''
}

/**
 * GET /logs/export：后端返回脱敏纯文本附件。
 * 必须走 axios 通道，裸 <a href> 在面板启用密码时会 401。
 */
export async function exportLogsText(): Promise<{ text: string, filename: string }> {
  const response = await http.get<Blob>(endpoints.settings.logsExport, { responseType: 'blob' })
  const disposition = String(response.headers['content-disposition'] ?? '')
  const text = await response.data.text()
  return {
    text,
    filename: filenameFromDisposition(disposition) || 'muxpool2api-logs.log',
  }
}
