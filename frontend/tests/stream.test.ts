import { describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/errors'
import { setUnauthorizedHandler } from '@/api/http'
import { setPanelToken } from '@/api/session'
import { parseSseBuffer, streamSse } from '@/api/stream'

function sseResponse(chunks: string[], init: ResponseInit = { status: 200 }): Response {
  const encoder = new TextEncoder()
  const stream = new ReadableStream<Uint8Array>({
    start(controller) {
      for (const chunk of chunks) {
        controller.enqueue(encoder.encode(chunk))
      }
      controller.close()
    },
  })
  return new Response(stream, {
    ...init,
    headers: { 'Content-Type': 'text/event-stream' },
  })
}

async function collect(url = '/v1/chat/completions', signal?: AbortSignal): Promise<string[]> {
  const received: string[] = []
  const options = signal
    ? {
        body: { stream: true },
        signal,
      }
    : {
        body: { stream: true },
      }
  for await (const event of streamSse(url, options)) {
    received.push(event.event !== undefined
      ? `${event.event}:${event.data}`
      : event.data)
  }
  return received
}

describe('parseSseBuffer', () => {
  it('按空行切事件并保留不完整尾巴', () => {
    const { events, rest } = parseSseBuffer('data: a\n\ndata: b\n\nevent: ping\ndata: c')
    expect(events.map(e => e.data)).toEqual(['a', 'b'])
    expect(rest).toBe('event: ping\ndata: c')
  })

  it('兼容 CRLF、多行 data 与注释行', () => {
    const { events } = parseSseBuffer(': keep-alive\r\n\r\ndata: line1\r\ndata: line2\r\n\r\n')
    expect(events).toHaveLength(1)
    expect(events[0]?.data).toBe('line1\nline2')
  })

  it('解析 event 与 id 字段', () => {
    const { events } = parseSseBuffer('id: 7\nevent: delta\ndata: {"x":1}\n\n')
    expect(events[0]).toEqual({ id: '7', event: 'delta', data: '{"x":1}' })
  })
})

describe('streamSse', () => {
  it('拼接收到的分片并遇到 [DONE] 结束', async () => {
    setPanelToken('tok-1')
    const fetchMock = vi.fn().mockResolvedValue(sseResponse([
      'data: {"delta":"he',
      'llo"}\n\n',
      'data: [DONE]\n\n',
      'data: {"ignored":true}\n\n',
    ]))
    vi.stubGlobal('fetch', fetchMock)

    const events = await collect()

    expect(events).toEqual(['{"delta":"hello"}'])
    const [, init] = fetchMock.mock.calls[0] as [string, RequestInit]
    expect((init.headers as Record<string, string>)['X-Panel-Token']).toBe('tok-1')
    expect(init.credentials).toBe('same-origin')
  })

  it('401 归一化为 ApiError 并触发一次登录回调', async () => {
    const handler = vi.fn()
    setUnauthorizedHandler(handler)
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(new Response(
      JSON.stringify({
        error: { message: 'panel authentication required', type: 'auth' },
      }),
      {
        status: 401,
        headers: { 'Content-Type': 'application/json' },
      },
    )))

    await expect(collect()).rejects.toSatisfy(
      (error: unknown) => error instanceof ApiError && error.status === 401 && error.isAuthError,
    )
    expect(handler).toHaveBeenCalledOnce()
  })

  it('网络异常归一化为断连态 ApiError', async () => {
    vi.stubGlobal('fetch', vi.fn().mockRejectedValue(new TypeError('Failed to fetch')))
    await expect(collect()).rejects.toSatisfy(
      (error: unknown) => error instanceof ApiError && error.isNetworkError,
    )
  })

  it('外部中断保持 AbortError 语义', async () => {
    const controller = new AbortController()
    vi.stubGlobal('fetch', vi.fn().mockImplementation(async (_url: string, init: RequestInit) => {
      const signal = init.signal
      if (signal?.aborted) {
        return Promise.reject(new DOMException('Aborted', 'AbortError'))
      }
      return new Promise((_resolve, reject) => {
        signal?.addEventListener('abort', () => reject(new DOMException('Aborted', 'AbortError')))
      })
    }))

    const pending = collect('/v1/chat/completions', controller.signal)
    controller.abort()

    await expect(pending).rejects.toMatchObject({ name: 'AbortError' })
  })
})
