/** 6 个渠道的稳定标识：与后端路径前缀一一对应。 */
export const CHANNEL_IDS = [
  'workbuddy-cn',
  'workbuddy-intl',
  'codearts',
  'quwork',
  'doubaowork',
  'trae',
] as const

export type ChannelId = typeof CHANNEL_IDS[number]

/** 后端错误响应的宽松形态：历史接口存在多种字段名。 */
export interface RawErrorPayload {
  error?: unknown
  message?: unknown
  detail?: unknown
  code?: unknown
  type?: unknown
}

export interface Paginated<T> {
  items: T[]
  total: number
}
