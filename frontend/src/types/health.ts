import type { ChannelId } from './api'

export interface ChannelHealth {
  configured: boolean
  ok?: boolean
  base_url?: string
  error?: string
}

export interface MediaHealth {
  enabled?: boolean
  realm?: string
  identity?: string
  slots?: number
  inflight?: number
  video_concurrency?: number
}

export interface HealthAccountIdentity {
  uid?: string | null
  domain?: string | null
  issuer?: string | null
  credential_file?: string | null
  expires_at?: number | null
}

/**
 * `/health` 的真实响应（Go 后端 backend/internal/server 的 /health 与 pool_readiness）。
 * 字段全部宽松可选：老后端没有新字段时前端不得崩。
 */
export interface HealthResponse {
  ok: boolean
  realm?: string
  crypto_ok?: boolean
  crypto_error?: string
  accounts?: number
  accounts_ready?: number
  accounts_by_realm?: Record<string, number>
  accounts_ready_by_realm?: Record<string, number>
  accounts_ready_current_realm?: number
  models_ready?: Record<string, Record<string, number>>
  api_key_required?: boolean
  codearts?: ChannelHealth
  quwork?: ChannelHealth
  doubaowork?: ChannelHealth
  trae?: ChannelHealth
  media?: MediaHealth
  uid?: string | null
  domain?: string | null
  issuer?: string | null
  credential_file?: string | null
  expires_at?: number | null
}

export type ChannelHealthMap = Partial<Record<Exclude<ChannelId, 'workbuddy-cn' | 'workbuddy-intl'>, ChannelHealth>>
