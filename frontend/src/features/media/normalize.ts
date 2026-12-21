import type {
  MediaConfig,
  MediaModel,
  MediaModelsState,
  MediaTask,
  MediaTasksState,
  MediaTaskStats,
  MediaVideoGeneration,
} from './types'
import { asStrictBool as asBool, asNumberOrNull as asNullableNumber, asNumberFromInput as asNumber, asRecord, asTrimmedText as asText, asTrimmedTextList as asTextList } from '@/lib/coerce'

export const MEDIA_DEFAULTS = {
  imageMaxPerMinute: 6,
  videoMaxSeconds: 15,
  videoConcurrency: 3,
  dailyCreditsPerKey: 0,
} as const

export const MEDIA_TASK_PENDING_STATES = [
  'queued',
  'pending',
  'in_progress',
  'running',
] as const

function asNumberMap(value: unknown): Record<string, number> {
  const source = asRecord(value)
  const result: Record<string, number> = {}
  for (const [key, raw] of Object.entries(source)) {
    const parsed = asNullableNumber(raw)
    if (parsed !== null) {
      result[key] = parsed
    }
  }
  return result
}

/** GET /settings（原始 JSON）→ 媒体配置，缺字段回落后端默认值。 */
export function normalizeMediaConfig(input: unknown): MediaConfig {
  const source = asRecord(input)
  const media = asRecord(source.media)
  return {
    enabled: asBool(media.enabled),
    realm: asText(media.realm) || 'cn',
    identity: asText(media.identity) || 'desktop',
    imageMaxPerMinute: asNumber(media.image_max_per_minute, MEDIA_DEFAULTS.imageMaxPerMinute),
    videoMaxSeconds: asNumber(media.video_max_seconds, MEDIA_DEFAULTS.videoMaxSeconds),
    videoConcurrency: asNumber(media.video_concurrency, MEDIA_DEFAULTS.videoConcurrency),
    dailyCreditsPerKey: asNumber(media.daily_credits_per_key, MEDIA_DEFAULTS.dailyCreditsPerKey),
    realms: asTextList(source.media_realms).length > 0
      ? asTextList(source.media_realms)
      : ['cn', 'intl'],
    identities: asTextList(source.media_identities).length > 0
      ? asTextList(source.media_identities)
      : ['desktop', 'cli'],
  }
}

function normalizeVideoGeneration(value: unknown): MediaVideoGeneration | null {
  if (typeof value !== 'object' || value === null || Array.isArray(value)) {
    return null
  }
  const source = asRecord(value)
  return {
    minSeconds: asNullableNumber(source.minSeconds),
    maxSeconds: asNullableNumber(source.maxSeconds),
    defaultSeconds: asNullableNumber(source.defaultSeconds),
    resolutions: asTextList(source.resolutions),
    defaultResolution: asText(source.defaultResolution),
    aspectRatios: asTextList(source.aspectRatios),
    maxPromptLength: asNullableNumber(source.maxPromptLength),
  }
}

function normalizeModel(value: unknown): MediaModel | null {
  const source = asRecord(value)
  const id = asText(source.id)
  if (id === '') {
    return null
  }
  return {
    id,
    name: asText(source.name) || id,
    tags: asTextList(source.tags),
    creditPerImage: asNullableNumber(source.creditPerImage),
    creditPerImageMeasured: asBool(source.creditPerImageMeasured),
    creditPerSecond: asNullableNumber(source.creditPerSecond),
    creditsPerSecond: asNumberMap(source.creditsPerSecond),
    creditsPerSecondWithReference: asNumberMap(source.creditsPerSecondWithReference),
    creditPerSecondCeiling: asNullableNumber(source.creditPerSecondCeiling),
    videoGeneration: normalizeVideoGeneration(source.videoGeneration),
  }
}

/** GET /v1/media/models：只读目录，enabled=false 时也能读。 */
export function normalizeMediaModels(input: unknown): MediaModelsState {
  const source = asRecord(input)
  const models = Array.isArray(source.models)
    ? source.models.map(normalizeModel).filter((item): item is MediaModel => item !== null)
    : []
  return {
    realm: asText(source.realm),
    enabled: asBool(source.enabled),
    identity: asText(source.identity),
    models,
  }
}

function normalizeTaskError(value: unknown): MediaTask['error'] {
  const source = asRecord(value)
  const code = asText(source.code)
  const message = asText(source.message)
  if (code === '' && message === '') {
    return null
  }
  return { code, message }
}

function normalizeTask(value: unknown): MediaTask | null {
  const source = asRecord(value)
  const id = asText(source.id)
  if (id === '') {
    return null
  }
  return {
    id,
    status: asText(source.status).toLowerCase(),
    model: asText(source.model),
    seconds: asNullableNumber(source.seconds),
    resolution: asText(source.resolution),
    credit: asNullableNumber(source.credit),
    createdAt: asNullableNumber(source.created_at),
    url: asText(source.url),
    error: normalizeTaskError(source.error),
  }
}

function normalizeStats(value: unknown): MediaTaskStats {
  const source = asRecord(value)
  return {
    total: asNumber(source.total, 0),
    pending: asNumber(source.pending, 0),
    queueDepth: asNumber(source.queue_depth, 0),
    workers: asNumber(source.workers, 0),
    concurrency: asNumber(source.concurrency, 0),
    active: asNumber(source.active, 0),
    waiting: asNumber(source.waiting, 0),
    busyAccounts: asNumber(source.busy_accounts, 0),
    byStatus: asNumberMap(source.by_status),
  }
}

/** GET /v1/media/tasks：异步生视频任务与队列统计。 */
export function normalizeMediaTasks(input: unknown): MediaTasksState {
  const source = asRecord(input)
  const tasks = Array.isArray(source.tasks)
    ? source.tasks.map(normalizeTask).filter((item): item is MediaTask => item !== null)
    : []
  return {
    tasks,
    stats: normalizeStats(source.stats),
  }
}

export function isMediaTaskActive(status: string): boolean {
  return (MEDIA_TASK_PENDING_STATES as readonly string[]).includes(status)
}

export interface MediaTaskStatusMeta {
  label: string
  tone: string
}

const TASK_STATUS_LABELS: Record<string, string> = {
  queued: '排队中',
  pending: '排队中',
  in_progress: '生成中',
  running: '生成中',
  completed: '已完成',
  failed: '失败',
  canceled: '已取消',
  cancelled: '已取消',
}

/** 后端取消任务对外返回 status=failed + error.code=cancelled，需区分展示。 */
export function mediaTaskStatusMeta(task: Pick<MediaTask, 'status' | 'error'>): MediaTaskStatusMeta {
  if (task.status === 'cancelled' || task.status === 'canceled'
    || (task.status === 'failed' && task.error?.code === 'cancelled')) {
    return { label: '已取消', tone: 'cancelled' }
  }
  return {
    label: TASK_STATUS_LABELS[task.status] ?? task.status,
    tone: task.status || 'queued',
  }
}

function formatCreditValue(value: number): string {
  return Number.isInteger(value)
    ? String(value)
    : value.toFixed(2).replace(/\.?0+$/, '')
}

/** 格式化媒体模型计费说明：覆盖生图实测/估算、多分辨率、参考素材价与未实测上界。 */
export function formatMediaModelCredit(model: MediaModel): string[] {
  const lines: string[] = []
  if (model.creditPerImage !== null) {
    const suffix = model.creditPerImageMeasured
      ? '实测'
      : '估算'
    lines.push(`${formatCreditValue(model.creditPerImage)} 积分/张（${suffix}）`)
  }
  const perResolution = Object.entries(model.creditsPerSecond)
  if (perResolution.length > 0) {
    lines.push(perResolution.map(([res, price]) => `${res} ${formatCreditValue(price)}/秒`).join(' · '))
  }
  else if (model.creditPerSecond !== null) {
    lines.push(`${formatCreditValue(model.creditPerSecond)} 积分/秒`)
  }
  else if (model.creditPerSecondCeiling !== null) {
    lines.push(`≤ ${formatCreditValue(model.creditPerSecondCeiling)} 积分/秒（上界）`)
  }
  const withRef = Object.entries(model.creditsPerSecondWithReference)
  if (withRef.length > 0) {
    lines.push(`带参考 ${withRef.map(([res, price]) => `${res} ${formatCreditValue(price)}/秒`).join(' · ')}`)
  }
  return lines
}
