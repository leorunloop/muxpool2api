import type { ChatEvent, ChatUsage } from './types'

export function asNumber(value: unknown): number | null {
  if (typeof value === 'number' && Number.isFinite(value)) {
    return value
  }
  if (typeof value === 'string' && value.trim() !== '') {
    const parsed = Number(value)
    return Number.isFinite(parsed)
      ? parsed
      : null
  }
  return null
}

export function normalizeUsage(value: unknown): ChatUsage | null {
  if (typeof value !== 'object' || value === null) {
    return null
  }
  const record = value as Record<string, unknown>
  const prompt = asNumber(record.prompt_tokens) ?? 0
  const completion = asNumber(record.completion_tokens) ?? 0
  const total = asNumber(record.total_tokens) ?? prompt + completion
  if (prompt + completion + total === 0) {
    return null
  }
  return { promptTokens: prompt, completionTokens: completion, totalTokens: total }
}

/**
 * 单条 SSE data → 对话事件。后端严格输出 OpenAI 形状，
 * 但仍把字段当 unknown 逐层判型；非法 JSON 不抛错，交回给 UI 显示。
 */
export function parseChatData(data: string): ChatEvent[] {
  const text = data.trim()
  if (text === '') {
    return [
      { kind: 'invalid', message: '空事件' },
    ]
  }
  if (text === '[DONE]') {
    return [
      { kind: 'done' },
    ]
  }
  let payload: unknown
  try {
    payload = JSON.parse(text)
  }
  catch {
    return [
      { kind: 'invalid', message: '响应不是合法 JSON' },
    ]
  }
  if (typeof payload !== 'object' || payload === null) {
    return [
      { kind: 'invalid', message: '响应不是对象' },
    ]
  }
  const record = payload as Record<string, unknown>
  if (typeof record.error === 'object' && record.error !== null) {
    const message = (record.error as Record<string, unknown>).message
    return [
      {
        kind: 'invalid',
        message: typeof message === 'string'
          ? message
          : '上游返回错误',
      },
    ]
  }
  const events: ChatEvent[] = []
  const model = typeof record.model === 'string'
    ? record.model
    : ''
  const choices = Array.isArray(record.choices)
    ? record.choices
    : []
  for (const choice of choices) {
    if (typeof choice !== 'object' || choice === null) {
      continue
    }
    const item = choice as Record<string, unknown>
    const delta = typeof item.delta === 'object' && item.delta !== null
      ? item.delta as Record<string, unknown>
      : {}
    const content = typeof delta.content === 'string'
      ? delta.content
      : ''
    const reasoning = typeof delta.reasoning_content === 'string'
      ? delta.reasoning_content
      : typeof delta.reasoning === 'string'
        ? delta.reasoning
        : ''
    const finish = typeof item.finish_reason === 'string'
      ? item.finish_reason
      : null
    if (content !== '' || reasoning !== '' || finish !== null) {
      events.push({
        kind: 'delta',
        delta: {
          content,
          reasoning,
          model,
          finishReason: finish,
        },
      })
    }
  }
  const usage = normalizeUsage(record.usage)
  if (usage !== null) {
    events.push({ kind: 'usage', usage })
  }
  return events
}
