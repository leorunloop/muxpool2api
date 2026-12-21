/**
 * 真后端契约测试：默认跳过，只有 MUXPOOL2API_LIVE=1 时才连本地隔离后端。
 * 用途是验证「前端归一化能吃到后端真实字段」，不是回归测试。
 */
import { describe, expect, it } from 'vitest'
import { normalizeIntlDailyChatAccounts, normalizeTasksSnapshot } from '@/features/tasks/normalize'
import { normalizeGrants, normalizePerf, normalizeRemaining } from '@/features/usage/normalize'

const BASE = process.env.MUXPOOL2API_LIVE_BASE ?? 'http://127.0.0.1:18080'
const TOKEN = process.env.MUXPOOL2API_LIVE_TOKEN ?? ''
const live = process.env.MUXPOOL2API_LIVE === '1'

async function get(path: string): Promise<unknown> {
  const response = await fetch(`${BASE}${path}`, {
    headers: TOKEN
      ? { 'X-Panel-Token': TOKEN }
      : {},
  })
  expect(response.ok, `${path} -> ${response.status}`).toBe(true)
  return response.json()
}

describe.skipIf(!live)('真后端契约', () => {
  it('/usage/perf 能归一', async () => {
    const perf = normalizePerf(await get('/usage/perf?range=today'))
    expect(perf.sampled).toBeGreaterThanOrEqual(0)
    expect(Array.isArray(perf.byModel)).toBe(true)
  })

  it('/usage/remaining 能归一', async () => {
    const rows = normalizeRemaining(await get('/usage/remaining'))
    expect(Array.isArray(rows)).toBe(true)
  })

  it('/accounts/credits/grants 能归一', async () => {
    const snapshot = normalizeGrants(await get('/accounts/credits/grants'))
    expect(snapshot.summary.count).toBeGreaterThanOrEqual(0)
  })

  it('/tasks 快照能归一', async () => {
    const snapshot = normalizeTasksSnapshot(await get('/tasks'))
    expect(Array.isArray(snapshot.tasks)).toBe(true)
    expect(typeof snapshot.summary.energy).toBe('number')
  })

  it('/accounts?realm=intl 能算每日打卡状态', async () => {
    const rows = normalizeIntlDailyChatAccounts(await get('/accounts?realm=intl'))
    expect(Array.isArray(rows)).toBe(true)
  })
})
