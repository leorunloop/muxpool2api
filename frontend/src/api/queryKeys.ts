import type { ChannelId } from '@/types/api'

/**
 * 全局 Query Key 工厂：业务组件禁止散写裸字符串数组，
 * 失效与预取都从这里取同一份 key。
 */
export const queryKeys = {
  health: ['health'] as const,
  panelStatus: ['panel', 'status'] as const,
  accounts: {
    all: ['accounts'] as const,
    byChannel: (channel: ChannelId) => ['accounts', channel] as const,
    detail: (uid: string) => ['accounts', 'detail', uid] as const,
    creditsDetail: (uid: string) => ['accounts', 'credits-detail', uid] as const,
  },
  models: {
    all: ['models'] as const,
    byChannel: (channel: ChannelId | 'auto') => ['models', channel] as const,
  },
  keys: ['keys'] as const,
  usage: {
    all: ['usage'] as const,
    summary: (range: string) => ['usage', 'summary', range] as const,
    logs: (params: Record<string, unknown>) => ['usage', 'logs', params] as const,
    perf: (range: string, realm: string) => ['usage', 'perf', range, realm] as const,
    remaining: ['usage', 'remaining'] as const,
    grants: ['usage', 'grants'] as const,
    byAccount: ['usage', 'by-account'] as const,
  },
  activity: {
    history: (params: Record<string, unknown>) => ['activity', 'history', params] as const,
  },
  tasks: {
    all: ['tasks'] as const,
    scheduler: ['tasks', 'scheduler'] as const,
    /** 国际版每日打卡账号列表（GET /accounts?realm=intl） */
    dailyChatAccounts: ['tasks', 'daily-chat-accounts'] as const,
  },
  proxySlots: ['proxy', 'slots'] as const,
  realm: ['realm'] as const,
  overview: {
    all: ['overview'] as const,
    accounts: ['overview', 'accounts'] as const,
    usage: (realm: string) => ['overview', 'usage', realm] as const,
    perf: (realm: string) => ['overview', 'perf', realm] as const,
    recent: (realm: string, page: number, limit: number) => [
      'overview',
      'recent',
      realm,
      page,
      limit,
    ] as const,
    channel: (realm: string) => ['overview', 'channel', realm] as const,
    scheduler: ['overview', 'scheduler'] as const,
  },
  settings: {
    all: ['settings'] as const,
    overview: ['settings', 'overview'] as const,
    detail: ['settings', 'detail'] as const,
    pricing: ['settings', 'pricing'] as const,
    updates: ['settings', 'updates'] as const,
    updatesBackups: ['settings', 'updates', 'backups'] as const,
    logs: (params: Record<string, unknown>) => ['settings', 'logs', params] as const,
    diagnostics: ['settings', 'diagnostics'] as const,
    agents: ['settings', 'diagnostics', 'agents'] as const,
    console: ['settings', 'diagnostics', 'console'] as const,
  },
  agents: {
    all: ['agents'] as const,
    overview: ['agents', 'overview'] as const,
    modelSelection: ['agents', 'model-selection'] as const,
  },
  media: {
    all: ['media'] as const,
    models: (realm: string) => ['media', 'models', realm] as const,
    tasks: (limit: number) => ['media', 'tasks', limit] as const,
  },
} as const

export type QueryKeyFactory = typeof queryKeys
