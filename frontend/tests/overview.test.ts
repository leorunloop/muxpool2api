import type { CurrentModel } from '@/features/overview/model'
import type { RecentRow } from '@/features/overview/types'
import { mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { beforeEach, describe, expect, it } from 'vitest'
import { ref } from 'vue'
import MetricGrid from '@/components/overview/metric-grid.vue'
import RecentRequests from '@/components/overview/recent-requests.vue'
import { buildCurrentModel, buildRealmViews } from '@/features/overview/model'
import { useTopbarStore } from '@/stores/topbar'

describe('overview/model', () => {
  it('buildRealmViews 正确识别第三方渠道 ok/configured 状态并按已配置优先排序', () => {
    const views = buildRealmViews({
      options: [
        'intl',
        'cn',
        'codearts',
        'quwork',
        'trae',
      ],
      accounts: {
        accounts: [
          { uid: '1', realm: 'cn', enabled: true },
          {
            uid: '2',
            realm: 'intl',
            enabled: true,
            dailyLimitBlocked: true,
          },
        ],
      },
      health: {
        codearts: { configured: true, ok: true },
        quwork: { configured: true, ok: false },
        trae: { configured: false },
      },
    })

    const byId = Object.fromEntries(views.map(v => [v.id, v]))
    expect(byId.cn?.tone).toBe('online')
    expect(byId.intl?.tone).toBe('partial')
    expect(byId.codearts?.tone).toBe('online')
    expect(byId.codearts?.configured).toBe(true)
    expect(byId.quwork?.tone).toBe('partial')
    expect(byId.trae?.tone).toBe('offline')
    expect(views.map(v => v.id)).toEqual([
      'cn',
      'codearts',
      'quwork',
      'trae',
      'intl',
    ])
  })

  it('buildCurrentModel 优先读取第三方渠道 channel.stats 且保留真实 0% 成功率', () => {
    const model = buildCurrentModel({
      realm: 'codearts',
      health: {
        codearts: { configured: true, ok: true },
      },
      channel: {
        online: true,
        stats: {
          total: 5,
          healthy: 3,
          credits: 120.5,
          credits_total: 500,
        },
      },
      usage: { requests: 10, credit: 12.34, log_file: '/tmp/usage.jsonl' },
      perf: { success_rate_pct: 0, sampled: 10 },
      keyCount: 2,
    })

    expect(model.accounts).toBe(3)
    expect(model.accountsTotal).toBe(5)
    expect(model.credits).toBe(120.5)
    expect(model.creditsTotal).toBe(500)
    expect(model.hasSuccessRate).toBe(true)
    expect(model.successRate).toBe(0)
  })

  it('无采样请求时 hasSuccessRate 为 false', () => {
    const model = buildCurrentModel({
      realm: 'cn',
      usage: { requests: 0 },
      perf: { success_rate_pct: 0, sampled: 0 },
    })
    expect(model.hasSuccessRate).toBe(false)
  })
})

describe('overview/MetricGrid', () => {
  function makeModel(overrides: Partial<CurrentModel> = {}): CurrentModel {
    return {
      realm: 'cn',
      label: '国内版',
      short: '国内',
      domain: 'copilot.tencent.com',
      kind: 'workbuddy',
      unit: '积分',
      isWorkbuddy: true,
      credits: 5000,
      creditsTotal: 10000,
      accounts: 2,
      accountsTotal: 3,
      requests: 42,
      callCredit: 12.34,
      successRate: 0,
      hasSuccessRate: true,
      sampled: 0,
      keys: 1,
      source: '',
      ...overrides,
    }
  }

  it('积分消耗小数位按 callCredit 计算，且 0.0% 成功率正常展示', () => {
    const wrapper = mount(MetricGrid, {
      props: {
        model: makeModel({
          credits: 5000,
          callCredit: 12.34,
          successRate: 0,
          hasSuccessRate: true,
        }),
      },
    })
    expect(wrapper.text()).toContain('12.34')
    expect(wrapper.text()).toContain('0.0%')
  })

  it('无采样时成功率显示 —', () => {
    const wrapper = mount(MetricGrid, {
      props: {
        model: makeModel({ successRate: 0, hasSuccessRate: false }),
      },
    })
    expect(wrapper.text()).not.toContain('0.0%')
    expect(wrapper.text()).toContain('—')
  })
})

describe('overview/RecentRequests', () => {
  const rows: RecentRow[] = [
    {
      at: 1765450000,
      iso: '2026-12-11T14:23:30+08:00',
      model: 'deepseek-v4.1-flash',
      outcome: 'failed',
      stream: false,
      elapsed_ms: 0,
      cache_hit_pct: null as unknown as number,
      credit: null as unknown as number,
      total_tokens: 0,
    },
    {
      at: 1765449900,
      iso: '2026-12-11T14:22:00+08:00',
      model: 'gpt-5',
      outcome: 'completed',
      stream: true,
      elapsed_ms: 1500,
      cache_hit_pct: 0,
      credit: 0,
      total_tokens: 100,
    },
  ]

  it('null 缓存命中率与积分留空，合法的 0 正常渲染为 0.0% 与 0.000', () => {
    const wrapper = mount(RecentRequests, {
      props: {
        rows,
        total: 2,
        page: 1,
        totalPages: 1,
        limit: 20,
        realmLabel: '国内版',
        source: '/tmp/usage.jsonl',
      },
    })
    const trs = wrapper.findAll('tbody tr')
    expect(trs).toHaveLength(2)

    const failedCache = trs[0]!.get('td[data-col="cache"]')
    const failedCredit = trs[0]!.get('td[data-col="credit"]')
    expect(failedCache.text()).toBe('')
    expect(failedCredit.text()).toBe('')
    expect(failedCredit.classes()).not.toContain('text-[var(--emerald)]')

    const okCache = trs[1]!.get('td[data-col="cache"]')
    const okCredit = trs[1]!.get('td[data-col="credit"]')
    expect(okCache.text()).toBe('0.0%')
    expect(okCredit.text()).toBe('0.000')
  })

  it('小额积分保留 4 位小数，避免同页数值被抹平', () => {
    const wrapper = mount(RecentRequests, {
      props: {
        rows: [
          {
            at: 1765450000,
            iso: '',
            model: 'gpt-5',
            outcome: 'completed',
            stream: false,
            elapsed_ms: 100,
            cache_hit_pct: 90,
            credit: 0.0043,
            total_tokens: 10,
          },
          {
            at: 1765449900,
            iso: '',
            model: 'gpt-5',
            outcome: 'completed',
            stream: false,
            elapsed_ms: 100,
            cache_hit_pct: 90,
            credit: 0.0035,
            total_tokens: 10,
          },
        ],
        total: 2,
        page: 1,
        totalPages: 1,
        limit: 20,
        realmLabel: '国内版',
        source: '/tmp/usage.jsonl',
      },
    })
    const credits = wrapper.findAll('td[data-col="credit"]').map(node => node.text())
    expect(credits).toEqual(['0.0043', '0.0035'])
  })

  it('启用当前页筛选时页脚明确展示当前页命中数', async () => {
    const wrapper = mount(RecentRequests, {
      props: {
        rows,
        total: 100,
        page: 1,
        totalPages: 5,
        limit: 20,
        realmLabel: '国内版',
        source: '/tmp/usage.jsonl',
      },
    })
    await wrapper.find('input[type="search"]').setValue('gpt-5')
    expect(wrapper.text()).toContain('当前页命中 1 / 2 条')
  })
})

describe('stores/topbar', () => {
  beforeEach(() => {
    setActivePinia(createPinia())
  })

  it('响应式追踪页面传入的 busy ref', () => {
    const topbar = useTopbarStore()
    const refreshing = ref(false)
    topbar.setActions({
      syncLabel: '实时 · 5s',
      refresh: () => {},
      busy: refreshing,
    })
    expect(topbar.busy).toBe(false)

    refreshing.value = true
    expect(topbar.busy).toBe(true)

    topbar.clearActions()
    expect(topbar.busy).toBe(false)
  })
})
