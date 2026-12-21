/**
 * 真后端联调（默认跳过）：验证 5 渠道适配器对真实 Go 后端（`muxpool2api` 单二进制）响应的归一化，
 * 而不是只对着 fixtures 自证。运行方式：
 *
 *   MUXPOOL2API_DEV_API=http://127.0.0.1:18080 \
 *   MUXPOOL2API_DEV_TOKEN=$(cat /tmp/muxpool2api-dev-token) \
 *   pnpm exec vitest run tests/integrationLive.test.ts
 *
 * 需要 dev 后端 + 合成账号（/tmp/muxpool2api-dev-data/accounts/demo_wb_*.json），
 * 绝不能让本测试指向正式服务的账号池。
 */
import { beforeEach, describe, expect, it } from 'vitest'
import { http } from '@/api/http'
import { setPanelToken } from '@/api/session'
import { getChannelAdapter } from '@/features/accounts/adapters/registry'

const baseUrl = process.env.MUXPOOL2API_DEV_API ?? ''
const token = process.env.MUXPOOL2API_DEV_TOKEN ?? ''
const hasTarget = baseUrl !== '' && token !== ''

beforeEach(() => {
  // 全局 setup 的 beforeEach 会清会话存储，故这里每次重新注入
  if (hasTarget) {
    http.defaults.baseURL = `${baseUrl.replace(/\/$/, '')}/`
    // jsdom 的 XHR 不做真实网络，联调必须切回 node 的 http 适配器
    http.defaults.adapter = 'http'
  }
  if (hasTarget)
    setPanelToken(token)
})

describe.skipIf(!hasTarget)('真后端联调：/accounts', () => {
  it('workBuddy 渠道能归一化 dev 账号池的合成账号', async () => {
    const adapter = getChannelAdapter('workbuddy-cn')
    expect(adapter).toBeTruthy()
    const result = await adapter!.fetch()

    expect(result.enabled).toBe(true)
    const byUid = new Map(result.accounts.map(account => [account.uid, account]))
    const demo = byUid.get('demo_wb_1')
    expect(demo, 'demo_wb_1.json 应被 /accounts 返回').toBeTruthy()
    expect(demo!.nickname).toBe('演示账号 A')
    expect(demo!.status).toBe('ready')
    expect(demo!.quota.remain).toBe(750)
    expect(demo!.quota.limit).toBe(1000)
    expect(demo!.enabled).toBe(true)
    expect(byUid.get('demo_wb_2')?.enabled).toBe(false)

    expect(result.summary.total).toBe(2)
  })

  it('未配置的渠道返回可解释的禁用原因，而不是抛裸错误', async () => {
    const result = await getChannelAdapter('trae')!.fetch()
    expect(result.accounts).toEqual([])
    // 本机 dev 数据目录没有 trae 账号时，后端按空池返回；有账号则正常归一化
    if (result.disabledReason === null)
      expect(result.enabled).toBe(true)
    else
      expect(result.disabledReason.length).toBeGreaterThan(0)
  })
})
