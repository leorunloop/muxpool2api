import { describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/errors'

const http = vi.hoisted(() => ({
  apiGet: vi.fn(),
  apiPost: vi.fn(),
}))

vi.mock('@/api/http', () => http)

const { testChannel } = await import('@/api/modules/settings')

describe('设置 · 扩展渠道 · testChannel', () => {
  it('trae HTTP 200 + ok:false 仍判定失败，并保留 ready/total/message', async () => {
    http.apiPost.mockResolvedValue({
      ok: false,
      ready: 0,
      total: 6,
      enabled: 5,
      message: '没有就绪账号',
      models: 0,
      core_url: 'https://trae-api-cn.mchost.guru',
    })
    const result = await testChannel('trae')
    expect(http.apiPost).toHaveBeenCalledWith('/trae/test')
    expect(result.ok).toBe(false)
    expect(result.ready).toBe(0)
    expect(result.total).toBe(6)
    expect(result.message).toBe('没有就绪账号')
  })

  it('503 被归一化为 ok:false，不向组件抛错', async () => {
    http.apiPost.mockRejectedValue(new ApiError({ status: 503, message: 'CodeArts 出口未启用' }))
    const result = await testChannel('codearts')
    expect(result.ok).toBe(false)
    expect(result.status).toBe(503)
    expect(result.message).toBe('CodeArts 出口未启用')
  })

  it('成功时解析模型数与健康状态', async () => {
    http.apiPost.mockResolvedValue({ ok: true, health: 'ok', models: 12 })
    const result = await testChannel('quwork')
    expect(result).toMatchObject({
      ok: true,
      status: 200,
      health: 'ok',
      models: 12,
    })
  })
})
