import { afterEach, describe, expect, it, vi } from 'vitest'
import { streamChat } from '@/features/models/api'
import { catalogStatus } from '@/features/models/display'
import { normalizeCatalog, normalizeModel } from '@/features/models/normalize'
import { parseChatData } from '@/features/models/parseChat'

afterEach(() => {
  vi.unstubAllGlobals()
})

describe('parseChatData', () => {
  it('解析增量内容与思考内容', () => {
    const events = parseChatData(JSON.stringify({
      id: 'chatcmpl-1',
      model: 'deepseek-v4.1-flash',
      choices: [
        {
          index: 0,
          delta: { content: '你', reasoning_content: '想一想' },
          finish_reason: null,
        },
      ],
    }))
    expect(events).toHaveLength(1)
    const first = events[0]
    expect(first?.kind).toBe('delta')
    if (first?.kind === 'delta') {
      expect(first.delta.content).toBe('你')
      expect(first.delta.reasoning).toBe('想一想')
      expect(first.delta.model).toBe('deepseek-v4.1-flash')
    }
  })

  it('多段合并 usage 与 finish_reason，[DONE] 收束', () => {
    const usage = parseChatData(JSON.stringify({
      usage: { prompt_tokens: 3, completion_tokens: 2, total_tokens: 5 },
    }))
    expect(usage[0]).toMatchObject({
      kind: 'usage',
      usage: { totalTokens: 5 },
    })

    expect(parseChatData('[DONE]')).toEqual([
      { kind: 'done' },
    ])
    const finish = parseChatData(JSON.stringify({
      choices: [
        { delta: {}, finish_reason: 'stop' },
      ],
    }))
    expect(finish[0]?.kind).toBe('delta')
  })

  it('非法 JSON 与错误对象都不抛错', () => {
    expect(parseChatData('{oops')).toEqual([
      { kind: 'invalid', message: '响应不是合法 JSON' },
    ])
    const error = parseChatData(JSON.stringify({
      error: { message: '没有可用账号' },
    }))
    expect(error[0]).toMatchObject({ kind: 'invalid', message: '没有可用账号' })
  })
})

describe('normalize models', () => {
  it('未知字段不崩，缺省名与能力兜底', () => {
    const model = normalizeModel({
      id: 'm-1',
      owned_by: 'trae',
      max_output_tokens: '12800',
      capabilities: { vision: true },
    })
    expect(model).toMatchObject({
      id: 'm-1',
      name: 'm-1',
      ownedBy: 'trae',
      supportsVision: true,
    })
    expect(normalizeModel(null)).toBeNull()
    expect(normalizeModel({})).toBeNull()
  })

  it('目录非数组时兜底空列表', () => {
    const catalog = normalizeCatalog({
      data: 'oops',
      catalog: { source: 'bundled', fetched_at: 1797067896 },
    })
    expect(catalog.models).toEqual([])
    expect(catalog.catalogSource).toBe('bundled')
    expect(catalog.fetchedAt).toBe(1797067896 * 1000)
  })

  it('解析渠道数组、禁用账号计数与运行态摘要，非法字段安全兜底', () => {
    const model = normalizeModel({
      id: 'm-auto',
      channels: ['intl', ' cn ', 'intl', '', 42],
      disabled_accounts: '3',
    })!
    expect(model.channels).toEqual(['intl', 'cn'])
    expect(model.disabledAccounts).toBe(3)
    expect(normalizeModel({ id: 'm-basic' })).toMatchObject({
      channels: [],
      disabledAccounts: 0,
    })

    const catalog = normalizeCatalog({
      data: [
        {
          id: 'm-auto',
          channels: ['intl', 'codearts'],
        },
      ],
      runtime: {
        channel_enabled: true,
        total_accounts: '6',
        healthy_accounts: 3,
      },
    })
    expect(catalog.models[0]).toMatchObject({
      channels: ['intl', 'codearts'],
      disabledAccounts: 0,
    })
    expect(catalog.runtime).toEqual({
      channelEnabled: true,
      totalAccounts: 6,
      healthyAccounts: 3,
    })

    expect(normalizeCatalog({
      data: [],
      runtime: {
        channel_enabled: false,
        total_accounts: -2,
        healthy_accounts: 'bad',
      },
    }).runtime).toEqual({
      channelEnabled: false,
      totalAccounts: 0,
      healthyAccounts: 0,
    })
    expect(normalizeCatalog({ data: [], runtime: 'oops' }).runtime).toBeNull()
    expect(normalizeCatalog({ data: [] }).runtime).toBeNull()
  })

  it('catalogStatus 区分自动池聚合目录与内置静态目录', () => {
    expect(catalogStatus('auto', null)).toEqual({
      text: '自动池聚合目录',
      tone: 'live',
    })
    expect(catalogStatus('builtin', 1797067896)).toEqual({
      text: '内置静态目录',
      tone: 'muted',
    })
  })
})

describe('streamChat 渠道透传', () => {
  function stubSseFetch() {
    const fetchMock = vi.fn(async (_input: string | URL | Request, _init?: RequestInit) => new Response('data: [DONE]\n\n', {
      status: 200,
      headers: { 'Content-Type': 'text/event-stream' },
    }))
    vi.stubGlobal('fetch', fetchMock)
    return fetchMock
  }

  it.each(['codearts', 'trae'])('%s 通过 query 和 X-Realm 透传', async (realm) => {
    const fetchMock = stubSseFetch()
    const iterator = streamChat({
      model: 'model-a',
      realm,
      messages: [
        {
          id: 'user-1',
          role: 'user',
          content: '你好',
          createdAt: 1,
        },
      ],
    })

    expect((await iterator.next()).done).toBe(true)
    expect(fetchMock).toHaveBeenCalledTimes(1)
    const [url, init] = fetchMock.mock.calls[0] as [string, RequestInit]
    expect(url).toBe(`/v1/chat/completions?realm=${realm}`)
    expect(init.method).toBe('POST')
    expect((init.headers as Record<string, string>)['X-Realm']).toBe(realm)
    expect(JSON.parse(String(init.body))).toEqual({
      model: 'model-a',
      stream: true,
      messages: [
        { role: 'user', content: '你好' },
      ],
    })
  })

  it('realm 进行 URL 编码；未提供时保持原地址且不发 X-Realm', async () => {
    const encodedFetch = stubSseFetch()
    await streamChat({
      model: 'model-a',
      realm: 'work buddy/cn',
      messages: [],
    }).next()
    expect((encodedFetch.mock.calls[0] as [string])[0]).toBe('/v1/chat/completions?realm=work%20buddy%2Fcn')

    vi.unstubAllGlobals()
    const plainFetch = stubSseFetch()
    await streamChat({
      model: 'model-a',
      messages: [],
    }).next()
    const [url, init] = plainFetch.mock.calls[0] as [string, RequestInit]
    expect(url).toBe('/v1/chat/completions')
    expect((init.headers as Record<string, string>)['X-Realm']).toBeUndefined()
  })
})
