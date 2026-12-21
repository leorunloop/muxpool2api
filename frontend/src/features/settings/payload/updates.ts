import type { LogStorageSettings, UpdatesConfig } from '../types'
import { isIntText } from './shared'

// ------------------------------------------------------------------ 更新与备份
export interface UpdatesConfigFormState {
  updateCheckEnabled: boolean
  updateCheckProxySlot: string
  keepBackups: string
}

export const KEEP_BACKUPS_FALLBACK_MAX = 3

export function updatesConfigFormFrom(config: UpdatesConfig): UpdatesConfigFormState {
  return {
    updateCheckEnabled: config.updateCheckEnabled,
    updateCheckProxySlot: config.updateCheckProxySlot,
    keepBackups: String(config.keepBackups),
  }
}

export function updatesConfigSignature(form: UpdatesConfigFormState): string {
  return JSON.stringify([
    form.updateCheckEnabled,
    form.updateCheckProxySlot.trim(),
    form.keepBackups.trim(),
  ])
}

/** 校验更新策略：保留份数必须是 0..max 的整数（不允许小数/负数）。 */
export function validateUpdatesConfig(
  form: UpdatesConfigFormState,
  maxKeepBackups: number,
): Record<string, string> {
  const errors: Record<string, string> = {}
  const limit = maxKeepBackups > 0
    ? maxKeepBackups
    : KEEP_BACKUPS_FALLBACK_MAX
  const text = form.keepBackups.trim()
  if (text === '') {
    errors.keep_backups = '请填写保留备份份数'
  }
  else if (!isIntText(text)) {
    errors.keep_backups = '保留份数必须是整数'
  }
  else {
    const value = Number(text)
    if (value < 0 || value > limit) {
      errors.keep_backups = `保留份数需在 0–${limit} 之间`
    }
  }
  return errors
}

/**
 * 只提交变化字段：槽位按 trim 比较，空串表示直连；
 * keep_backups 以字符串存储，比较前 trim，提交时转数字。
 */
export function buildUpdatesConfigPatch(
  initial: UpdatesConfigFormState,
  current: UpdatesConfigFormState,
): Record<string, unknown> {
  const patch: Record<string, unknown> = {}
  if (initial.updateCheckEnabled !== current.updateCheckEnabled) {
    patch.update_check_enabled = current.updateCheckEnabled
  }
  if (initial.updateCheckProxySlot.trim() !== current.updateCheckProxySlot.trim()) {
    patch.update_check_proxy_slot = current.updateCheckProxySlot.trim()
  }
  if (initial.keepBackups.trim() !== current.keepBackups.trim()) {
    patch.keep_backups = Number(current.keepBackups.trim())
  }
  return patch
}

// ------------------------------------------------------------------ 日志存储
export interface LogStorageFormState {
  logDbEnabled: boolean
  logDbMaxRows: string
  logDbMaxDays: string
  /** 界面按 MB 输入，提交时换算成字节；空/0 表示不限。 */
  logDbMaxBytesMb: string
}

export const LOG_DB_MAX_ROWS_LIMIT = 100_000_000
export const LOG_DB_MAX_DAYS_LIMIT = 36_500
export const LOG_DB_MAX_MB_LIMIT = 102_400
export const BYTES_PER_MB = 1024 * 1024

/** 字节数转 MB 文本：整 MB 不带小数，否则保留两位并去掉尾零。 */
export function bytesToMbText(bytes: number | null): string {
  if (bytes === null || !Number.isFinite(bytes) || bytes <= 0) {
    return ''
  }
  const mb = bytes / BYTES_PER_MB
  return Number.isInteger(mb)
    ? String(mb)
    : mb.toFixed(2).replace(/\.?0+$/, '')
}

export function logStorageFormFrom(settings: LogStorageSettings): LogStorageFormState {
  return {
    logDbEnabled: settings.logDbEnabled,
    logDbMaxRows: settings.logDbMaxRows === null
      ? ''
      : String(settings.logDbMaxRows),
    logDbMaxDays: settings.logDbMaxDays === null
      ? ''
      : String(settings.logDbMaxDays),
    logDbMaxBytesMb: bytesToMbText(settings.logDbMaxBytes),
  }
}

export function logStorageSignature(form: LogStorageFormState): string {
  return JSON.stringify([
    form.logDbEnabled,
    form.logDbMaxRows.trim(),
    form.logDbMaxDays.trim(),
    form.logDbMaxBytesMb.trim(),
  ])
}

function parseLimitText(
  text: string,
  label: string,
  limit: number,
  errors: Record<string, string>,
  key: string,
): number | null {
  const trimmed = text.trim()
  if (trimmed === '' || trimmed === '0') {
    return null
  }
  if (!isIntText(trimmed)) {
    errors[key] = `${label}必须是正整数，留空或 0 表示不限`
    return null
  }
  const value = Number(trimmed)
  if (value < 0 || value > limit) {
    errors[key] = `${label}需在 1–${limit} 之间，留空或 0 表示不限`
    return null
  }
  return value
}

const DECIMAL_PATTERN = /^\d+(?:\.\d+)?$/

function parseMbLimitText(
  text: string,
  errors: Record<string, string>,
): number | null {
  const trimmed = text.trim()
  if (trimmed === '' || trimmed === '0') {
    return null
  }
  if (!DECIMAL_PATTERN.test(trimmed)) {
    errors.log_db_max_bytes = '最大库体积必须是非负数值，留空或 0 表示不限'
    return null
  }
  const value = Number(trimmed)
  if (!Number.isFinite(value) || value <= 0 || value > LOG_DB_MAX_MB_LIMIT) {
    errors.log_db_max_bytes = `最大库体积需在 0–${LOG_DB_MAX_MB_LIMIT} MB 之间，留空或 0 表示不限`
    return null
  }
  const bytes = Math.round(value * BYTES_PER_MB)
  if (bytes < 1 || bytes > LOG_DB_MAX_MB_LIMIT * BYTES_PER_MB) {
    errors.log_db_max_bytes = `最大库体积需在 0–${LOG_DB_MAX_MB_LIMIT} MB 之间，留空或 0 表示不限`
    return null
  }
  return bytes
}

export function validateLogStorageSettings(form: LogStorageFormState): Record<string, string> {
  const errors: Record<string, string> = {}
  parseLimitText(form.logDbMaxRows, '最大条数', LOG_DB_MAX_ROWS_LIMIT, errors, 'log_db_max_rows')
  parseLimitText(form.logDbMaxDays, '最大保留天数', LOG_DB_MAX_DAYS_LIMIT, errors, 'log_db_max_days')
  parseMbLimitText(form.logDbMaxBytesMb, errors)
  return errors
}

/**
 * 只提交变化字段。体积上限按 MB 文本比较：用户没动过 MB 输入框时
 * 绝不回写 log_db_max_bytes，避免把后端的非整 MB 值悄悄改成整数。
 */
export function buildLogStoragePatch(
  initial: LogStorageFormState,
  current: LogStorageFormState,
): Record<string, unknown> {
  const patch: Record<string, unknown> = {}
  if (initial.logDbEnabled !== current.logDbEnabled) {
    patch.log_db_enabled = current.logDbEnabled
  }
  if (initial.logDbMaxRows.trim() !== current.logDbMaxRows.trim()) {
    const raw = current.logDbMaxRows.trim()
    patch.log_db_max_rows = raw === '' || raw === '0'
      ? null
      : Number(raw)
  }
  if (initial.logDbMaxDays.trim() !== current.logDbMaxDays.trim()) {
    const raw = current.logDbMaxDays.trim()
    patch.log_db_max_days = raw === '' || raw === '0'
      ? null
      : Number(raw)
  }
  if (initial.logDbMaxBytesMb.trim() !== current.logDbMaxBytesMb.trim()) {
    const raw = current.logDbMaxBytesMb.trim()
    patch.log_db_max_bytes = raw === '' || raw === '0'
      ? null
      : Math.round(Number(raw) * BYTES_PER_MB)
  }
  return patch
}
