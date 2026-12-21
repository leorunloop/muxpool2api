export interface ChatModel {
  id: string
  name: string
  description: string
  ownedBy: string
  vendor: string
  credits: string
  contextLength: number | null
  maxOutputTokens: number | null
  capabilities: string[]
  supportsVision: boolean
  supportsToolCalls: boolean
  supportsReasoning: boolean
  reasoningEfforts: string[]
  temperature: number | null
  /** 该模型当前可用的真实渠道（auto 聚合视图使用；单渠道模型为空数组）。 */
  channels: string[]
  /** 当前渠道中健康账号禁用此模型的数量；仅单渠道响应可能提供。 */
  disabledAccounts: number
}

export interface ModelRuntime {
  channelEnabled: boolean
  totalAccounts: number
  healthyAccounts: number
}

export interface ModelCatalog {
  models: ChatModel[]
  realm: string
  catalogSource: string
  fetchedAt: number | null
  updatedAt: number
  runtime: ModelRuntime | null
}

export interface ChatDelta {
  content: string
  reasoning: string
  model: string
  finishReason: string | null
}

export type ChatEvent
  = | { kind: 'delta', delta: ChatDelta }
    | { kind: 'usage', usage: ChatUsage }
    | { kind: 'done' }
    | { kind: 'invalid', message: string }

export interface ChatUsage {
  promptTokens: number
  completionTokens: number
  totalTokens: number
}

export interface ChatMessage {
  id: string
  role: 'user' | 'assistant' | 'system'
  content: string
  reasoning?: string
  createdAt: number
  durationMs?: number
  ttftMs?: number
  usage?: ChatUsage
  error?: string
}
