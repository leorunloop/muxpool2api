import type { AxiosAdapter } from 'axios'
import { AxiosError } from 'axios'
import { describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/errors'
import {
  apiGet,
  resetUnauthorizedGuard,
  setUnauthorizedHandler,
} from '@/api/http'
import { setPanelToken } from '@/api/session'

function okAdapter(payload: unknown, status = 200): AxiosAdapter {
  return async config => ({
    data: payload,
    status,
    statusText: 'OK',
    headers: {},
    config,
  })
}

function errorAdapter(status: number, data: unknown): AxiosAdapter {
  return async (config) => {
    throw new AxiosError(
      `Request failed with status code ${status}`,
      status >= 500
        ? 'ERR_BAD_RESPONSE'
        : 'ERR_BAD_REQUEST',
      config,
      {},
      {
        data,
        status,
        statusText: 'ERR',
        headers: {},
        config,
      },
    )
  }
}

describe('http 封装', () => {
  it('有令牌时自动附带 X-Panel-Token', async () => {
    setPanelToken('panel-token')
    let seen: Record<string, unknown> = {}
    const adapter: AxiosAdapter = async (config) => {
      seen = config.headers
      return {
        data: { ok: true },
        status: 200,
        statusText: 'OK',
        headers: {},
        config,
      }
    }

    await expect(apiGet('/panel/status', { adapter })).resolves.toEqual({ ok: true })
    expect(seen['X-Panel-Token']).toBe('panel-token')
  })

  it('无令牌时不发鉴权头', async () => {
    let seen: Record<string, unknown> = {}
    const adapter: AxiosAdapter = async (config) => {
      seen = config.headers
      return {
        data: null,
        status: 200,
        statusText: 'OK',
        headers: {},
        config,
      }
    }
    await apiGet('/health', { adapter })
    expect(seen['X-Panel-Token']).toBeUndefined()
  })

  it('401 归一化为 ApiError 且并发失败只回调一次', async () => {
    const handler = vi.fn()
    setUnauthorizedHandler(handler)
    const adapter = errorAdapter(401, {
      error: { message: 'invalid panel token', type: 'auth' },
    })

    const results = await Promise.allSettled([
      apiGet('/accounts', { adapter }),
      apiGet('/usage', { adapter }),
    ])

    expect(results.every(r => r.status === 'rejected')).toBe(true)
    for (const result of results) {
      const reason = (result as PromiseRejectedResult).reason as ApiError
      expect(reason).toBeInstanceOf(ApiError)
      expect(reason.status).toBe(401)
      expect(reason.message).toBe('invalid panel token')
      expect(reason.isAuthError).toBe(true)
    }
    expect(handler).toHaveBeenCalledTimes(1)

    // 登录成功后重置守卫，下一次 401 才会再次唤起登录
    resetUnauthorizedGuard()
    await expect(apiGet('/accounts', { adapter })).rejects.toBeInstanceOf(ApiError)
    expect(handler).toHaveBeenCalledTimes(2)
  })

  it('429 带 reset_at 时给出可读提示', async () => {
    const adapter = errorAdapter(429, {
      error: { message: 'too many login attempts, please wait 42s', code: 429 },
      reset_at: Date.now() + 42_000,
    })
    await expect(apiGet('/panel/login', { adapter })).rejects.toSatisfy(
      (error: unknown) => error instanceof ApiError && error.status === 429 && error.message.includes('42'),
    )
  })

  it('成功响应直接解包 data', async () => {
    await expect(apiGet('/health', {
      adapter: okAdapter({ ok: true, accounts: 3 }),
    }))
      .resolves
      .toEqual({ ok: true, accounts: 3 })
  })
})
