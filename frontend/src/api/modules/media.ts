import type { MediaModelsState, MediaTasksState } from '@/features/media/types'
import { endpoints } from '@/api/endpoints'
import { ApiError } from '@/api/errors'
import { apiGet, apiPost } from '@/api/http'
import { normalizeMediaModels, normalizeMediaTasks } from '@/features/media/normalize'

/** GET /v1/media/models：只读媒体目录，未开启媒体路由时也能预览。 */
export async function fetchMediaModels(realm = ''): Promise<MediaModelsState> {
  const trimmed = realm.trim()
  const payload = await apiGet<unknown>(
    endpoints.media.models,
    trimmed === ''
      ? {}
      : {
          params: { realm: trimmed },
        },
  )
  return normalizeMediaModels(payload)
}

/** GET /v1/media/tasks：异步生视频任务（每个 Key 只看得到自己提交的）。 */
export async function fetchMediaTasks(limit = 50): Promise<MediaTasksState> {
  const payload = await apiGet<unknown>(endpoints.media.tasks, {
    params: { limit },
  })
  return normalizeMediaTasks(payload)
}

export interface MediaCancelOutcome {
  ok: boolean
  message: string
}

export interface MediaImageGenerateRequest {
  prompt: string
  model?: string
  size?: string
}

export interface MediaImageEditRequest {
  prompt: string
  image: string
  model?: string
  size?: string
}

export interface MediaImageGenerateOutcome {
  ok: boolean
  url: string
  b64Json: string
  revisedPrompt: string
  model: string
  credit: number | null
  hint: string
  message: string
}

export interface MediaVideoSubmitRequest {
  prompt: string
  model?: string
  seconds?: number
  resolution?: string
  aspect_ratio?: string
  image?: string
}

export interface MediaVideoSubmitOutcome {
  ok: boolean
  taskId: string
  status: string
  queuePosition: number | null
  hint: string
  message: string
}

function messageOf(error: unknown, fallback: string): string {
  if (error instanceof ApiError) {
    return error.message || fallback
  }
  return error instanceof Error
    ? error.message
    : fallback
}

function asRecord(value: unknown): Record<string, unknown> {
  return typeof value === 'object' && value !== null
    ? value as Record<string, unknown>
    : {}
}

function asString(value: unknown): string {
  return typeof value === 'string'
    ? value.trim()
    : ''
}

function asNumber(value: unknown): number | null {
  return typeof value === 'number' && Number.isFinite(value)
    ? value
    : null
}

function parseImageOutcome(
  raw: unknown,
  fallbackModel: string,
): MediaImageGenerateOutcome {
  const record = asRecord(raw)
  const dataList = Array.isArray(record.data)
    ? record.data
    : []
  const first = asRecord(dataList[0])
  return {
    ok: true,
    url: asString(first.url),
    b64Json: asString(first.b64_json),
    revisedPrompt: asString(first.revised_prompt),
    model: asString(record.model) || fallbackModel,
    credit: asNumber(record.credit),
    hint: asString(record.hint),
    message: '生成成功',
  }
}

/** POST /v1/images/generations：面板快速试跑文生图（走面板会话鉴权）。 */
export async function generateMediaImage(
  body: MediaImageGenerateRequest,
): Promise<MediaImageGenerateOutcome> {
  try {
    const raw = await apiPost<unknown>(endpoints.media.imagesGenerations, body, {
      timeout: 120_000,
    })
    return parseImageOutcome(raw, body.model ?? '')
  }
  catch (error) {
    return {
      ok: false,
      url: '',
      b64Json: '',
      revisedPrompt: '',
      model: body.model ?? '',
      credit: null,
      hint: '',
      message: messageOf(error, '生图请求失败'),
    }
  }
}

/** POST /v1/images/edits：面板快速试跑改图（支持 URL 或 Base64 data URL）。 */
export async function editMediaImage(
  body: MediaImageEditRequest,
): Promise<MediaImageGenerateOutcome> {
  try {
    const raw = await apiPost<unknown>(endpoints.media.imagesEdits, body, {
      timeout: 120_000,
    })
    return parseImageOutcome(raw, body.model ?? '')
  }
  catch (error) {
    return {
      ok: false,
      url: '',
      b64Json: '',
      revisedPrompt: '',
      model: body.model ?? '',
      credit: null,
      hint: '',
      message: messageOf(error, '改图请求失败'),
    }
  }
}

/** POST /v1/videos：面板快速提交异步生视频任务（支持可选首帧图）。 */
export async function submitMediaVideo(
  body: MediaVideoSubmitRequest,
): Promise<MediaVideoSubmitOutcome> {
  try {
    const raw = await apiPost<unknown>(endpoints.media.videos, body, {
      timeout: 60_000,
    })
    const record = asRecord(raw)
    return {
      ok: true,
      taskId: asString(record.id),
      status: asString(record.status),
      queuePosition: asNumber(record.queue_position),
      hint: asString(record.hint),
      message: '任务已提交',
    }
  }
  catch (error) {
    return {
      ok: false,
      taskId: '',
      status: '',
      queuePosition: null,
      hint: '',
      message: messageOf(error, '生视频提交失败'),
    }
  }
}

/** POST /v1/videos/{id}/cancel：取消排队中的任务（进行中的可能已扣费）。 */
export async function cancelMediaVideoTask(id: string): Promise<MediaCancelOutcome> {
  if (id.trim() === '') {
    return { ok: false, message: '缺少任务 id' }
  }
  try {
    const payload = await apiPost<unknown>(endpoints.media.videoCancel(id))
    const record = asRecord(payload)
    const status = asString(record.status)
    return {
      ok: true,
      message: status !== ''
        ? `已取消（${status}）`
        : '取消请求已发送',
    }
  }
  catch (error) {
    return {
      ok: false,
      message: messageOf(error, '取消失败'),
    }
  }
}
