import type { ChannelId, ChannelsSettings } from '../types'
import { diffValues, num, numberError } from './shared'

// ------------------------------------------------------------------ 扩展渠道
/** 三个渠道共用的可编辑字段：未使用的字段留空/关闭，提交时按渠道白名单裁剪。 */
export interface ChannelEditableFields {
  enabled: boolean
  timeoutSeconds: string
  streamTimeoutSeconds: string
  modelsTtlSeconds: string
  maxConcurrent: string
  autoCheckin: boolean
  balanceTtlSeconds: string
}

export interface CodeArtsFormState extends ChannelEditableFields {
  benefitAutoClaim: boolean
  creditsAutoClaim: boolean
}

export interface QuWorkFormState extends ChannelEditableFields {}

export interface DoubaoworkFormState extends ChannelEditableFields {
  defaultModel: string
  checkinHour: string
}

export interface TraeFormState extends ChannelEditableFields {}

export interface ChannelsFormState {
  codearts: CodeArtsFormState
  quwork: QuWorkFormState
  doubaowork: DoubaoworkFormState
  trae: TraeFormState
}

export function channelsFormFrom(settings: ChannelsSettings): ChannelsFormState {
  return {
    codearts: {
      enabled: settings.codearts.enabled,
      timeoutSeconds: num(settings.codearts.timeoutSeconds),
      streamTimeoutSeconds: num(settings.codearts.streamTimeoutSeconds),
      modelsTtlSeconds: num(settings.codearts.modelsTtlSeconds),
      maxConcurrent: num(settings.codearts.maxConcurrent),
      autoCheckin: false,
      balanceTtlSeconds: '',
      benefitAutoClaim: settings.codearts.benefitAutoClaim,
      creditsAutoClaim: settings.codearts.creditsAutoClaim,
    },
    quwork: {
      enabled: settings.quwork.enabled,
      autoCheckin: settings.quwork.autoCheckin,
      maxConcurrent: num(settings.quwork.maxConcurrent),
      timeoutSeconds: num(settings.quwork.timeoutSeconds),
      streamTimeoutSeconds: num(settings.quwork.streamTimeoutSeconds),
      modelsTtlSeconds: num(settings.quwork.modelsTtlSeconds),
      balanceTtlSeconds: num(settings.quwork.balanceTtlSeconds),
    },
    doubaowork: {
      enabled: settings.doubaowork.enabled,
      autoCheckin: settings.doubaowork.autoCheckin,
      maxConcurrent: num(settings.doubaowork.maxConcurrent),
      timeoutSeconds: num(settings.doubaowork.timeoutSeconds),
      streamTimeoutSeconds: num(settings.doubaowork.streamTimeoutSeconds),
      modelsTtlSeconds: num(settings.doubaowork.modelsTtlSeconds),
      balanceTtlSeconds: num(settings.doubaowork.balanceTtlSeconds),
      defaultModel: settings.doubaowork.defaultModel,
      checkinHour: num(settings.doubaowork.checkinHour),
    },
    trae: {
      enabled: settings.trae.enabled,
      autoCheckin: settings.trae.autoCheckin,
      maxConcurrent: num(settings.trae.maxConcurrent),
      timeoutSeconds: num(settings.trae.timeoutSeconds),
      streamTimeoutSeconds: num(settings.trae.streamTimeoutSeconds),
      modelsTtlSeconds: num(settings.trae.modelsTtlSeconds),
      balanceTtlSeconds: num(settings.trae.balanceTtlSeconds),
    },
  }
}

export function channelsSignature(form: ChannelsFormState): string {
  return JSON.stringify(form)
}

interface ChannelLimits {
  maxTimeout: [number, number]
  stream: [number, number]
  models: [number, number]
  concurrent: [number, number]
  balance?: [number, number]
}

const CHANNEL_LIMITS: Record<ChannelId, ChannelLimits> = {
  codearts: {
    maxTimeout: [1, 600],
    stream: [1, 3600],
    models: [60, 86400],
    concurrent: [1, 20],
  },
  quwork: {
    maxTimeout: [5, 120],
    stream: [30, 1800],
    models: [30, 3600],
    concurrent: [1, 20],
    balance: [15, 600],
  },
  doubaowork: {
    maxTimeout: [1, 300],
    stream: [1, 1800],
    models: [1, 86400],
    concurrent: [1, 16],
    balance: [1, 600],
  },
  trae: {
    maxTimeout: [5, 120],
    stream: [30, 1800],
    models: [10, 3600],
    concurrent: [1, 32],
    balance: [10, 3600],
  },
}

export function validateChannelsSettings(form: ChannelsFormState): Record<string, string> {
  const errors: Record<string, string> = {}
  for (const id of [
    'codearts',
    'quwork',
    'doubaowork',
    'trae',
  ] as const) {
    const limits = CHANNEL_LIMITS[id]
    const entry = form[id] as unknown as Record<string, unknown>
    const set = (field: string, message: string) => {
      if (message !== '') {
        errors[`${id}.${field}`] = message
      }
    }
    set('timeout_seconds', numberError(String(entry.timeoutSeconds ?? ''), ...limits.maxTimeout))
    set('stream_timeout_seconds', numberError(String(entry.streamTimeoutSeconds ?? ''), ...limits.stream))
    set('models_ttl_seconds', numberError(String(entry.modelsTtlSeconds ?? ''), ...limits.models))
    set('max_concurrent', numberError(String(entry.maxConcurrent ?? ''), ...limits.concurrent, true))
    if (limits.balance !== undefined) {
      set('balance_ttl_seconds', numberError(String(entry.balanceTtlSeconds ?? ''), ...limits.balance))
    }
  }
  const checkinHour = numberError(String(form.doubaowork.checkinHour ?? ''), 0, 23, true)
  if (checkinHour !== '') {
    errors['doubaowork.checkin_hour'] = checkinHour
  }
  return errors
}

function codeartsValues(form: CodeArtsFormState): Record<string, unknown> {
  return {
    enabled: form.enabled,
    timeout_seconds: Number(form.timeoutSeconds),
    stream_timeout_seconds: Number(form.streamTimeoutSeconds),
    models_ttl_seconds: Number(form.modelsTtlSeconds),
    max_concurrent: Number(form.maxConcurrent),
    benefit_auto_claim: form.benefitAutoClaim,
    credits_auto_claim: form.creditsAutoClaim,
  }
}

function quworkValues(form: QuWorkFormState): Record<string, unknown> {
  return {
    enabled: form.enabled,
    auto_checkin: form.autoCheckin,
    max_concurrent: Number(form.maxConcurrent),
    timeout_seconds: Number(form.timeoutSeconds),
    stream_timeout_seconds: Number(form.streamTimeoutSeconds),
    models_ttl_seconds: Number(form.modelsTtlSeconds),
    balance_ttl_seconds: Number(form.balanceTtlSeconds),
  }
}

function doubaoworkValues(form: DoubaoworkFormState): Record<string, unknown> {
  return {
    enabled: form.enabled,
    auto_checkin: form.autoCheckin,
    max_concurrent: Number(form.maxConcurrent),
    timeout_seconds: Number(form.timeoutSeconds),
    stream_timeout_seconds: Number(form.streamTimeoutSeconds),
    default_model: form.defaultModel.trim(),
    checkin_hour: Number(form.checkinHour),
  }
}

function traeValues(form: TraeFormState): Record<string, unknown> {
  return {
    enabled: form.enabled,
    auto_checkin: form.autoCheckin,
    max_concurrent: Number(form.maxConcurrent),
    timeout_seconds: Number(form.timeoutSeconds),
    stream_timeout_seconds: Number(form.streamTimeoutSeconds),
    models_ttl_seconds: Number(form.modelsTtlSeconds),
    balance_ttl_seconds: Number(form.balanceTtlSeconds),
  }
}

/** 只提交变更过的渠道与字段；只读字段（configured/accounts/healthy/base_url/core_url/stats）天然不在 values 里。 */
export function buildChannelsPatch(
  current: ChannelsFormState,
  baseline: ChannelsFormState,
): Record<string, unknown> {
  const patch: Record<string, unknown> = {}
  const codearts = diffValues(codeartsValues(current.codearts), codeartsValues(baseline.codearts))
  if (Object.keys(codearts).length > 0) {
    patch.codearts = codearts
  }
  const quwork = diffValues(quworkValues(current.quwork), quworkValues(baseline.quwork))
  if (Object.keys(quwork).length > 0) {
    patch.quwork = quwork
  }
  const doubaowork = diffValues(doubaoworkValues(current.doubaowork), doubaoworkValues(baseline.doubaowork))
  if (Object.keys(doubaowork).length > 0) {
    patch.doubaowork = doubaowork
  }
  const trae = diffValues(traeValues(current.trae), traeValues(baseline.trae))
  if (Object.keys(trae).length > 0) {
    patch.trae = trae
  }
  return patch
}
