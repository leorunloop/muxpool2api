import { mount } from '@vue/test-utils'
import { describe, expect, it } from 'vitest'
import UsagePerfPanel from '@/components/usage/usage-perf-panel/index.vue'
import { grantStatusLabel, normalizeGrants, normalizePerf, normalizeRemaining, remainingPercent } from '@/features/usage/normalize'

const PERF_RAW = {
  sampled: 12,
  sample_from: 1,
  sample_capped: true,
  success: 9,
  errors: 2,
  client_aborted: 1,
  success_rate_pct: 90,
  ttft_ms: {
    avg: 120,
    p50: 100,
    p90: 260,
    p99: 400,
    max: 500,
    samples: 12,
  },
  generation_ms: {
    avg: 800,
    p50: 700,
    p90: 1500,
    p99: 2000,
    max: 2500,
    samples: 12,
  },
  wall_ms: {
    avg: 900,
    p50: 800,
    p90: 1600,
    p99: 2100,
    max: 2600,
    samples: 12,
  },
  tokens_per_sec: { avg: 42.5, p50: 40, samples: 12 },
  cache_hit_pct: { avg: 30, samples: 12 },
  by_model: {
    'gpt-5': { requests: 8, errors: 1 },
    'claude': { requests: 4, errors: 1 },
  },
}

const REMAINING_RAW = {
  window_seconds: 18000,
  generated_iso: '2026-12-14 11:00',
  activity_floor: 2,
  rows: [
    {
      uid: 'u1',
      nickname: 'A',
      realm: 'cn',
      model: 'm',
      used: 9500,
      budget: 10000,
      samples: 3,
      cooling: true,
      estimated: false,
    },
    {
      uid: 'u2',
      nickname: 'B',
      realm: 'en',
      model: 'm',
      used: 100,
      budget: 10000,
      samples: 0,
      estimated: true,
    },
    {
      uid: 'u3',
      nickname: 'C',
      realm: 'en',
      model: 'm',
      used: 0,
      budget: 0,
      samples: 0,
    },
  ],
}

describe('usagePerf 归一化', () => {
  it('by_model 转数组并按请求数排序，采样上限透传', () => {
    const perf = normalizePerf(PERF_RAW)
    expect(perf.sampled).toBe(12)
    expect(perf.sampleCapped).toBe(true)
    expect(perf.byModel.map(row => row.model)).toEqual(['gpt-5', 'claude'])
    expect(perf.byModel[0]?.requests).toBe(8)
    expect(perf.ttft?.p90).toBe(260)
    expect(perf.successRatePct).toBe(90)
  })

  it('缺 success_rate 时用 success/errors 兜底', () => {
    const perf = normalizePerf({ ...PERF_RAW, success_rate_pct: undefined })
    expect(perf.successRatePct).toBeCloseTo(81.8, 1)
  })
})

describe('usageRemaining 归一化', () => {
  it('ratio 与预算异常都归一，冷却与估算保留', () => {
    const rows = normalizeRemaining(REMAINING_RAW)
    expect(rows).toHaveLength(3)
    expect(rows[0]?.remaining).toBe(500)
    expect(rows[0]?.cooling).toBe(true)
    expect(rows[1]?.estimated).toBe(true)
    expect(remainingPercent(rows[0]!)).toBe(5)
    expect(remainingPercent(rows[2]!)).toBeNull()
  })
})

describe('积分发放归一化', () => {
  it('状态标签与汇总字段', () => {
    expect(grantStatusLabel('available')).toBe('可用')
    expect(grantStatusLabel('used_up')).toBe('已用完')
    const snapshot = normalizeGrants({
      ok: true,
      generated_iso: '2026-12-14 11:00',
      fetched_iso: '2026-12-14 10:58',
      rows: [
        {
          uid: 'u1',
          name: '基础包',
          size: 100,
          remain: 40,
          used: 60,
          status: 'active',
          days_left: 12,
        },
      ],
      summary: {
        count: 1,
        size: 100,
        remain: 40,
        used: 60,
        accounts: 1,
      },
    })
    expect(snapshot.summary.remain).toBe(40)
    expect(snapshot.rows[0]?.daysLeft).toBe(12)
    expect(snapshot.rows[0]?.status).toBe('active')
  })
})

describe('usagePerfPanel 渲染', () => {
  it('展示概览、按模型表与剩余额度分档', () => {
    const wrapper = mount(UsagePerfPanel, {
      props: {
        perf: normalizePerf(PERF_RAW),
        remaining: normalizeRemaining(REMAINING_RAW),
        loading: false,
        remainingLoading: false,
        error: null,
        remainingError: null,
      },
    })
    const text = wrapper.text()
    expect(text).toContain('采样')
    expect(text).toContain('90.0%')
    expect(text).toContain('gpt-5')
    expect(text).toContain('42.5')
    expect(text).toContain('冷却中')
    const bars = wrapper.findAll('.ux-perf-bar')
    expect(bars.length).toBeGreaterThanOrEqual(2)
    expect(wrapper.html()).toContain('is-danger')
  })

  it('无数据时给出重试入口', async () => {
    const wrapper = mount(UsagePerfPanel, {
      props: {
        perf: null,
        remaining: [],
        loading: false,
        remainingLoading: false,
        error: 'boom',
        remainingError: null,
      },
    })
    expect(wrapper.text()).toContain('boom')
    await wrapper.find('button').trigger('click')
    expect(wrapper.emitted('retry')).toHaveLength(1)
  })
})
