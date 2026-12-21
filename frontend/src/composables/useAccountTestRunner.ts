import type { ActionSpec } from '@/features/accounts/actions'
import type { NormalizedAccount } from '@/features/accounts/types'
import type { ChannelId } from '@/types/api'
import { reactive, ref } from 'vue'
import { toast } from 'vue-sonner'
import { postAccountAction } from '@/api/channels/pool'
import { ApiError } from '@/api/errors'
import { actionKey } from '@/features/accounts/shared/locks'

export interface AccountTestResult {
  ok: boolean
  model: string
  latencyMs: number | null
  reply: string
  error: string
  summary: string
  shortTag: string
  message: string
  testedAt: number
}

export interface AccountTestItem {
  uid: string
  label: string
  result: AccountTestResult
}

export interface TestBatchState {
  channel: ChannelId
  running: boolean
  cancelled: boolean
  total: number
  completed: number
  passed: number
  failed: number
  items: AccountTestItem[]
}

interface RowLock {
  isLocked: (key: string) => boolean
  run: <T>(key: string, action: () => Promise<T>) => Promise<T | undefined>
}

export function testResultKey(channel: ChannelId, uid: string): string {
  return `${channel}:${uid}`
}

export function formatTestLatency(ms: number | null): string {
  if (ms === null || !Number.isFinite(ms) || ms < 0)
    return ''
  return ms >= 1000
    ? `${(ms / 1000).toFixed(1)}s`
    : `${Math.round(ms)}ms`
}

/** 从原始报错中提取极简行内标签（如 403 / 401 / 超时 / 失败），避免长串 JSON 撑开表格。 */
export function extractShortErrorTag(raw: string): string {
  const statusMatch = raw.match(/\b(?:upstream\s+)?status\s+(\d{3})\b/i)
    ?? raw.match(/\bHTTP\s+(\d{3})\b/i)
  if (statusMatch?.[1] !== undefined && statusMatch[1] !== '')
    return statusMatch[1]
  if (/timeout|timed out|deadline exceeded|context canceled/i.test(raw))
    return '超时'
  return '失败'
}

/** 尝试从上游 JSON 报错中提取人类可读的简短原因（优先 displayMsg.zh / displayMsg.en / msg / message）。 */
export function summarizeTestError(raw: string): string {
  const trimmed = raw.trim()
  if (!trimmed)
    return '对话测试失败'
  const braceIdx = trimmed.indexOf('{')
  if (braceIdx >= 0) {
    try {
      const parsed = JSON.parse(trimmed.slice(braceIdx)) as Record<string, unknown>
      const display = parsed.displayMsg as Record<string, unknown> | string | undefined
      if (typeof display === 'string' && display.trim())
        return display.trim()
      if (display !== undefined && typeof display === 'object') {
        const zh = typeof display.zh === 'string'
          ? display.zh.trim()
          : ''
        const en = typeof display.en === 'string'
          ? display.en.trim()
          : ''
        if (zh || en)
          return zh || en
      }
      const nestedErr = parsed.error as Record<string, unknown> | string | undefined
      if (typeof nestedErr === 'string' && nestedErr.trim())
        return nestedErr.trim()
      if (nestedErr !== undefined && typeof nestedErr === 'object' && typeof nestedErr.message === 'string' && nestedErr.message.trim())
        return nestedErr.message.trim()
      const msg = typeof parsed.msg === 'string'
        ? parsed.msg.trim()
        : typeof parsed.message === 'string'
          ? parsed.message.trim()
          : ''
      if (msg) {
        const prefix = trimmed.slice(0, braceIdx).replace(/:\s*$/, '').trim()
        return prefix
          ? `${prefix} · ${msg}`
          : msg
      }
    }
    catch {
      // 原始报错非完整 JSON（如被后端截断导致尾引号缺失）时，回落正则提取 displayMsg 或 msg
      const dispZh = trimmed.match(/"zh"\s*:\s*"([^"\r\n]+)/)
      const dispEn = trimmed.match(/"en"\s*:\s*"([^"\r\n]+)/)
      const picked = (dispZh?.[1] ?? dispEn?.[1] ?? '').replace(/\\+$/, '').trim()
      if (picked)
        return picked
      const msgMatch = trimmed.match(/"msg"\s*:\s*"([^"\r\n]+)/)
      if (msgMatch?.[1] !== undefined && msgMatch[1] !== '')
        return msgMatch[1].replace(/\\+$/, '').trim()
    }
  }
  return trimmed
}

export function parseTestResult(raw: unknown, fallbackElapsedMs?: number): AccountTestResult {
  const json = typeof raw === 'object' && raw !== null
    ? raw as Record<string, unknown>
    : {}
  const ok = json.ok !== false
  const model = typeof json.model === 'string'
    ? json.model.trim()
    : ''
  const rawLatency = typeof json.latency_ms === 'number'
    ? json.latency_ms
    : typeof json.latencyMs === 'number'
      ? json.latencyMs
      : fallbackElapsedMs ?? null
  const latencyMs = rawLatency !== null && Number.isFinite(rawLatency) && rawLatency >= 0
    ? Math.round(rawLatency)
    : null
  const reply = typeof json.reply === 'string'
    ? json.reply.trim()
    : ''
  const message = typeof json.message === 'string'
    ? json.message.trim()
    : ''
  const rawError = typeof json.error === 'string'
    ? json.error.trim()
    : ''
  const error = ok
    ? ''
    : (rawError || message || '对话测试失败')

  return {
    ok,
    model,
    latencyMs,
    reply,
    error,
    summary: ok
      ? ''
      : summarizeTestError(error),
    shortTag: ok
      ? ''
      : extractShortErrorTag(error),
    message,
    testedAt: Date.now(),
  }
}

/**
 * 账号对话测试状态管理与受控并发批量执行器：
 * - 单行点击「测试」与「一键测试 / 批量测试」共用同一份会话结果缓存（行内徽章实时同步）。
 * - 批量测试采用受控并发队列（默认 3 并发），复用行级锁防止与单行点击竞争，支持随时停止与失败重试。
 * - 严格只读诊断：测试失败绝不自动停用账号。
 */
export function useAccountTestRunner(deps: {
  lock: RowLock
  invalidate: (channel: ChannelId) => Promise<void>
}) {
  const { lock, invalidate } = deps
  const results = ref<Record<string, AccountTestResult>>({})
  const batch = ref<TestBatchState | null>(null)

  let activeSpec: ActionSpec | null = null
  let activeChannel: ChannelId | null = null
  let failedAccounts: NormalizedAccount[] = []

  function setResult(channel: ChannelId, uid: string, parsed: AccountTestResult): AccountTestResult {
    results.value = {
      ...results.value,
      [testResultKey(channel, uid)]: parsed,
    }
    // 批次完成后若用户单行重测某账号，同步修正页脚汇总计数与待重试失败列表
    const current = batch.value
    if (current && !current.running && current.channel === channel) {
      const item = current.items.find(entry => entry.uid === uid)
      if (item) {
        item.result = parsed
        current.passed = current.items.filter(entry => entry.result.ok).length
        current.failed = current.items.length - current.passed
        if (parsed.ok)
          failedAccounts = failedAccounts.filter(account => account.uid !== uid)
      }
    }
    return parsed
  }

  function recordResult(
    channel: ChannelId,
    uid: string,
    raw: unknown,
    fallbackElapsedMs?: number,
  ): AccountTestResult {
    return setResult(channel, uid, parseTestResult(raw, fallbackElapsedMs))
  }

  function recordError(
    channel: ChannelId,
    uid: string,
    error: unknown,
    fallbackElapsedMs?: number,
  ): AccountTestResult {
    const detail = error instanceof ApiError
      ? error.message
      : error instanceof Error && error.message.trim()
        ? error.message.trim()
        : '未知错误'
    return setResult(channel, uid, {
      ok: false,
      model: '',
      latencyMs: fallbackElapsedMs !== undefined && Number.isFinite(fallbackElapsedMs)
        ? Math.round(fallbackElapsedMs)
        : null,
      reply: '',
      error: detail,
      summary: summarizeTestError(detail),
      shortTag: extractShortErrorTag(detail),
      message: detail,
      testedAt: Date.now(),
    })
  }

  async function runTestBatch(
    spec: ActionSpec,
    targets: NormalizedAccount[],
    channel: ChannelId,
    concurrency = 3,
  ): Promise<TestBatchState | null> {
    if (batch.value?.running)
      return null
    if (targets.length === 0)
      return null

    activeSpec = spec
    activeChannel = channel
    failedAccounts = []

    const state: TestBatchState = reactive({
      channel,
      running: true,
      cancelled: false,
      total: targets.length,
      completed: 0,
      passed: 0,
      failed: 0,
      items: [],
    })
    batch.value = state

    let cursor = 0
    const workerCount = Math.max(1, Math.min(concurrency, targets.length))

    const workers = Array.from({ length: workerCount }, async () => {
      while (!state.cancelled && cursor < targets.length) {
        const account = targets[cursor++]
        if (account === undefined)
          break
        const key = actionKey(channel, account.uid, spec.id)
        const payload = spec.body?.(account) ?? { uid: account.uid }
        const ran = await lock.run(key, async () => {
          const startedAt = performance.now()
          try {
            const raw = await postAccountAction(spec.endpoint, payload, {
              timeout: spec.timeoutMs ?? 35_000,
            })
            return recordResult(channel, account.uid, raw, performance.now() - startedAt)
          }
          catch (error) {
            return recordError(channel, account.uid, error, performance.now() - startedAt)
          }
        })
        if (ran === undefined) {
          state.total = Math.max(state.completed, state.total - 1)
          continue
        }
        state.completed += 1
        if (ran.ok) {
          state.passed += 1
        }
        else {
          state.failed += 1
          failedAccounts.push(account)
        }
        state.items.push({
          uid: account.uid,
          label: account.label,
          result: ran,
        })
      }
    })

    try {
      await Promise.all(workers)
    }
    finally {
      state.running = false
      await invalidate(channel)
    }

    if (state.cancelled) {
      toast.info(`测试已停止：已完成 ${state.completed}/${state.total}（通过 ${state.passed}，失败 ${state.failed}）`)
    }
    else if (state.failed === 0) {
      toast.success(`一键测试完成：${state.passed} 个账号全部通过`)
    }
    else if (state.passed === 0) {
      toast.error(`一键测试完成：${state.failed} 个账号全部失败`)
    }
    else {
      toast.warning(`一键测试完成：通过 ${state.passed}，失败 ${state.failed}`)
    }

    return state
  }

  function stopTestBatch(): void {
    if (batch.value?.running)
      batch.value.cancelled = true
  }

  async function retryFailed(): Promise<TestBatchState | null> {
    if (batch.value?.running || !activeSpec || !activeChannel || failedAccounts.length === 0)
      return null
    return runTestBatch(activeSpec, [...failedAccounts], activeChannel)
  }

  function clearSummary(channel?: ChannelId): void {
    if (batch.value?.running)
      return
    const targetChannel = channel ?? batch.value?.channel
    if (targetChannel !== undefined) {
      const prefix = `${targetChannel}:`
      const next: Record<string, AccountTestResult> = {}
      for (const [k, v] of Object.entries(results.value)) {
        if (!k.startsWith(prefix))
          next[k] = v
      }
      results.value = next
    }
    batch.value = null
  }

  return {
    results,
    batch,
    recordResult,
    recordError,
    runTestBatch,
    stopTestBatch,
    retryFailed,
    clearSummary,
  }
}
