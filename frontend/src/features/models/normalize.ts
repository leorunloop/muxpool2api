import type { ChatModel, ModelCatalog, ModelRuntime } from './types'
import { asRecord, asTrimmedText as asText, asTrimmedTextList as asTextList } from '@/lib/coerce'
import { toMillis } from '@/lib/format'
import { asNumber } from './parseChat'

function asScalarText(value: unknown): string {
  if (typeof value === 'number' && Number.isFinite(value)) {
    return String(value)
  }
  return asText(value)
}

function trueKeys(value: unknown): string[] {
  const record = asRecord(value)
  return Object.entries(record)
    .filter(([, item]) => item === true)
    .map(([key]) => key)
}

function normalizeModelRuntime(value: unknown): ModelRuntime | null {
  const record = asRecord(value)
  if (Object.keys(record).length === 0) {
    return null
  }
  return {
    channelEnabled: record.channel_enabled === true,
    totalAccounts: Math.max(0, Math.trunc(asNumber(record.total_accounts) ?? 0)),
    healthyAccounts: Math.max(0, Math.trunc(asNumber(record.healthy_accounts) ?? 0)),
  }
}

/** 后端 `model_entry` 的字段存在多种别名，统一收口成一种视图结构。 */
export function normalizeModel(input: unknown): ChatModel | null {
  const record = asRecord(input)
  const id = asText(record.id)
  if (id === '') {
    return null
  }
  const capabilities = asRecord(record.capabilities)
  const abilities = asRecord(record.abilities)
  const merged = {
    ...abilities,
    ...capabilities,
  }
  const reasoning = merged.reasoning === true
  return {
    id,
    name: asText(record.name) || id,
    description: asText(record.description),
    ownedBy: asText(record.owned_by) || 'workbuddy',
    vendor: asText(record.vendor),
    credits: asScalarText(record.credits),
    contextLength: asNumber(record.context_length) ?? asNumber(record.max_input_tokens),
    maxOutputTokens: asNumber(record.max_output_tokens) ?? asNumber(record.max_completion_tokens),
    capabilities: trueKeys(abilities).length > 0
      ? trueKeys(abilities)
      : trueKeys(capabilities),
    supportsVision: record.supports_vision === true || merged.vision === true,
    supportsToolCalls: record.supports_tool_calls === true || merged.functionCall === true || merged.function_call === true,
    supportsReasoning: record.supports_reasoning === true || reasoning,
    reasoningEfforts: asTextList(record.reasoning_efforts),
    temperature: asNumber(record.temperature),
    channels: [
      ...new Set(asTextList(record.channels)),
    ],
    disabledAccounts: Math.max(0, Math.trunc(asNumber(record.disabled_accounts) ?? 0)),
  }
}

export function normalizeCatalog(value: unknown): ModelCatalog {
  const record = asRecord(value)
  const data = Array.isArray(record.data)
    ? record.data
    : []
  const models = data
    .map(normalizeModel)
    .filter((item): item is ChatModel => item !== null)
  const catalog = asRecord(record.catalog)
  return {
    models,
    realm: asText(record.realm),
    catalogSource: asText(catalog.source),
    fetchedAt: toMillis(catalog.fetched_at),
    updatedAt: Date.now(),
    runtime: normalizeModelRuntime(record.runtime),
  }
}

/** 模型归渠道：后端 `owned_by`/`vendor` 是渠道标识，缺省按 WorkBuddy 处理。 */
export function modelChannel(model: ChatModel): string {
  const own = model.ownedBy.toLowerCase()
  if (own.includes('codearts') || own.includes('code'))
    return 'codearts'
  if (own.includes('doubaowork'))
    return 'doubaowork'
  if (own.includes('quwork'))
    return 'quwork'
  if (own.includes('trae'))
    return 'trae'
  return 'workbuddy'
}
