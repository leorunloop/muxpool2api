import { mount } from '@vue/test-utils'
import { describe, expect, it } from 'vitest'
import RealmTabs from '@/components/overview/realm-tabs.vue'
import RecentRequests from '@/components/overview/recent-requests.vue'
import { buildCurrentModel, buildRealmViews } from '@/features/overview/model'
import {
  AUTO_POOL_DEFAULTS,
  autoPoolErrors,
  autoPoolFormFrom,
  autoPoolSignature,
  buildAutoPoolPatch,
  normalizeAutoPoolSettings,
} from '@/features/settings/autoPool'

describe('settings/autoPool', () => {
  it('normalizeAutoPoolSettings 容错解析并回退默认值', () => {
    const fallback = normalizeAutoPoolSettings(undefined)
    expect(fallback).toEqual({
      enabled: AUTO_POOL_DEFAULTS.enabled,
      stickyTtlSeconds: 900,
      maxFailovers: 3,
      excludeRealms: [],
    })
    expect(fallback.enabled).toBe(true)

    const parsed = normalizeAutoPoolSettings({
      enabled: false,
      sticky_ttl_seconds: '120',
      max_failovers: 5,
      exclude_realms: ['CN', ' quwork ', 'cn', 'unknown', 42],
    })
    expect(parsed).toEqual({
      enabled: false,
      stickyTtlSeconds: 120,
      maxFailovers: 5,
      excludeRealms: ['cn', 'quwork'],
    })
  })

  it('autoPoolErrors 校验 sticky_ttl_seconds 30–86400 与 max_failovers 1–8', () => {
    const base = autoPoolFormFrom(normalizeAutoPoolSettings({}))
    expect(autoPoolErrors(base)).toEqual({})

    expect(autoPoolErrors({ ...base, stickyTtlSeconds: '29' }).sticky_ttl_seconds).toBeTruthy()
    expect(autoPoolErrors({ ...base, stickyTtlSeconds: '86401' }).sticky_ttl_seconds).toBeTruthy()
    expect(autoPoolErrors({ ...base, stickyTtlSeconds: '12.5' }).sticky_ttl_seconds).toBeTruthy()
    expect(autoPoolErrors({ ...base, stickyTtlSeconds: '' }).sticky_ttl_seconds).toBeTruthy()

    expect(autoPoolErrors({ ...base, maxFailovers: '0' }).max_failovers).toBeTruthy()
    expect(autoPoolErrors({ ...base, maxFailovers: '9' }).max_failovers).toBeTruthy()
    expect(autoPoolErrors({ ...base, maxFailovers: '8' })).toEqual({})
  })

  it('buildAutoPoolPatch 输出整段四字段且排除通道去重排序', () => {
    const patch = buildAutoPoolPatch({
      enabled: false,
      stickyTtlSeconds: '300',
      maxFailovers: '4',
      excludeRealms: ['trae', 'cn', 'trae'],
    })
    expect(patch).toEqual({
      enabled: false,
      sticky_ttl_seconds: 300,
      max_failovers: 4,
      exclude_realms: ['cn', 'trae'],
    })
  })

  it('autoPoolSignature 与勾选顺序无关', () => {
    const a = autoPoolFormFrom(normalizeAutoPoolSettings({
      exclude_realms: ['cn', 'trae'],
    }))
    const b = {
      ...a,
      excludeRealms: [...a.excludeRealms].reverse(),
    }
    expect(autoPoolSignature(a)).toBe(autoPoolSignature(b))
    expect(autoPoolSignature(a)).not.toBe(autoPoolSignature({ ...a, enabled: !a.enabled }))
  })
})

describe('overview/auto 虚拟出口', () => {
  it('options 含 auto 时生成全局自动视图并排在首位', () => {
    const views = buildRealmViews({
      options: ['auto', 'cn', 'intl'],
      accounts: {
        accounts: [
          { uid: '1', realm: 'cn', enabled: true },
        ],
      },
      health: {},
    })
    const auto = views.find(v => v.id === 'auto')
    expect(auto).toBeTruthy()
    expect(auto?.kind).toBe('auto')
    expect(auto?.label).toBe('全局自动（临期优先）')
    expect(auto?.short).toBe('全局自动')
    expect(auto?.configured).toBe(true)
    expect(auto?.tone).toBe('online')
    expect(views[0]?.id).toBe('auto')
  })

  it('没有任何启用账号时 auto 视图为 offline', () => {
    const views = buildRealmViews({
      options: ['auto'],
      accounts: { accounts: [] },
      health: {},
    })
    expect(views[0]?.id).toBe('auto')
    expect(views[0]?.configured).toBe(false)
    expect(views[0]?.tone).toBe('offline')
  })

  it('buildCurrentModel 在 auto 出口下汇总账号并返回全局自动标签', () => {
    const model = buildCurrentModel({
      realm: 'auto',
      accounts: {
        accounts: [
          {
            uid: '1',
            realm: 'cn',
            enabled: true,
            credits: { remain: 10, size: 100 },
          },
          {
            uid: '2',
            realm: 'intl',
            enabled: true,
            credits: { remain: 20, size: 200 },
          },
        ],
      },
      health: {
        codearts: { configured: true, ok: true, accounts: 3 },
      },
      usage: { requests: 4 },
      perf: { success_rate_pct: 100, sampled: 4 },
      keyCount: 1,
    })
    expect(model.label).toBe('全局自动（临期优先）')
    expect(model.accounts).toBeGreaterThanOrEqual(2)
    expect(model.credits).toBe(30)
    expect(model.creditsTotal).toBe(300)
  })

  it('realmTabs 渲染 auto 选项并高亮当前出口', async () => {
    const views = buildRealmViews({
      options: ['auto', 'cn'],
      accounts: {
        accounts: [
          { uid: '1', realm: 'cn', enabled: true },
        ],
      },
      health: {},
    })
    const wrapper = mount(RealmTabs, {
      props: { views, active: 'auto' },
    })
    const buttons = wrapper.findAll('button')
    expect(buttons.length).toBe(2)
    expect(wrapper.text()).toContain('全局自动')
    expect(buttons[0]?.classes().join(' ')).toMatch(/active|is-active|on/)
    await buttons[1]!.trigger('click')
    expect(wrapper.emitted('select')?.[0]).toEqual(['cn'])
  })

  it('最近请求只显示账号名，不再附带通道徽标', () => {
    const wrapper = mount(RecentRequests, {
      props: {
        rows: [
          {
            at: 1765450000,
            iso: '2026-12-11T14:23:30+08:00',
            model: 'deepseek-v4.1-flash',
            outcome: 'completed',
            account: 'ca-1',
            realm: 'codearts',
          },
        ],
        total: 1,
        page: 1,
        totalPages: 1,
        limit: 20,
        realmLabel: '全局自动（临期优先）',
        source: '/tmp/usage.jsonl',
      },
    })
    expect(wrapper.text()).toContain('ca-1')
    expect(wrapper.html()).not.toContain('实际命中通道')
    expect(wrapper.html()).not.toContain('>CA<')
  })
})
