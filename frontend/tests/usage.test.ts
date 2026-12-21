import { describe, expect, it } from 'vitest'
import { toCsv, toJson } from '@/features/usage/export'
import { formatCost, formatCredit, normalizeAnalytics, normalizeBreakdown, normalizeRecent, normalizeRecentRow, normalizeSummary, normalizeTimeseries } from '@/features/usage/normalize'

describe('usage normalize', () => {
  it('cost_cny 为 null 时必须保持未定价，而不是 0', () => {
    const summary = normalizeSummary({ requests: 3, total_tokens: 120, cost_cny: null })
    expect(summary.costCny).toBeNull()
    expect(formatCost(summary.costCny)).toBe('未定价')
    expect(formatCost(0)).toBe('¥0.0000')
  })

  it('兼容 summary.window 包裹与缺失字段兜底', () => {
    const parsed = normalizeAnalytics({
      summary: {
        window: {
          requests: 5,
          prompt_tokens: 10,
          completion_tokens: 20,
          total_tokens: 30,
          cost_cny: 0.12,
        },
        accounts: [],
        models: [],
      },
      accounts: [1, 2],
      models: [1],
    })
    expect(parsed.summary.requests).toBe(5)
    expect(parsed.summary.totalTokens).toBe(30)
    expect(parsed.summary.costCny).toBeCloseTo(0.12)
    expect(parsed.accounts).toHaveLength(2)
    expect(normalizeSummary(null).requests).toBe(0)
  })

  it('时间序列毫秒归一并按时间升序', () => {
    const points = normalizeTimeseries({
      series: [
        {
          at: 1_700_000_060,
          requests: 2,
          total_tokens: 20,
          cost_cny: null,
        },
        {
          at: 1_700_000_000_000,
          requests: 1,
          total_tokens: 10,
          cost_cny: 0.01,
        },
      ],
    })
    expect(points).toHaveLength(2)
    expect(points[0]!.at).toBe(1_700_000_000)
    expect(points[1]!.costCny).toBeNull()
  })

  it('请求明细空数据与未定价行', () => {
    expect(normalizeRecent(null).rows).toHaveLength(0)
    const parsed = normalizeRecent({
      rows: [
        {
          id: 'r1',
          at: 1_700_000_000,
          model: 'm1',
          outcome: 'ok',
          total_tokens: 9,
          cost_cny: null,
        },
      ],
      total: 1,
    })
    expect(parsed.total).toBe(1)
    expect(parsed.rows[0]!.costCny).toBeNull()
  })

  it('cSV/JSON 导出保留未定价文案', () => {
    const rows = normalizeRecent({
      rows: [
        { id: 'r1', model: 'm1', cost_cny: null },
      ],
    }).rows
    expect(toCsv(rows)).toContain('未定价')
    expect(toJson(rows)).toContain('未定价')
  })

  it('明细毫秒时间戳归一为秒，空值保持 null', () => {
    const row = normalizeRecentRow({ id: 'r1', at: 1_700_000_000_000, model: 'm1' })
    expect(row?.at).toBe(1_700_000_000)
    expect(normalizeRecentRow({ id: 'r2', at: 0 })?.at).toBeNull()
    expect(normalizeRecentRow({ id: 'r3' })?.at).toBeNull()
  })

  it('credit_source=estimated 时标记为估算值，其余来源不算估算', () => {
    expect(normalizeRecentRow({ id: 'e1', credit: 0.5, credit_source: 'estimated' })?.creditEstimated).toBe(true)
    expect(normalizeRecentRow({ id: 'u1', credit: 0.5, credit_source: 'upstream' })?.creditEstimated).toBe(false)
    expect(normalizeRecentRow({ id: 'n1', credit: 0 })?.creditEstimated).toBe(false)
  })

  it('分布数组按常见字段名归一，并在缺计数时用数组长度兜底', () => {
    const parsed = normalizeAnalytics({
      summary: { requests: 4, total_tokens: 40, cost_cny: null },
      models: [
        {
          model: 'claude-sonnet-4-6',
          request_count: 3,
          total_tokens: 30,
          cost_cny: null,
        },
        {
          name: 'gpt-5.2',
          count: 1,
          tokens: 10,
          cost_cny: 0.02,
        },
      ],
      accounts: [
        { uid: 'acc_186', requests: 4, tokens: 40 },
      ],
    })
    expect(parsed.summary.models).toBe(2)
    expect(parsed.summary.accounts).toBe(1)
    expect(parsed.models[0]).toEqual({
      name: 'claude-sonnet-4-6',
      requests: 3,
      tokens: 30,
      credit: 0,
      costCny: null,
    })
    expect(parsed.models[1]?.costCny).toBeCloseTo(0.02)
    expect(parsed.accounts[0]?.name).toBe('acc_186')
    expect(normalizeBreakdown(null)).toEqual([])
  })

  it('归一化并格式化汇总/分布/时间序列/明细中的积分消耗', () => {
    const analytics = normalizeAnalytics({
      summary: {
        window: {
          requests: 4,
          prompt_tokens: 100,
          cached_tokens: 95,
          total_tokens: 120,
          credit: 12.345,
          cost_cny: null,
        },
      },
      models: [
        {
          model: 'deepseek-v4.1-flash',
          window: { requests: 4, total_tokens: 120, credit: 12.345 },
        },
      ],
      accounts: [
        {
          nickname: '号1',
          window: { requests: 4, total_tokens: 120, credit: 12.345 },
        },
      ],
    })
    expect(analytics.summary.credit).toBeCloseTo(12.345)
    expect(analytics.summary.cachedTokens).toBe(95)
    expect(analytics.models[0]?.credit).toBeCloseTo(12.345)
    expect(analytics.accounts[0]?.credit).toBeCloseTo(12.345)

    const points = normalizeTimeseries({
      series: [
        {
          at: 1_700_000_000,
          requests: 2,
          total_tokens: 50,
          credit: 3.5,
        },
      ],
    })
    expect(points[0]?.credit).toBeCloseTo(3.5)

    const recent = normalizeRecent({
      rows: [
        {
          id: 'r1',
          model: 'm1',
          total_tokens: 50,
          credit: 1.25,
        },
      ],
    })
    expect(recent.rows[0]?.credit).toBeCloseTo(1.25)
    expect(toCsv(recent.rows)).toContain('积分')
    expect(toCsv(recent.rows)).toContain('1.25')

    expect(formatCredit(0)).toBe('0')
    expect(formatCredit(0, { zeroDash: true })).toBe('—')
    expect(formatCredit(12.345)).toBe('12.35')
  })

  it('后端给出 counts 时优先使用 counts，不被数组长度覆盖', () => {
    const parsed = normalizeAnalytics({
      accounts_count: 9,
      models_count: 7,
      models: [
        { model: 'm1' },
      ],
      accounts: [
        { uid: 'a1' },
      ],
    })
    expect(parsed.summary.models).toBe(7)
    expect(parsed.summary.accounts).toBe(9)
  })
})
