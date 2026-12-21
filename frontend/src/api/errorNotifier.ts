import { toast } from 'vue-sonner'
import { ApiError, isAbortError } from './errors'

type ErrorSuppressor = (error: unknown) => boolean

let suppressor: ErrorSuppressor = () => false

/**
 * 全局错误提示的抑制钩子：断连态（useHealthMonitor）与 401 各自接管，
 * 避免后端重启时满屏 Toast。用依赖注入而非全局事件总线（禁用 mitt）。
 */
export function setErrorToastSuppressor(next: ErrorSuppressor): void {
  suppressor = next
}

export function resetErrorToastSuppressor(): void {
  suppressor = () => false
}

export interface NotifyOptions {
  /** 显式静默（例如行级操作已有内联反馈）。 */
  silent?: boolean
  fallback?: string
}

/** 统一的业务错误提示入口：页面与 composable 只调它，不各自判断状态码。 */
export function notifyError(error: unknown, options: NotifyOptions = {}): void {
  if (options.silent || isAbortError(error)) {
    return
  }
  if (error instanceof ApiError) {
    // 401 交给登录弹窗、断连交给横幅，二者都不该再弹通用错误
    if (error.isAuthError || error.isNetworkError || suppressor(error)) {
      return
    }
    toast.error(error.message, { id: `api-error-${error.status}-${error.code ?? ''}` })
    return
  }
  if (suppressor(error)) {
    return
  }
  const message = error instanceof Error && error.message.trim() !== ''
    ? error.message
    : options.fallback ?? '操作失败，请稍后重试'
  toast.error(message)
}
