import type { ChannelAdapter } from './base'
import type { ChannelId } from '@/types/api'
import { codeartsAdapter } from './codearts'
import { doubaoworkAdapter } from './doubaowork'
import { quworkAdapter } from './quwork'
import { traeAdapter } from './trae'
import { workbuddyCnAdapter, workbuddyIntlAdapter } from './workbuddy'

/** 账号池页的渠道顺序：国内版在前，国际版放最后，其余按接入顺序 */
export const CHANNEL_ADAPTERS: ChannelAdapter[] = [
  workbuddyCnAdapter,
  codeartsAdapter,
  quworkAdapter,
  doubaoworkAdapter,
  traeAdapter,
  workbuddyIntlAdapter,
]

const ADAPTER_MAP = new Map<ChannelId, ChannelAdapter>(CHANNEL_ADAPTERS.map(adapter => [adapter.id, adapter]))

export function getChannelAdapter(id: ChannelId): ChannelAdapter | undefined {
  return ADAPTER_MAP.get(id)
}

export function channelTabLabel(id: ChannelId): string {
  return ADAPTER_MAP.get(id)?.shortLabel ?? id
}

export type { ChannelAdapter } from './base'
