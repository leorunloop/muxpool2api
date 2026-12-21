import type { MediaConfig } from './types'
import { MEDIA_DEFAULTS } from './normalize'

export interface MediaFormState {
  enabled: boolean
  realm: string
  identity: string
  imageMaxPerMinute: string
  videoMaxSeconds: string
  videoConcurrency: string
  dailyCreditsPerKey: string
}

export const MEDIA_LIMITS = {
  imageMaxPerMinute: { min: 1, max: 60 },
  videoMaxSeconds: { min: 1, max: 60 },
  videoConcurrency: { min: 1, max: 8 },
  dailyCreditsPerKey: { min: 0, max: 100_000 },
} as const

export function mediaFormFrom(config: MediaConfig): MediaFormState {
  return {
    enabled: config.enabled,
    realm: config.realm,
    identity: config.identity,
    imageMaxPerMinute: String(config.imageMaxPerMinute),
    videoMaxSeconds: String(config.videoMaxSeconds),
    videoConcurrency: String(config.videoConcurrency),
    dailyCreditsPerKey: String(config.dailyCreditsPerKey),
  }
}

export function mediaSignature(form: MediaFormState): string {
  return JSON.stringify([
    form.enabled,
    form.realm,
    form.identity,
    form.imageMaxPerMinute.trim(),
    form.videoMaxSeconds.trim(),
    form.videoConcurrency.trim(),
    form.dailyCreditsPerKey.trim(),
  ])
}

function isNumericText(text: string): boolean {
  return /^-?\d+(?:\.\d+)?$/.test(text)
}

function rangeError(
  text: string,
  label: string,
  min: number,
  max: number,
): string | null {
  const trimmed = text.trim()
  if (trimmed === '') {
    return `请填写${label}`
  }
  if (!isNumericText(trimmed) || !Number.isInteger(Number(trimmed))) {
    return `${label}必须是整数`
  }
  const value = Number(trimmed)
  if (value < min || value > max) {
    return `${label}需在 ${min}–${max} 之间`
  }
  return null
}

/** 后端 validate_media_patch 严格白名单：这些字段必须整数且在区间内。 */
export function validateMediaSettings(form: MediaFormState): Record<string, string> {
  const errors: Record<string, string> = {}
  const fields = [
    [
      'image_max_per_minute',
      '每分钟生图上限',
      form.imageMaxPerMinute,
      MEDIA_LIMITS.imageMaxPerMinute,
    ],
    [
      'video_max_seconds',
      '视频时长上限',
      form.videoMaxSeconds,
      MEDIA_LIMITS.videoMaxSeconds,
    ],
    [
      'video_concurrency',
      '生视频并发',
      form.videoConcurrency,
      MEDIA_LIMITS.videoConcurrency,
    ],
    [
      'daily_credits_per_key',
      '每 Key 每日积分上限',
      form.dailyCreditsPerKey,
      MEDIA_LIMITS.dailyCreditsPerKey,
    ],
  ] as const
  for (const [key, label, text, limit] of fields) {
    const error = rangeError(text, label, limit.min, limit.max)
    if (error !== null) {
      errors[key] = error
    }
  }
  return errors
}

/**
 * 只提交变化的字段，并且必须包在 `{ media: {...} }` 里。
 * 空 diff 返回 {}，调用方据此拦截 —— 绝不把只读的 realms/identities 回传。
 */
export function buildMediaPatch(
  initial: MediaFormState,
  current: MediaFormState,
): Record<string, unknown> {
  const media: Record<string, unknown> = {}
  if (initial.enabled !== current.enabled) {
    media.enabled = current.enabled
  }
  if (initial.realm !== current.realm) {
    media.realm = current.realm
  }
  if (initial.identity !== current.identity) {
    media.identity = current.identity
  }
  const numeric: Array<[string, keyof MediaFormState]> = [
    ['image_max_per_minute', 'imageMaxPerMinute'],
    ['video_max_seconds', 'videoMaxSeconds'],
    ['video_concurrency', 'videoConcurrency'],
    ['daily_credits_per_key', 'dailyCreditsPerKey'],
  ]
  for (const [key, field] of numeric) {
    const before = String(initial[field]).trim()
    const after = String(current[field]).trim()
    if (before !== after) {
      media[key] = Number(after)
    }
  }
  return Object.keys(media).length > 0
    ? { media }
    : {}
}

/** 表单未初始化时的占位值：与后端默认值一致，避免闪一下 0。 */
export function emptyMediaConfig(): MediaConfig {
  return {
    enabled: false,
    realm: 'cn',
    identity: 'desktop',
    imageMaxPerMinute: MEDIA_DEFAULTS.imageMaxPerMinute,
    videoMaxSeconds: MEDIA_DEFAULTS.videoMaxSeconds,
    videoConcurrency: MEDIA_DEFAULTS.videoConcurrency,
    dailyCreditsPerKey: MEDIA_DEFAULTS.dailyCreditsPerKey,
    realms: ['cn', 'intl'],
    identities: ['desktop', 'cli'],
  }
}
