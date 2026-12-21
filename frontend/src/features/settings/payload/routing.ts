import type { LimitKey, RoutingSettings } from '../types'
import type { LimitFormEntry, RoutingFormState } from './shared'
import { LIMIT_KEYS } from '../normalize'
import { isIntText, MAX_QUOTA_SCAN_MODELS, parseQuotaScanModels } from './shared'

// ------------------------------------------------------------------ 路由表单
export function routingFormFrom(settings: RoutingSettings): RoutingFormState {
  const limits = {} as Record<LimitKey, LimitFormEntry>
  for (const key of LIMIT_KEYS) {
    const entry = settings.limits[key]
    limits[key] = {
      global: String(entry.global),
      intl: entry.intl === null
        ? ''
        : String(entry.intl),
      cn: entry.cn === null
        ? ''
        : String(entry.cn),
    }
  }
  return {
    limits,
    accountMaxConcurrent: String(settings.accountMaxConcurrent),
    accountMaxConcurrentMax: settings.accountMaxConcurrentMax,
    restrictionHoldSeconds: String(settings.restrictionHoldSeconds),
    maxPayloadMb: settings.maxPayloadMb === null
      ? ''
      : String(settings.maxPayloadMb),
    upstream: {
      headerTimeoutSeconds: String(settings.upstream.headerTimeoutSeconds),
      idleTimeoutSeconds: String(settings.upstream.idleTimeoutSeconds),
      deviceToken: settings.upstream.deviceToken,
      deviceTokenFile: settings.upstream.deviceTokenFile,
    },
    usage: {
      hourKeepHours: String(settings.usage.hourKeepHours),
      dayKeepDays: String(settings.usage.dayKeepDays),
    },
    switches: { ...settings.switches },
    quotaScanModelsText: settings.quotaScanModels.join('\n'),
  }
}

export function routingSignature(form: RoutingFormState): string {
  return JSON.stringify(form)
}

/** 返回 字段 id → 错误文案；空对象表示可以提交。 */
export function routingErrors(form: RoutingFormState): Record<string, string> {
  const errors: Record<string, string> = {}
  for (const key of LIMIT_KEYS) {
    const entry = form.limits[key]
    if (!isIntText(entry.global) || Number(entry.global) < 0) {
      errors[`limits.${key}.global`] = '全局值必须是不小于 0 的整数'
    }
    if (entry.intl !== '' && (!isIntText(entry.intl) || Number(entry.intl) < 0)) {
      errors[`limits.${key}.intl`] = '国际版必须是不小于 0 的整数，留空表示继承全局'
    }
    if (entry.cn !== '' && (!isIntText(entry.cn) || Number(entry.cn) < 0)) {
      errors[`limits.${key}.cn`] = '国内版必须是不小于 0 的整数，留空表示继承全局'
    }
  }
  const concurrent = Number(form.accountMaxConcurrent)
  if (!isIntText(form.accountMaxConcurrent) || concurrent < 0 || concurrent > form.accountMaxConcurrentMax) {
    errors.account_max_concurrent = `并发必须是 0–${form.accountMaxConcurrentMax} 的整数`
  }
  const hold = Number(form.restrictionHoldSeconds)
  if (form.restrictionHoldSeconds.trim() === '' || !Number.isFinite(hold) || hold < 0 || hold > 604800) {
    errors.restriction_hold_seconds = '暂停时长必须是 0–604800 的数值'
  }
  if (form.maxPayloadMb.trim() !== '') {
    const payload = Number(form.maxPayloadMb)
    if (!isIntText(form.maxPayloadMb) || payload < 1 || payload > 256) {
      errors.max_payload_mb = '请求体上限必须是 1–256 的整数'
    }
  }
  const header = Number(form.upstream.headerTimeoutSeconds)
  if (!isIntText(form.upstream.headerTimeoutSeconds) || header < 1) {
    errors['upstream.header_timeout_seconds'] = '响应头超时必须是 ≥ 1 的整数'
  }
  const idle = Number(form.upstream.idleTimeoutSeconds)
  if (!isIntText(form.upstream.idleTimeoutSeconds) || idle < 1) {
    errors['upstream.idle_timeout_seconds'] = '空闲超时必须是 ≥ 1 的整数'
  }
  const hour = Number(form.usage.hourKeepHours)
  if (!isIntText(form.usage.hourKeepHours) || hour < 1 || hour > 336) {
    errors['usage.hour_keep_hours'] = '小时统计保留必须是 1–336 的整数'
  }
  const day = Number(form.usage.dayKeepDays)
  if (!isIntText(form.usage.dayKeepDays) || day < 1 || day > 366) {
    errors['usage.day_keep_days'] = '天级统计保留必须是 1–366 的整数'
  }
  if (parseQuotaScanModels(form.quotaScanModelsText).length >= MAX_QUOTA_SCAN_MODELS
    && form.quotaScanModelsText.split(/[\n,]/).map(item => item.trim()).filter(Boolean).length > MAX_QUOTA_SCAN_MODELS) {
    errors.quota_scan_models = `最多只能巡检 ${MAX_QUOTA_SCAN_MODELS} 个模型`
  }
  return errors
}

function limitNumber(value: string): number {
  return Number(value)
}

/**
 * 组装 POST /settings/save 的路由补丁。
 *
 * `max_payload_mb` 只在「用户真的改了、且是 1..256 的整数」时出现：
 * 后端拒绝 null，留空时多发一个空键会直接 400。
 */
export function buildRoutingPatch(form: RoutingFormState, baseline: RoutingFormState): Record<string, unknown> {
  const limits: Record<string, { global: number, intl: number | null, cn: number | null }> = {}
  for (const key of LIMIT_KEYS) {
    const entry = form.limits[key]
    limits[key] = {
      global: limitNumber(entry.global),
      intl: entry.intl.trim() === ''
        ? null
        : limitNumber(entry.intl),
      cn: entry.cn.trim() === ''
        ? null
        : limitNumber(entry.cn),
    }
  }
  const patch: Record<string, unknown> = {
    limits,
    account_max_concurrent: limitNumber(form.accountMaxConcurrent),
    restriction_hold_seconds: Number(form.restrictionHoldSeconds),
    upstream: {
      header_timeout_seconds: limitNumber(form.upstream.headerTimeoutSeconds),
      idle_timeout_seconds: limitNumber(form.upstream.idleTimeoutSeconds),
      device_token: form.upstream.deviceToken.trim(),
      device_token_file: form.upstream.deviceTokenFile.trim(),
    },
    usage: {
      hour_keep_hours: limitNumber(form.usage.hourKeepHours),
      day_keep_days: limitNumber(form.usage.dayKeepDays),
    },
    global_expiring_first: form.switches.globalExpiringFirst,
    remaining_priority_enabled: form.switches.remainingPriorityEnabled,
    egress_backoff_enabled: form.switches.egressBackoffEnabled,
    realm_fallback_enabled: form.switches.realmFallbackEnabled,
    affinity_stable_key_enabled: form.switches.affinityStableKeyEnabled,
    free_model_credit_fallback: form.switches.freeModelCreditFallback,
    window_probe: form.switches.windowProbe,
    quota_scan_models: parseQuotaScanModels(form.quotaScanModelsText),
  }
  const payload = form.maxPayloadMb.trim()
  if (payload !== '' && payload !== baseline.maxPayloadMb.trim()) {
    patch.max_payload_mb = limitNumber(payload)
  }
  return patch
}
