export type MediaRealm = 'cn' | 'intl'
export type MediaIdentity = 'desktop' | 'cli'

/** GET /settings.media 归一化后的媒体能力配置。 */
export interface MediaConfig {
  enabled: boolean
  realm: string
  identity: string
  imageMaxPerMinute: number
  videoMaxSeconds: number
  videoConcurrency: number
  dailyCreditsPerKey: number
  /** 只读可选出口（media_realms），前端不得回传。 */
  realms: string[]
  /** 只读可选身份（media_identities），前端不得回传。 */
  identities: string[]
}

export interface MediaVideoGeneration {
  minSeconds: number | null
  maxSeconds: number | null
  defaultSeconds: number | null
  resolutions: string[]
  defaultResolution: string
  aspectRatios: string[]
  maxPromptLength: number | null
}

/** GET /v1/media/models 的单个模型目录项。 */
export interface MediaModel {
  id: string
  name: string
  tags: string[]
  creditPerImage: number | null
  creditPerImageMeasured: boolean
  creditPerSecond: number | null
  creditsPerSecond: Record<string, number>
  creditsPerSecondWithReference: Record<string, number>
  creditPerSecondCeiling: number | null
  videoGeneration: MediaVideoGeneration | null
}

export interface MediaModelsState {
  realm: string
  enabled: boolean
  identity: string
  models: MediaModel[]
}

export interface MediaTaskError {
  code: string
  message: string
}

/** GET /v1/media/tasks 的单条异步生视频任务。 */
export interface MediaTask {
  id: string
  status: string
  model: string
  seconds: number | null
  resolution: string
  credit: number | null
  createdAt: number | null
  url: string
  error: MediaTaskError | null
}

export interface MediaTaskStats {
  total: number
  pending: number
  queueDepth: number
  workers: number
  concurrency: number
  active: number
  waiting: number
  busyAccounts: number
  byStatus: Record<string, number>
}

export interface MediaTasksState {
  tasks: MediaTask[]
  stats: MediaTaskStats
}
