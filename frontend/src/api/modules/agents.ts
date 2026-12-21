import type { AgentsOverview, ApplyAgentResult, RestoreAgentResult } from '@/features/agents/types'
import { endpoints } from '@/api/endpoints'
import { apiGet, apiPost } from '@/api/http'
import { normalizeAgentsOverview, normalizeApplyResult, normalizeModelSelection, normalizeRestoreResult } from '@/features/agents/normalize'

/** GET /agents：远程看板返回 { enabled:false, reason }，本机返回完整客户端清单。 */
export async function fetchAgentsOverview(): Promise<AgentsOverview> {
  return normalizeAgentsOverview(await apiGet<unknown>(endpoints.agents.list))
}

export interface ApplyAgentPayload {
  clientId: string
  baseUrl: string
  keyId: string
  model: string
  /** 只送「网关模型清单」里勾选的 id；空数组由后端按客户端类型决定是否拒绝。 */
  models: string[]
}

/** POST /agents/apply：把网关地址、Key、模型清单写进客户端配置，并备份原文件。 */
export async function applyAgent(payload: ApplyAgentPayload): Promise<ApplyAgentResult> {
  const body = {
    client: payload.clientId,
    client_id: payload.clientId,
    base_url: payload.baseUrl,
    key_id: payload.keyId,
    model: payload.model,
    models: payload.models,
  }
  return normalizeApplyResult(await apiPost<unknown>(endpoints.agents.apply, body))
}

/** POST /agents/restore：恢复 apply 之前的备份，返回还原/删除的文件清单。 */
export async function restoreAgent(clientId: string): Promise<RestoreAgentResult> {
  return normalizeRestoreResult(await apiPost<unknown>(endpoints.agents.restore, {
    client: clientId,
    client_id: clientId,
  }))
}

/** POST /agents/model-selection：保存「网关模型清单」勾选，空数组表示全不选。 */
export async function saveModelSelection(models: string[]): Promise<string[]> {
  const result = normalizeModelSelection(await apiPost<unknown>(endpoints.agents.modelSelection, { models }))
  return result.selectedModels
}
