import { mount } from '@vue/test-utils'
import { describe, expect, it } from 'vitest'
import GrowthBanner from '@/components/tasks/growth-banner/index.vue'
import IntlDailyPanel from '@/components/tasks/intl-daily-panel/index.vue'
import TaskTable from '@/components/tasks/task-table/index.vue'
import { normalizeIntlDailyChatAccounts, normalizeTaskRow, normalizeTasksSnapshot, pendingDailyChatUids } from '@/features/tasks/normalize'
import { dayjs } from '@/lib/format'

const NOW = dayjs('2026-12-14 11:00').valueOf()

describe('成长任务归一化', () => {
  it('completed 且未领取的任务可领取，已领取不可再领', () => {
    const claimable = normalizeTaskRow({
      code: 'daily_login',
      name: '每日登录',
      status: 'completed',
      current: 1,
      target: 1,
      reward_credit: 5,
    }, 0)
    expect(claimable.claimable).toBe(true)
    expect(claimable.rewardCredit).toBe(5)

    const claimed = normalizeTaskRow({ code: 'daily_login', name: '每日登录', status: 'claimed' }, 1)
    expect(claimed.claimable).toBe(false)
  })

  it('快照带成长汇总与账号下拉选项', () => {
    const snapshot = normalizeTasksSnapshot({
      tasks: [
        {
          code: 'a',
          name: '签到',
          status: 'completed',
          reward_credit: 2,
        },
      ],
      summary: {
        energy: 120,
        streak_days: 6,
        makeup_cards: 1,
        lottery_chances: 2,
        travel: { state: 'arrived' },
        tier_statuses: { '7d': 'claimed', '14d': 'locked', '28d': 'ready' },
      },
      account: { uid: 'u1', nickname: '账号一' },
      accounts: [
        { uid: 'u1', nickname: '账号一' },
      ],
    })
    expect(snapshot.summary.energy).toBe(120)
    expect(snapshot.summary.travelState).toBe('arrived')
    expect(snapshot.accountUid).toBe('u1')
    expect(snapshot.accounts[0]?.uid).toBe('u1')
    expect(snapshot.tasks[0]?.claimable).toBe(true)
  })
})

describe('国际每日打卡归一化', () => {
  it('当天已打为 done，昨天为 pending，关闭任务的为 disabled', () => {
    const rows = normalizeIntlDailyChatAccounts({
      accounts: [
        {
          uid: 'a',
          nickname: 'A',
          realm: 'intl',
          tasks_enabled: true,
          last_daily_chat: dayjs(NOW).add(1, 'hour').valueOf(),
        },
        {
          uid: 'b',
          nickname: 'B',
          realm: 'intl',
          tasks_enabled: true,
          last_daily_chat: dayjs(NOW).subtract(1, 'day').valueOf(),
        },
        {
          uid: 'c',
          nickname: 'C',
          realm: 'intl',
          tasks_enabled: false,
          last_daily_chat: null,
        },
      ],
    }, NOW)
    expect(rows.map(row => row.status)).toEqual(['done', 'pending', 'disabled'])
    expect(pendingDailyChatUids(rows)).toEqual(['b'])
  })
})

describe('taskTable 领取动作', () => {
  it('可领取任务渲染领取按钮并 emit claim', async () => {
    const row = normalizeTaskRow({
      code: 'growth_1',
      name: '成长任务',
      status: 'completed',
      current: 3,
      target: 3,
      reward_credit: 5,
      reward_energy: 10,
    }, 0)
    const wrapper = mount(TaskTable, {
      props: {
        rows: [row],
        loading: false,
        error: null,
        isLocked: () => false,
      },
    })
    expect(wrapper.text()).toContain('3 / 3')
    expect(wrapper.text()).toContain('5 积分')
    const claim = wrapper.findAll('button').find(item => item.text() === '领取')
    expect(claim).toBeTruthy()
    await claim!.trigger('click')
    expect(wrapper.emitted('claim')?.[0]?.[0]).toMatchObject({ code: 'growth_1' })
  })
})

describe('growthBanner 渲染', () => {
  it('展示能量、连签与三档状态，旅行按钮按状态禁用', () => {
    const wrapper = mount(GrowthBanner, {
      props: {
        growth: {
          energy: 88,
          streakDays: 9,
          makeupCards: 1,
          tierStatuses: { '7d': 'claimed', '14d': 'ready', '28d': 'locked' },
          travelState: 'traveling',
          lotteryChances: 1,
        },
        busy: false,
      },
    })
    const text = wrapper.text()
    expect(text).toContain('88')
    expect(text).toContain('9')
    expect(text).toContain('猫猫正在旅行')
    const travel = wrapper.findAll('button').find(item => item.text().includes('猫猫旅行'))
    expect(travel?.attributes('disabled')).toBeDefined()
  })

  it('猫猫在家（idle）可派出旅行，无抽奖次数也可点连签福利', async () => {
    const wrapper = mount(GrowthBanner, {
      props: {
        growth: {
          energy: 10,
          streakDays: 7,
          makeupCards: 0,
          tierStatuses: { '7d': 'ready', '14d': 'locked', '28d': 'locked' },
          travelState: 'idle',
          lotteryChances: 0,
        },
        busy: false,
      },
    })
    const travel = wrapper.findAll('button').find(item => item.text().includes('猫猫旅行'))
    const streak = wrapper.findAll('button').find(item => item.text().includes('连签'))
    expect(travel?.attributes('disabled')).toBeUndefined()
    expect(streak?.attributes('disabled')).toBeUndefined()
    await travel!.trigger('click')
    await streak!.trigger('click')
    expect(wrapper.emitted('travel')).toHaveLength(1)
    expect(wrapper.emitted('streakBonus')).toHaveLength(1)
  })
})

describe('intlDailyPanel 渲染与交互', () => {
  it('按状态展示账号并触发单号打卡', async () => {
    const accounts = normalizeIntlDailyChatAccounts({
      accounts: [
        {
          uid: 'a',
          nickname: 'A',
          realm: 'intl',
          tasks_enabled: true,
          last_daily_chat: dayjs(NOW).valueOf(),
        },
        {
          uid: 'b',
          nickname: 'B',
          realm: 'intl',
          tasks_enabled: true,
          last_daily_chat: null,
        },
      ],
    }, NOW)
    const wrapper = mount(IntlDailyPanel, {
      props: {
        accounts,
        loading: false,
        error: null,
        busyUids: [],
        runningAll: false,
      },
    })
    expect(wrapper.text()).toContain('今日已打')
    expect(wrapper.text()).toContain('待打卡')
    const runB = wrapper.findAll('button').find(item => item.attributes('aria-label') === '打卡 B')
    await runB!.trigger('click')
    expect(wrapper.emitted('runOne')?.[0]?.[0]).toMatchObject({ uid: 'b' })
    const all = wrapper.findAll('button').find(item => item.text() === '一键打卡')
    await all!.trigger('click')
    expect(wrapper.emitted('runAll')).toHaveLength(1)
  })
})
