import type { ActionSpec, ToolbarSpec } from '@/features/accounts/actions'
import type { NormalizedAccount } from '@/features/accounts/types'
import type { ChannelId } from '@/types/api'
import { useQueryClient } from '@tanstack/vue-query'
import { ref } from 'vue'
import { toast } from 'vue-sonner'
import { postAccountAction } from '@/api/channels/pool'
import { ApiError } from '@/api/errors'
import { apiGet } from '@/api/http'
import { queryKeys } from '@/api/queryKeys'
import { confirm } from '@/components/common/confirm-dialog/useConfirm'
import { useAccountTestRunner } from '@/composables/useAccountTestRunner'
import { useRowActionLock } from '@/composables/useRowActionLock'
import { describeFailure, resultsSeverity } from '@/features/accounts/actions'
import { actionKey, isAccountBusy as isBusy } from '@/features/accounts/shared/locks'

/**
 * 行级/批量动作的唯一执行入口：确认 → 加锁 → POST → 解释结果 → 失效缓存。
 * 组件只负责渲染菜单，不再各自拼接口与 toast 文案。
 */
export function useAccountActions() {
  const client = useQueryClient()
  const lock = useRowActionLock()
  const busyBatch = ref<string | null>(null)

  async function invalidate(channel: ChannelId): Promise<void> {
    await client.invalidateQueries({
      queryKey: queryKeys.accounts.byChannel(channel),
    })
  }

  const testRunner = useAccountTestRunner({ lock, invalidate })

  function labelOf(spec: ActionSpec, account: NormalizedAccount): string {
    return typeof spec.label === 'string'
      ? spec.label
      : spec.label(account)
  }

  function report(result: unknown, label: string, describe?: (value: unknown) => string | null): void {
    const failure = describeFailure(result)
    if (failure !== null && failure !== '') {
      toast.error(`${label}未成功`, { description: failure })
      return
    }
    const message = describe
      ? describe(result)
      : `${label}成功`
    if (message === null || message === '')
      return
    const severity = resultsSeverity(result)
    if (severity === 'error') {
      toast.error(message)
    }
    else if (severity === 'warning') {
      toast.warning(message)
    }
    else {
      toast.success(message)
    }
  }

  async function runAction(spec: ActionSpec, account: NormalizedAccount): Promise<boolean> {
    const label = labelOf(spec, account)
    const key = actionKey(account.channel, account.uid, spec.id)
    if (lock.isLocked(key))
      return false
    const payload = spec.body?.(account) ?? { uid: account.uid }
    if (spec.confirm !== undefined) {
      const ok = await confirm({
        title: `${label} · ${account.label}`,
        description: typeof spec.confirm === 'string'
          ? spec.confirm
          : spec.confirm(account),
        danger: spec.danger,
      })
      if (!ok)
        return false
    }

    return (await lock.run(key, async () => {
      const startedAt = performance.now()
      try {
        const reqConfig = spec.timeoutMs !== undefined
          ? { timeout: spec.timeoutMs }
          : undefined
        const result = await postAccountAction(spec.endpoint, payload, reqConfig)
        if (spec.id === 'test')
          testRunner.recordResult(account.channel, account.uid, result, performance.now() - startedAt)
        report(result, label, value => spec.describe?.(value, account) ?? null)
        return true
      }
      catch (error) {
        if (spec.id === 'test')
          testRunner.recordError(account.channel, account.uid, error, performance.now() - startedAt)
        toast.error(`${label}失败`, {
          description: error instanceof ApiError
            ? error.message
            : '未知错误',
        })
        return false
      }
      finally {
        await invalidate(account.channel)
      }
    })) ?? false
  }

  /** 行忙碌态的唯一判定：与 runAction 写入的 3 段 key 对齐 */
  function isBusyFor(channel: ChannelId, uid: string): boolean {
    return isBusy(lock.pending.value, channel, uid)
  }

  /**
   * 批量动作：逐个账号加同一把行锁再下发，失败不中断其余账号。
   * body 由 spec 决定（启用/停用会按当前状态取反），批量期间对应行的按钮同步禁用。
   */
  async function runBatch(spec: ActionSpec, targets: NormalizedAccount[]): Promise<{ success: number, total: number }> {
    let success = 0
    let channel: ChannelId | null = null
    const reqConfig = spec.timeoutMs !== undefined
      ? { timeout: spec.timeoutMs }
      : undefined
    for (const account of targets) {
      const payload = spec.body?.(account) ?? { uid: account.uid }
      const key = actionKey(account.channel, account.uid, spec.id)
      if (lock.isLocked(key))
        continue
      channel = account.channel
      const label = labelOf(spec, account)
      await lock.run(key, async () => {
        try {
          const result = await postAccountAction(spec.endpoint, payload, reqConfig)
          const failure = describeFailure(result)
          if (failure !== null && failure !== '') {
            toast.error(`${account.label}「${label}」未成功`, { description: failure })
            return false
          }
          success += 1
          return true
        }
        catch (error) {
          toast.error(`${account.label}「${label}」失败`, {
            description: error instanceof ApiError
              ? error.message
              : '未知错误',
          })
          return false
        }
      })
    }
    if (channel !== null)
      await invalidate(channel)
    return { success, total: targets.length }
  }

  async function runToolbar(spec: ToolbarSpec, channel: ChannelId): Promise<boolean> {
    if (busyBatch.value !== null)
      return false
    if (spec.confirm !== undefined && spec.confirm !== '') {
      const ok = await confirm({ title: spec.label, description: spec.confirm, danger: spec.danger })
      if (!ok)
        return false
    }
    busyBatch.value = spec.id
    try {
      const reqConfig = spec.timeoutMs !== undefined
        ? { timeout: spec.timeoutMs }
        : undefined
      const result = spec.method === 'GET'
        ? await apiGet(spec.endpoint, reqConfig)
        : await postAccountAction(spec.endpoint, spec.body?.() ?? {}, reqConfig)
      report(result, spec.label, spec.describe)
      return true
    }
    catch (error) {
      toast.error(`${spec.label}失败`, {
        description: error instanceof ApiError
          ? error.message
          : '未知错误',
      })
      return false
    }
    finally {
      busyBatch.value = null
      if (spec.method !== 'GET')
        await invalidate(channel)
    }
  }

  /** 抽屉里的就地编辑（备注/出口/任务/产品线）：同一个接口形态，只需给 endpoint 与 body */
  async function runRaw(
    endpoint: string,
    body: Record<string, unknown>,
    channel: ChannelId,
    label: string,
  ): Promise<boolean> {
    try {
      const result = await postAccountAction(endpoint, body)
      report(result, label)
      return true
    }
    catch (error) {
      toast.error(`${label}失败`, {
        description: error instanceof ApiError
          ? error.message
          : '未知错误',
      })
      return false
    }
    finally {
      await invalidate(channel)
    }
  }

  return {
    pending: lock.pending,
    isLocked: lock.isLocked,
    isAccountBusy: isBusyFor,
    runBatch,
    busyBatch,
    runAction,
    runToolbar,
    runRaw,
    testResults: testRunner.results,
    testBatch: testRunner.batch,
    runTestBatch: testRunner.runTestBatch,
    stopTestBatch: testRunner.stopTestBatch,
    retryFailedTests: testRunner.retryFailed,
    clearTestSummary: testRunner.clearSummary,
  }
}
