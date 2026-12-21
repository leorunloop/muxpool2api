import { endpoints } from '@/api/endpoints'
import { apiGet, apiPost } from '@/api/http'

export async function fetchTasks(uid?: string): Promise<unknown> {
  return apiGet<unknown>(endpoints.tasks.list, {
    params: uid !== undefined && uid !== ''
      ? { uid }
      : {},
  })
}

export async function fetchScheduler(): Promise<unknown> {
  return apiGet<unknown>(endpoints.tasks.scheduler)
}

export async function runTask(task: string, uid: string): Promise<unknown> {
  return apiPost<unknown>(endpoints.tasks.run, { task, uid })
}

export async function triggerScheduler(): Promise<unknown> {
  return apiPost<unknown>(endpoints.tasks.trigger, {})
}

export async function toggleScheduler(enabled: boolean): Promise<unknown> {
  return apiPost<unknown>(endpoints.tasks.toggle, { enabled })
}

export interface TaskClaimInput {
  uid: string
  code: string
}

/** 领取成长任务奖励：必须带账号 uid 与任务 code（后端要求，缺一即拒）。 */
export async function claimTask(input: TaskClaimInput): Promise<unknown> {
  return apiPost<unknown>(endpoints.tasks.claim, input)
}

/** 猫猫旅行：uid 留空 = 对全部参与任务的国内版账号执行。 */
export async function runCatTravel(uid?: string): Promise<unknown> {
  return apiPost<unknown>(endpoints.tasks.travel, uid !== undefined && uid !== ''
    ? { uid }
    : {})
}

/** 连签档位兑换 + 自动抽奖：uid 留空 = 全量。 */
export async function runStreakBonus(uid?: string): Promise<unknown> {
  return apiPost<unknown>(endpoints.tasks.streakBonus, uid !== undefined && uid !== ''
    ? { uid }
    : {})
}

/** 国际版账号（含 enabled / tasksEnabled / lastDailyChat），每日打卡面板的数据源。 */
export async function fetchIntlDailyChatAccounts(): Promise<unknown> {
  return apiGet<unknown>(endpoints.accounts.list, {
    params: { realm: 'intl' },
  })
}

export interface DailyChatInput {
  uid?: string
  /** 精确名单：空数组表示「一个都不打」，绝不回落到全量。 */
  uids?: string[]
}

/** 桌面通道每日活跃（发一条轻量对话）。 */
export async function runDailyChat(input: DailyChatInput = {}): Promise<unknown> {
  const payload: Record<string, unknown> = {}
  if (input.uid !== undefined && input.uid !== '') {
    payload.uid = input.uid
  }
  else if (Array.isArray(input.uids)) {
    payload.uids = input.uids
  }
  return apiPost<unknown>(endpoints.accounts.dailyChat, payload)
}

/** 网页通道每日活跃：只建网页端会话，只认单号或全量。 */
export async function runDailyChatWeb(uid?: string): Promise<unknown> {
  return apiPost<unknown>(endpoints.accounts.dailyChatWeb, uid !== undefined && uid !== ''
    ? { uid }
    : {})
}

export interface ProxySlotInput {
  id?: string
  name: string
  url: string
  enabled: boolean
}

export async function fetchProxySlots(): Promise<unknown> {
  const payload = await apiGet<unknown>(endpoints.proxy.slots)
  return payload
}

export async function saveProxySlots(slots: ProxySlotInput[]): Promise<unknown> {
  return apiPost<unknown>(endpoints.proxy.save, { slots })
}

export async function testProxySlot(id: string): Promise<unknown> {
  return apiPost<unknown>(endpoints.proxy.test, { id })
}

export interface DiscoveredProxyCandidate {
  url: string
  reachable: boolean
  country?: string
  ip_type?: string
  ip?: string
  latency_ms?: number
  name?: string
}

/** POST /proxy/discover：扫描本机代理端口并返回可连通候选列表。 */
export async function discoverProxySlots(): Promise<DiscoveredProxyCandidate[]> {
  const raw = await apiPost<{ candidates?: unknown[] }>(endpoints.proxy.discover, {})
  const list = Array.isArray(raw?.candidates)
    ? raw.candidates
    : []
  return list
    .map((item) => {
      const record = (item ?? {}) as Record<string, unknown>
      return {
        url: typeof record.url === 'string'
          ? record.url.trim()
          : '',
        reachable: record.reachable === true || record.ok === true,
        country: typeof record.country === 'string'
          ? record.country
          : undefined,
        ip_type: typeof record.ip_type === 'string'
          ? record.ip_type
          : undefined,
        ip: typeof record.ip === 'string'
          ? record.ip
          : undefined,
        latency_ms: typeof record.latency_ms === 'number'
          ? record.latency_ms
          : undefined,
        name: typeof record.name === 'string'
          ? record.name
          : undefined,
      }
    })
    .filter(item => item.url !== '')
}
