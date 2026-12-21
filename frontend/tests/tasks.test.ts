import { describe, expect, it } from 'vitest'
import { normalizeProxySlots, normalizeScheduler, normalizeTasks, toTimestamp } from '@/features/tasks/normalize'
import { proxySlotSchema } from '@/features/tasks/schema'

describe('tasks normalize', () => {
  it('调度器状态兼容状态包裹与秒级时间', () => {
    const status = normalizeScheduler({
      status: { enabled: true, running: false, last_run_time: 1_700_000_000 },
    })
    expect(status.enabled).toBe(true)
    expect(status.lastRun).toBe(1_700_000_000_000)
    expect(normalizeScheduler(null).enabled).toBe(false)
  })

  it('0 时间戳表示尚未执行，归一化为 null', () => {
    expect(toTimestamp(0)).toBeNull()
    expect(toTimestamp(1_700_000_000)).toBe(1_700_000_000_000)
  })

  it('任务行缺字段时兜底且保留 id', () => {
    const rows = normalizeTasks({
      tasks: [
        { id: 'checkin', enabled: false, cron: '0 6 * * *' },
        {},
      ],
    })
    expect(rows[0]!.label).toBe('自动签到')
    expect(rows[0]!.enabled).toBe(false)
    expect(rows[1]!.id).toBe('task-1')
  })

  it('槽位归一化绑定数与连通性', () => {
    const slots = normalizeProxySlots({
      slots: [
        {
          id: 's1',
          name: 'hk',
          url: 'http://127.0.0.1:7890',
          bound: 2,
          connected: true,
        },
      ],
    })
    expect(slots[0]!.bound).toBe(2)
    expect(slots[0]!.connected).toBe(true)
    expect(normalizeProxySlots(undefined)).toHaveLength(0)
  })

  it('槽位表单校验 http/socks5 与空 url 直连', () => {
    expect(proxySlotSchema.safeParse({ name: 'hk', url: '', enabled: true }).success).toBe(true)
    expect(proxySlotSchema.safeParse({ name: 'hk', url: 'socks5://127.0.0.1:1080', enabled: true }).success).toBe(true)
    expect(proxySlotSchema.safeParse({ name: '', url: '', enabled: true }).success).toBe(false)
    expect(proxySlotSchema.safeParse({ name: 'x', url: 'ftp://x', enabled: true }).success).toBe(false)
  })
})
