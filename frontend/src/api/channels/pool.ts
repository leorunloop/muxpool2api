import type { AxiosRequestConfig } from 'axios'
import { endpoints } from '@/api/endpoints'
import { apiGet, apiPost } from '@/api/http'

/** 各渠道原始池快照：只做「取到数据」，字段解释交给 features/accounts/adapters */
export interface RawPool {
  accounts: unknown[]
  stats: unknown
  health: unknown
  /** overview 里的在线/启用标记 */
  online: unknown
}

function toPool(payload: unknown): RawPool {
  const record = (payload ?? {}) as Record<string, unknown>
  return {
    accounts: Array.isArray(record.accounts)
      ? record.accounts
      : [],
    stats: record.stats ?? null,
    health: record.health ?? null,
    online: record.online ?? null,
  }
}

export async function fetchWorkbuddyAccounts(realm: 'cn' | 'intl' | 'all' = 'all'): Promise<RawPool> {
  const payload = await apiGet<unknown>(endpoints.accounts.list, {
    params: { realm },
  })
  return toPool(payload)
}

export async function fetchCodeartsPool(): Promise<RawPool> {
  return toPool(await apiGet<unknown>(endpoints.channels.codearts.overview))
}

export async function fetchQuworkPool(): Promise<RawPool> {
  return toPool(await apiGet<unknown>(endpoints.channels.quwork.overview))
}

export async function fetchDoubaoworkPool(): Promise<RawPool> {
  return toPool(await apiGet<unknown>(endpoints.channels.doubaowork.overview))
}

export async function fetchTraePool(): Promise<RawPool> {
  return toPool(await apiGet<unknown>(endpoints.channels.trae.overview))
}

export interface ProxySlot {
  id: string
  label: string
  bound: number
}

export async function fetchProxySlots(): Promise<ProxySlot[]> {
  const payload = await apiGet<{ slots?: unknown[] }>(endpoints.proxy.slots)
  const slots = Array.isArray(payload?.slots)
    ? payload.slots
    : []
  return slots
    .map((item) => {
      const record = (item ?? {}) as Record<string, unknown>
      return {
        id: String(record.id ?? ''),
        label: String(record.label ?? record.id ?? ''),
        bound: Number(record.bound ?? 0) || 0,
      }
    })
    .filter(slot => slot.id)
}

/** 统一的动作调用入口：所有渠道动作都是 POST + JSON body */
export async function postAccountAction<T = unknown>(
  endpoint: string,
  body: Record<string, unknown> = {},
  config?: AxiosRequestConfig,
): Promise<T> {
  return apiPost<T>(endpoint, body, config)
}

export interface ExportAccountsParams {
  realm?: 'cn' | 'intl' | null
  uids?: string[]
  secrets?: boolean
}

/** GET /accounts/export：导出 WorkBuddy 账号文档（JSON）。 */
export async function exportAccountsDocument(params: ExportAccountsParams = {}): Promise<unknown> {
  const query: Record<string, string> = {}
  if (params.realm === 'cn' || params.realm === 'intl') {
    query.realm = params.realm
  }
  if (params.uids && params.uids.length > 0) {
    query.uid = params.uids.join(',')
  }
  if (params.secrets === false) {
    query.secrets = '0'
  }
  return apiGet<unknown>(endpoints.accounts.exportDoc, { params: query })
}

export interface AccountCreditsDetailPackage {
  name: string
  remain: number | null
  limit: number | null
  used: number | null
  expireAt: string
  status: string
}

export interface AccountCreditsDetail {
  ok: boolean
  uid: string
  nickname: string
  realm: string
  total: number | null
  remain: number | null
  used: number | null
  packages: AccountCreditsDetailPackage[]
  error: string
}

/** GET /accounts/credits/detail：读取或刷新单个 WorkBuddy 账号的积分包明细。 */
export async function fetchAccountCreditsDetail(uid: string, refresh = false): Promise<AccountCreditsDetail> {
  const raw = await apiGet<Record<string, unknown>>(endpoints.accounts.creditsDetail, {
    params: {
      uid,
      ...(refresh
        ? { refresh: '1' }
        : {}),
    },
  })
  const credits = (typeof raw?.credits === 'object' && raw.credits !== null && !Array.isArray(raw.credits)
    ? raw.credits
    : {}) as Record<string, unknown>
  const rawPackages = Array.isArray(credits.packages)
    ? credits.packages
    : []
  const numOrNull = (val: unknown): number | null => {
    if (val === null || val === undefined || val === '')
      return null
    const parsed = Number(val)
    return Number.isFinite(parsed)
      ? parsed
      : null
  }
  const packages: AccountCreditsDetailPackage[] = rawPackages.map((item, idx) => {
    const row = (typeof item === 'object' && item !== null
      ? item
      : {}) as Record<string, unknown>
    return {
      name: typeof row.name === 'string' && row.name.trim() !== ''
        ? row.name.trim()
        : typeof row.package_name === 'string' && row.package_name.trim() !== ''
          ? row.package_name.trim()
          : `积分包 #${idx + 1}`,
      remain: numOrNull(row.remain ?? row.remaining),
      limit: numOrNull(row.size ?? row.total ?? row.limit),
      used: numOrNull(row.used),
      expireAt: typeof row.expire_iso === 'string'
        ? row.expire_iso
        : typeof row.expire_at === 'string'
          ? row.expire_at
          : '',
      status: typeof row.status === 'string'
        ? row.status
        : '',
    }
  })
  return {
    ok: raw?.ok !== false,
    uid: typeof raw?.uid === 'string'
      ? raw.uid
      : uid,
    nickname: typeof raw?.nickname === 'string'
      ? raw.nickname
      : '',
    realm: typeof raw?.realm === 'string'
      ? raw.realm
      : '',
    total: numOrNull(credits.total ?? credits.limit),
    remain: numOrNull(credits.remain ?? credits.remaining),
    used: numOrNull(credits.used),
    packages,
    error: typeof raw?.error === 'string'
      ? raw.error
      : '',
  }
}

/** POST /accounts/credits/fetch：向上游拉取指定账号或渠道的积分快照。 */
export async function fetchAccountsCredits(payload: { uid?: string, uids?: string[], realm?: string }): Promise<unknown> {
  return apiPost<unknown>(endpoints.accounts.creditsFetch, payload)
}
