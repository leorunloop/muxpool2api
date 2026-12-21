import type { AgentApplied, AgentClient, AgentKey, AgentModel, AgentModelSelection, AgentsOverview, ApplyAgentResult, RestoreAgentResult } from './types'
import { asRows as asArray, asRecord, asTextOrNumber as asString } from '@/lib/coerce'

/**
 * 应用时间兼容三种写法：Unix 秒（< 1e12 时 ×1000）、毫秒时间戳、ISO 字符串。
 * 统一返回毫秒，交给 formatDateTime 渲染；解析不出来返回 null 而不是编一个值。
 */
export function toMillis(value: unknown): number | null {
  if (typeof value === 'number') {
    if (!Number.isFinite(value) || value <= 0) {
      return null
    }
    return Math.round(value < 1e12
      ? value * 1000
      : value)
  }
  if (typeof value === 'string') {
    const trimmed = value.trim()
    if (!trimmed) {
      return null
    }
    const numeric = Number(trimmed)
    if (Number.isFinite(numeric)) {
      return toMillis(numeric)
    }
    const iso = trimmed.includes('T')
      ? trimmed
      : trimmed.replace(' ', 'T')
    const parsed = Date.parse(iso)
    return Number.isNaN(parsed)
      ? null
      : parsed
  }
  return null
}

function normalizeApplied(value: unknown): AgentApplied | null {
  const source = asRecord(value)
  if (typeof value !== 'object' || value === null) {
    return null
  }
  const files = asArray(source.files).map(item => asString(item)).filter(Boolean)
  const model = asString(source.model).trim()
  return {
    at: toMillis(source.at),
    baseUrl: asString(source.base_url),
    model: model || null,
    files,
    externalChange: Boolean(source.external_change),
  }
}

function normalizeClient(value: unknown): AgentClient | null {
  const source = asRecord(value)
  const id = asString(source.id).trim()
  if (!id) {
    return null
  }
  const name = asString(source.name).trim()
  const configPaths = asArray(source.config_paths)
    .map(item => asString(item).trim())
    .filter(Boolean)
  if (!configPaths.length) {
    const single = asString(source.config_path).trim()
    if (single) {
      configPaths.push(single)
    }
  }
  const installed = Boolean(source.installed ?? source.detected)
  return {
    id,
    label: asString(source.label).trim() || name || id,
    name,
    desc: asString(source.desc),
    protocol: source.protocol === 'anthropic'
      ? 'anthropic'
      : 'openai',
    configPaths,
    installed,
    detected: Boolean(source.detected),
    configured: Boolean(source.configured),
    applied: normalizeApplied(source.applied),
  }
}

function normalizeModel(value: unknown): AgentModel | null {
  if (typeof value === 'string') {
    const id = value.trim()
    return id
      ? blankModel(id)
      : null
  }
  const source = asRecord(value)
  const id = asString(source.id ?? source.model).trim()
  if (!id) {
    return null
  }
  return {
    id,
    name: asString(source.name).trim() || id,
    contextWindow: positiveInt(source.context_window ?? source.contextWindow),
    maxOutput: positiveInt(source.max_output ?? source.maxOutput),
    supportsVision: Boolean(source.supports_vision ?? source.supportsVision),
    reasoningEfforts: asArray(source.reasoning_efforts ?? source.reasoningEfforts)
      .map(item => asString(item).trim())
      .filter(Boolean),
  }
}

function blankModel(id: string): AgentModel {
  return {
    id,
    name: id,
    contextWindow: null,
    maxOutput: null,
    supportsVision: false,
    reasoningEfforts: [],
  }
}

function positiveInt(value: unknown): number | null {
  const num = typeof value === 'number'
    ? value
    : Number(value)
  return Number.isFinite(num) && num > 0
    ? Math.round(num)
    : null
}

function normalizeKey(value: unknown): AgentKey | null {
  const source = asRecord(value)
  const id = asString(source.id).trim()
  if (!id) {
    return null
  }
  return {
    id,
    name: asString(source.name).trim(),
    enabled: source.enabled !== false,
    realm: asString(source.realm).trim(),
  }
}

export function normalizeAgentsOverview(payload: unknown): AgentsOverview {
  const source = asRecord(payload)
  const clients = asArray(source.clients ?? source.agents)
    .map(normalizeClient)
    .filter((item): item is AgentClient => item !== null)
  const models = asArray(source.models)
    .map(normalizeModel)
    .filter((item): item is AgentModel => item !== null)
  const keys = asArray(source.keys ?? source.api_keys)
    .map(normalizeKey)
    .filter((item): item is AgentKey => item !== null)
  const gateway = asRecord(source.gateway)
  return {
    enabled: Boolean(source.enabled),
    reason: asString(source.reason).trim(),
    clients,
    models,
    selectedModels: asArray(source.selected_models).map(item => asString(item).trim()).filter(Boolean),
    modelsConfigured: Boolean(source.models_configured),
    modelEmbeddingClients: asArray(source.model_embedding_clients).map(item => asString(item).trim()).filter(Boolean),
    keys,
    globalKeySet: Boolean(source.global_key_set),
    authRequired: Boolean(source.auth_required),
    gatewayBaseUrl: asString(gateway.base_url).trim(),
  }
}

/** 「网关模型清单」当前生效的模型 id：没保存过勾选时等于全选。 */
export function pickedModelIds(overview: AgentsOverview | null | undefined): string[] {
  if (!overview) {
    return []
  }
  const known = overview.models.map(model => model.id)
  if (!overview.modelsConfigured) {
    return known
  }
  const picked = new Set(overview.selectedModels)
  return known.filter(id => picked.has(id))
}

export function normalizeApplyResult(payload: unknown): ApplyAgentResult {
  const source = asRecord(payload)
  return {
    client: asString(source.client),
    label: asString(source.label),
    appliedAt: toMillis(source.applied_at ?? source.appliedAt),
    baseUrl: asString(source.base_url),
    model: asString(source.model).trim() || null,
    files: asArray(source.files).map(item => asString(item)).filter(Boolean),
    warnings: asArray(source.warnings).map(item => asString(item)).filter(Boolean),
  }
}

export function normalizeRestoreResult(payload: unknown): RestoreAgentResult {
  const source = asRecord(payload)
  const list = (value: unknown): string[] => asArray(value).map(item => asString(item)).filter(Boolean)
  return {
    client: asString(source.client),
    label: asString(source.label),
    restored: list(source.restored),
    deleted: list(source.deleted),
  }
}

export function normalizeModelSelection(payload: unknown): AgentModelSelection {
  const source = asRecord(payload)
  return {
    configured: Boolean(source.configured),
    selectedModels: asArray(source.selected_models).map(item => asString(item).trim()).filter(Boolean),
  }
}
