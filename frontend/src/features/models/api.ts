import type { ChatMessage } from '@/features/models/types'
import { endpoints } from '@/api/endpoints'
import { streamSse } from '@/api/stream'

export interface ChatStreamRequest {
  model: string
  messages: ChatMessage[]
  /** 当前模型页选中的渠道；非空时必须通过 query 透传，优先于密钥绑定与默认渠道。 */
  realm?: string
  /** 可选思考档位；仅在模型声明 reasoningEfforts 时透传。 */
  reasoningEffort?: string
  sseTimeoutMs?: number
}

/**
 * 管理对话测试：带上面板 token 走管理通道，
 * 客户端只负责把 body 拼成 OpenAI 形状，鉴权交给共享 stream 层。
 */
export function streamChat(request: ChatStreamRequest, signal?: AbortSignal) {
  const realm = request.realm?.trim() ?? ''
  const url = realm === ''
    ? endpoints.chat
    : `${endpoints.chat}?realm=${encodeURIComponent(realm)}`
  const body = {
    model: request.model,
    stream: true,
    messages: request.messages.map(message => ({ role: message.role, content: message.content })),
    ...(request.reasoningEffort !== undefined && request.reasoningEffort !== ''
      ? { reasoning_effort: request.reasoningEffort }
      : {}),
  }
  return streamSse(url, {
    method: 'POST',
    body,
    signal,
    headers: {
      Accept: 'text/event-stream',
      ...(realm === ''
        ? {}
        : { 'X-Realm': realm }),
    },
  })
}
