import { reactive } from 'vue'

export interface ConfirmOptions {
  title: string
  description?: string
  confirmText?: string
  cancelText?: string
  danger?: boolean
}

interface ConfirmState extends ConfirmOptions {
  open: boolean
  resolve: ((value: boolean) => void) | null
}

/** 全局确认框：返回 Promise，业务代码可以 `if (!await confirm(...)) return` */
export const confirmState = reactive<ConfirmState>({
  open: false,
  title: '',
  description: '',
  confirmText: '确认',
  cancelText: '取消',
  danger: false,
  resolve: null,
})

export async function confirm(options: ConfirmOptions): Promise<boolean> {
  if (confirmState.open) {
    confirmState.resolve?.(false)
  }
  confirmState.title = options.title
  confirmState.description = options.description ?? ''
  confirmState.confirmText = options.confirmText ?? '确认'
  confirmState.cancelText = options.cancelText ?? '取消'
  confirmState.danger = options.danger ?? false
  confirmState.open = true
  return new Promise<boolean>((resolve) => {
    confirmState.resolve = resolve
  })
}

export function settleConfirm(value: boolean): void {
  confirmState.resolve?.(value)
  confirmState.resolve = null
  confirmState.open = false
}
