import type { AxiosRequestConfig } from 'axios'
import { networkApiError, toApiError } from './errors'
import { notifyUnauthorized } from './http'
import { getPanelToken, PANEL_TOKEN_HEADER } from './session'

/** SSE 单条事件：`event:` / `id:` 可选，`data:` 多行按规范以换行拼接。 */
export interface SseEvent {
  event?: string
  id?: string
  data: string
}

/**
 * 纯函数：从缓冲区里切出完整事件，返回剩余不完整的尾巴。
 * 只认 `\n\n` 或 `\r\n\r\n` 作为事件边界，跨 TCP 分片安全。
 */
export function parseSseBuffer(buffer: string): { events: SseEvent[], rest: string } {
  const normalized = buffer.replace(/\r\n/g, '\n')
  const chunks = normalized.split('\n\n')
  const rest = chunks.pop() ?? ''
  const events: SseEvent[] = []

  for (const chunk of chunks) {
    if (chunk.trim() === '') {
      continue
    }
    const dataLines: string[] = []
    let event: string | undefined
    let id: string | undefined
    for (const line of chunk.split('\n')) {
      if (line === '' || line.startsWith(':')) {
        continue
      }
      const colon = line.indexOf(':')
      const field = colon === -1
        ? line
        : line.slice(0, colon)
      const rawValue = colon === -1
        ? ''
        : line.slice(colon + 1)
      const value = rawValue.startsWith(' ')
        ? rawValue.slice(1)
        : rawValue
      if (field === 'data') {
        dataLines.push(value)
      }
      else if (field === 'event') {
        event = value
      }
      else if (field === 'id') {
        id = value
      }
    }
    if (dataLines.length === 0) {
      continue
    }
    const parsed: SseEvent = {
      data: dataLines.join('\n'),
    }
    if (event !== undefined && event !== '') {
      parsed.event = event
    }
    if (id !== undefined && id !== '') {
      parsed.id = id
    }
    events.push(parsed)
  }
  return { events, rest }
}

export interface StreamRequestOptions {
  method?: 'POST' | 'GET'
  /** JSON 请求体；走 SSE 的对话测试与代理透传都用它。 */
  body?: unknown
  headers?: Record<string, string>
  signal?: AbortSignal
  /** 与 http.ts 一致的额外 axios 风格配置，仅取 headers。 */
  config?: AxiosRequestConfig
}

/**
 * 原生 fetch 的 SSE 流：与 http.ts 共享 `X-Panel-Token` 鉴权、401 接管与 ApiError 归一。
 * 中断（AbortController）保持原生 AbortError 语义，不包成 ApiError。
 */
export async function* streamSse(url: string, options: StreamRequestOptions = {}): AsyncGenerator<SseEvent> {
  const { method = 'POST', body, headers = {}, signal } = options
  const token = getPanelToken()
  const requestHeaders: Record<string, string> = {
    Accept: 'text/event-stream',
    ...headers,
  }
  if (body !== undefined) {
    requestHeaders['Content-Type'] = requestHeaders['Content-Type'] ?? 'application/json'
  }
  if (token !== null && token !== '') {
    requestHeaders[PANEL_TOKEN_HEADER] = token
  }

  let response: Response
  try {
    response = await fetch(url, {
      method,
      headers: requestHeaders,
      body: body === undefined
        ? undefined
        : JSON.stringify(body),
      credentials: 'same-origin',
      ...(signal
        ? { signal }
        : {}),
    })
  }
  catch (error) {
    if (error instanceof DOMException || (error as { name?: string }).name === 'AbortError') {
      throw error
    }
    throw networkApiError(error instanceof Error
      ? error.message
      : undefined)
  }

  if (!response.ok) {
    const payload = await safeReadBody(response)
    const apiError = toApiError(payload, response.status)
    if (apiError.isAuthError) {
      // 与 http.ts 同一条 401 通道：共用防重入开关与注入的 handler
      notifyUnauthorized(apiError)
    }
    throw apiError
  }

  if (!response.body) {
    throw networkApiError('后端未返回流式响应体')
  }

  const reader = response.body.getReader()
  const decoder = new TextDecoder('utf-8')
  let buffer = ''
  try {
    while (true) {
      const { done, value } = await reader.read()
      if (done) {
        break
      }
      buffer += decoder.decode(value, { stream: true })
      const { events, rest } = parseSseBuffer(buffer)
      buffer = rest
      for (const event of events) {
        if (event.data === '[DONE]') {
          return
        }
        yield event
      }
    }
    buffer += decoder.decode()
    const { events } = parseSseBuffer(`${buffer}\n\n`)
    for (const event of events) {
      if (event.data === '[DONE]') {
        return
      }
      yield event
    }
  }
  finally {
    try {
      await reader.cancel()
    }
    catch {
      // 已结束或已中断：忽略二次取消错误
    }
    reader.releaseLock()
  }
}

async function safeReadBody(response: Response): Promise<unknown> {
  try {
    const text = await response.text()
    if (text.trim() === '') {
      return null
    }
    try {
      return JSON.parse(text) as unknown
    }
    catch {
      return text
    }
  }
  catch {
    return null
  }
}
