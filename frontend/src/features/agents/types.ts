/** 智能体一键配置：/agents 契约的前端视图模型。 */

export type AgentProtocol = 'anthropic' | 'openai'

export interface AgentApplied {
  /** 归一化为毫秒时间戳；解析不了时为 null。 */
  at: number | null
  baseUrl: string
  model: string | null
  files: string[]
  /** 配置文件在应用之后被外部改动过，重新应用会覆盖。 */
  externalChange: boolean
}

export interface AgentClient {
  id: string
  label: string
  name: string
  desc: string
  protocol: AgentProtocol
  configPaths: string[]
  installed: boolean
  detected: boolean
  configured: boolean
  applied: AgentApplied | null
}

export interface AgentModel {
  id: string
  name: string
  contextWindow: number | null
  maxOutput: number | null
  supportsVision: boolean
  reasoningEfforts: string[]
}

export interface AgentKey {
  id: string
  name: string
  enabled: boolean
  realm: string
}

export interface AgentsOverview {
  /** false 表示远程看板：改不到网关所在机器的配置文件。 */
  enabled: boolean
  reason: string
  clients: AgentClient[]
  models: AgentModel[]
  /** 网关模型清单里勾选的模型 id。 */
  selectedModels: string[]
  /** false 表示从未保存过勾选，语义是「全选所有 models」。 */
  modelsConfigured: boolean
  /** 会把模型清单写进自身配置的客户端。 */
  modelEmbeddingClients: string[]
  keys: AgentKey[]
  globalKeySet: boolean
  authRequired: boolean
  gatewayBaseUrl: string
}

export interface ApplyAgentResult {
  client: string
  label: string
  appliedAt: number | null
  baseUrl: string
  model: string | null
  files: string[]
  warnings: string[]
}

export interface RestoreAgentResult {
  client: string
  label: string
  restored: string[]
  deleted: string[]
}

export interface AgentModelSelection {
  configured: boolean
  selectedModels: string[]
}
