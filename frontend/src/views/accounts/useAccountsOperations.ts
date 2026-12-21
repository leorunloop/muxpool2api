import type { ComputedRef, Ref } from 'vue'
import type { TestBatchState } from '@/composables/useAccountTestRunner'
import type { ActionSpec, ToolbarSpec } from '@/features/accounts/actions'
import type { ChannelAdapter } from '@/features/accounts/adapters/base'
import type { NormalizedAccount } from '@/features/accounts/types'
import type { ChannelId } from '@/types/api'
import { toast } from 'vue-sonner'
import { confirm } from '@/components/common/confirm-dialog/useConfirm'

/** 账号池的批量与字段动作：把「选中 → 确认 → 下发」的编排从视图里拿出来。 */
export function useAccountsOperations(ctx: {
  adapter: ComputedRef<ChannelAdapter | undefined>
  accounts: ComputedRef<NormalizedAccount[]>
  selected: Ref<string[]>
  runAction: (spec: ActionSpec, account: NormalizedAccount) => Promise<boolean>
  runToolbar: (spec: ToolbarSpec, channel: ChannelId) => Promise<boolean>
  runRaw: (endpoint: string, body: Record<string, unknown>, channel: ChannelId, label: string) => Promise<boolean>
  runBatch: (spec: ActionSpec, targets: NormalizedAccount[]) => Promise<{ success: number, total: number }>
  runTestBatch: (spec: ActionSpec, targets: NormalizedAccount[], channel: ChannelId, concurrency?: number) => Promise<TestBatchState | null>
}) {
  const { adapter, accounts, selected, runAction, runToolbar, runRaw, runBatch, runTestBatch } = ctx

  function onRunAction(spec: ActionSpec, account: NormalizedAccount): void {
    void runAction(spec, account)
  }

  async function onRunToolbar(spec: ToolbarSpec): Promise<void> {
    const current = adapter.value
    if (current === undefined)
      return
    if (spec.batchActionId !== undefined && spec.batchActionId !== '') {
      const action = current.actions.find(item => item.id === spec.batchActionId)
      if (!action)
        return
      if (spec.batchActionId === 'test') {
        const targets = accounts.value
          .filter(account => account.enabled)
          .slice(0, 100)
        if (targets.length === 0) {
          toast.info('当前渠道没有已启用的账号可测试')
          return
        }
        void runTestBatch(action, targets, current.id)
        return
      }
      const targets = accounts.value
        .filter((account) => {
          if (spec.batchActionId === 'enable')
            return !account.enabled
          if (spec.batchActionId === 'disable')
            return account.enabled
          return true
        })
        .slice(0, 100)
      if (targets.length === 0) {
        toast.info(spec.batchActionId === 'enable'
          ? '当前渠道账号已全部启用'
          : spec.batchActionId === 'disable'
            ? '当前渠道账号已全部停用'
            : '当前渠道没有可操作的账号')
        return
      }
      if (spec.confirm !== undefined && spec.confirm !== '') {
        const ok = await confirm({
          title: spec.label,
          description: spec.confirm,
          danger: spec.danger,
        })
        if (ok !== true)
          return
      }
      const result = await runBatch(action, targets)
      toast.success(`${spec.label}完成：${result.success}/${result.total}`)
      return
    }
    void runToolbar(spec, current.id)
  }

  async function onSaveField(endpoint: string, body: Record<string, unknown>, label: string): Promise<void> {
    if (adapter.value === undefined)
      return
    await runRaw(endpoint, body, adapter.value.id, label)
  }

  /** 批量操作逐个下发（后端没有批量接口），最多 100 个防误触；锁与 body 由 composable 统一处理 */
  async function onRunBatch(spec: ActionSpec): Promise<void> {
    const targets = accounts.value
      .filter(account => selected.value.includes(account.uid))
      .slice(0, 100)
    const [first] = targets
    if (first === undefined)
      return
    if (spec.id === 'test') {
      selected.value = []
      void runTestBatch(spec, targets, first.channel)
      return
    }
    const label = typeof spec.label === 'function'
      ? spec.label(first)
      : spec.label
    const ok = await confirm({
      title: `${label} ${targets.length} 个账号`,
      description: `将对选中的 ${targets.length} 个账号执行「${label}」，继续？`,
      danger: spec.danger,
    })
    if (ok !== true)
      return
    const result = await runBatch(spec, targets)
    toast.success(`${label}完成：${result.success}/${result.total}`)
    selected.value = []
  }

  return {
    onRunAction,
    onRunToolbar,
    onSaveField,
    onRunBatch,
  }
}
