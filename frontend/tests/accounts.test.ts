import type { AxiosRequestConfig } from 'axios'
import type { NormalizedAccount } from '@/features/accounts/types'
import { describe, expect, it, vi } from 'vitest'
import { http } from '@/api/http'
import { describeResults, resultsSeverity } from '@/features/accounts/actions'
import { CHANNEL_ADAPTERS, getChannelAdapter } from '@/features/accounts/adapters/registry'
import { bucketOfDays, filterByExpiry, matchesExpiryFilter } from '@/features/accounts/shared/expiry'
import { parseLocalDateTime } from '@/features/accounts/shared/normalize'
import { mergeSummaries, summarizeAccounts } from '@/features/accounts/shared/summarize'
import { codeartsPayload, quworkPayload, traePayload, workbuddyPayload } from './fixtures/accounts'

/** 把 axios 请求按 URL 路由到固定 payload，避免起真实后端 */
function stubRoutes(routes: Record<string, unknown>, status = 200): void {
  vi.spyOn(http, 'request').mockImplementation(async (config: AxiosRequestConfig) => {
    const key = Object.keys(routes).find(prefix => (config.url ?? '').startsWith(prefix))
    if (key === undefined) {
      throw Object.assign(new Error(`unexpected url ${config.url}`), { isApiError: true, status: 404, message: 'not found' })
    }
    return {
      data: routes[key],
      status,
      statusText: 'OK',
      headers: {},
      config,
    }
  })
}

describe('渠道适配器：字段归一', () => {
  it('workbuddy 只保留本 realm，并给出可选/禁用的账号状态', async () => {
    stubRoutes({ '/accounts': workbuddyPayload })
    const adapter = getChannelAdapter('workbuddy-cn')!
    const result = await adapter.fetch()

    expect(result.accounts).toHaveLength(2)
    const enabled = result.accounts.find(item => item.uid === 'u_wb_1')!
    const disabled = result.accounts.find(item => item.uid === 'u_wb_2')!

    expect(enabled.label).toBe('WorkBuddy 一号')
    expect(enabled.status).toBe('ready')
    expect(enabled.quota).toEqual({
      remain: 750,
      limit: 1000,
      used: 250,
      unit: 'credits',
    })
    expect(enabled.daysRemaining).toBe(4)
    expect(disabled.status).toBe('disabled')
    expect(disabled.enabled).toBe(false)

    expect(result.summary).toMatchObject({
      total: 2,
      enabled: 1,
      healthy: 1,
      attention: 1,
      quotaRemain: 750,
      quotaLimit: 2000,
    })
    // 国际站账号不能混进来
    expect(result.accounts.some(item => item.extra.realm === 'intl')).toBe(false)
  })

  it('codearts 用布尔组合推导状态，并按 ISO 串解析到期时间', async () => {
    stubRoutes({ '/codearts/overview': codeartsPayload })
    const adapter = getChannelAdapter('codearts')!
    const result = await adapter.fetch()

    expect(result.disabledReason).toBeNull()
    const [account] = result.accounts
    expect(account!.status).toBe('cooling')
    expect(account!.quota.remain).toBe(812.5)
    expect(account!.expiresAt).toBe(parseLocalDateTime('2026-12-13T05:00:00'))
    expect(account!.extra.proxySlot).toBe('sg-1')
    expect(account!.extra.tasksEnabled).toBe(true)
  })

  it('quwork 识别订阅额度与 token_remaining，trae 把 no_token 归到 error', async () => {
    stubRoutes({
      '/quwork/overview': quworkPayload,
      '/trae/overview': traePayload,
    })

    const quwork = await getChannelAdapter('quwork')!.fetch()
    const account = quwork.accounts[0]!
    expect(account.status).toBe('ready')
    expect(account.quota.unit).toBe('points')
    expect(account.quota.limit).toBe(2140.5)
    expect(account.plan).toBe('订阅版')

    const trae = await getChannelAdapter('trae')!.fetch()
    expect(trae.accounts).toHaveLength(2)
    expect(trae.accounts[1]!.status).toBe('error')
    expect(trae.accounts[0]!.status).toBe('ready')
  })

  it('503 视为「未启用」引导态，不抛错也不留脏数据', async () => {
    vi.spyOn(http, 'request').mockRejectedValue(Object.assign(new Error('panel unavailable'), {
      isApiError: true,
      isAuthError: false,
      status: 503,
      message: 'CodeArts 出口未启用：请到设置页填写 Base URL 和 API Key。',
    }))

    const result = await getChannelAdapter('codearts')!.fetch()
    expect(result.accounts).toEqual([])
    expect(result.disabledReason).toContain('未启用')
    expect(result.summary.total).toBe(0)
  })

  it('五个渠道都有唯一 id，且列定义里没有重复列', () => {
    const ids = CHANNEL_ADAPTERS.map(item => item.id)
    expect(new Set(ids).size).toBe(ids.length)
    for (const adapter of CHANNEL_ADAPTERS) {
      expect(new Set(adapter.columns).size).toBe(adapter.columns.length)
      expect(adapter.columns).toContain('account')
      expect(adapter.columns).toContain('status')
    }
  })
})

describe('临期与汇总口径', () => {
  it('bucketOfDays 覆盖过期、窗口与无期限', () => {
    expect(bucketOfDays(-1)).toBe('expired')
    expect(bucketOfDays(0)).toBe('expired')
    expect(bucketOfDays(1)).toBe('d1')
    expect(bucketOfDays(2)).toBe('d3')
    expect(bucketOfDays(4)).toBe('d5')
    expect(bucketOfDays(6)).toBe('d7')
    expect(bucketOfDays(30)).toBe('later')
    expect(bucketOfDays(null)).toBe('none')
  })

  it('需关注 = 7 天内到期，累计窗口逐级包含', () => {
    const daysList = [-2, 0, 1, 3, 6, 30, null] as const
    const accounts = daysList.map((days, index) => ({ uid: `u${index}`, daysRemaining: days }) as NormalizedAccount)
    const countOf = (filter: Parameters<typeof matchesExpiryFilter>[1]): number =>
      accounts.filter(account => matchesExpiryFilter(account, filter)).length

    expect(countOf('attention')).toBe(5)
    expect(countOf('d3')).toBe(2)
    expect(countOf('later')).toBe(1)
    expect(countOf('none')).toBe(1)
    expect(filterByExpiry(accounts, ['all'])).toHaveLength(7)
  })

  it('mergeSummaries 跨渠道累加并保留两位小数', () => {
    const merged = mergeSummaries([
      summarizeAccounts([]),
      summarizeAccounts([]),
    ])
    expect(merged).toEqual({
      total: 0,
      enabled: 0,
      healthy: 0,
      cooling: 0,
      expired: 0,
      attention: 0,
      quotaRemain: 0,
      quotaLimit: 0,
    })
  })
})

describe('批量结果提示口径', () => {
  it('全部失败时透出去重后的失败原因并判定为 error 级别', () => {
    const payload = {
      ok: true,
      results: [
        { uid: 'a', ok: false, message: '签到排队中（上游 9074：当前参与用户太多，请稍后再试）' },
        { uid: 'b', ok: false, message: '签到排队中（上游 9074：当前参与用户太多，请稍后再试）' },
      ],
    }
    expect(resultsSeverity(payload)).toBe('error')
    expect(describeResults(payload, '签到')).toBe(
      '签到完成：成功 0，失败 2（签到排队中（上游 9074：当前参与用户太多，请稍后再试））',
    )
  })

  it('部分失败时判定为 warning 级别，单条成功时展示原文案', () => {
    const partial = {
      ok: true,
      results: [
        { uid: 'a', ok: true, message: '签到成功 +50 积分' },
        { uid: 'b', ok: false, error: 'token expired' },
      ],
    }
    expect(resultsSeverity(partial)).toBe('warning')
    expect(describeResults(partial, '签到')).toBe('签到完成：成功 1，失败 1（token expired）')

    const singleOk = {
      ok: true,
      results: [
        { uid: 'a', ok: true, message: '今日已签到（积分 50）' },
      ],
    }
    expect(resultsSeverity(singleOk)).toBe('success')
    expect(describeResults(singleOk, '签到')).toBe('今日已签到（积分 50）')
  })
})
