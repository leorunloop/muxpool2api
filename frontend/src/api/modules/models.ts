import type { ChannelId } from '@/types/api'
import { endpoints } from '@/api/endpoints'
import { apiGet, apiPost } from '@/api/http'

/** 模型目录查询口径：真实渠道 ID 或 auto 聚合视图。 */
export type ModelCatalogRealm = ChannelId | 'auto'

/** 未归一化的模型清单；字段由 `features/models/normalize.ts` 防御性收口。 */
export async function fetchModels(realm?: ModelCatalogRealm | null): Promise<unknown> {
  return apiGet<unknown>(endpoints.models.list, {
    params: realm === null || realm === undefined
      ? {}
      : { realm },
  })
}

export interface CatalogRefreshReply {
  ok: boolean
  msg: string
}

/** 强制向上游刷新指定渠道的模型目录：WorkBuddy 走 POST /catalog/refresh，扩展渠道走各自 models/refresh。 */
export async function refreshModelCatalog(
  realm: 'cn' | 'intl' | 'codearts' | 'quwork' | 'doubaowork' | 'trae',
): Promise<CatalogRefreshReply> {
  const endpoint = realm === 'codearts'
    ? endpoints.channels.codearts.modelsRefresh
    : realm === 'quwork'
      ? endpoints.channels.quwork.modelsRefresh
      : realm === 'doubaowork'
        ? endpoints.channels.doubaowork.modelsRefresh
        : realm === 'trae'
          ? endpoints.channels.trae.modelsRefresh
          : endpoints.models.refresh
  const body = realm === 'cn' || realm === 'intl'
    ? { realm }
    : {}
  const raw = await apiPost<Record<string, unknown>>(endpoint, body)
  return {
    ok: raw?.ok !== false,
    msg: typeof raw?.msg === 'string' && raw.msg.trim() !== ''
      ? raw.msg.trim()
      : typeof raw?.message === 'string' && raw.message.trim() !== ''
        ? raw.message.trim()
        : (raw?.ok === false
            ? '上游目录刷新失败'
            : '已触发上游目录刷新'),
  }
}
