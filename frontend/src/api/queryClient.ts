import { QueryCache, QueryClient } from '@tanstack/vue-query'
import { notifyError } from './errorNotifier'
import { ApiError } from './errors'
import { queryKeys } from './queryKeys'

/**
 * 重试策略：4xx（含 401/403/404）与断连态一律不重试；
 * 其余瞬态 5xx / 未知网络抖动最多重试 1 次。
 */
export function shouldRetry(failureCount: number, error: unknown): boolean {
  if (error instanceof ApiError) {
    if (error.isNetworkError || error.isClientError) {
      return false
    }
  }
  return failureCount < 1
}

export const queryClient = new QueryClient({
  queryCache: new QueryCache({
    onError: (error, query) => {
      // 探活失败由断连横幅表达，不再叠一条 Toast（否则后端一断就刷屏）
      if (query.queryKey[0] === queryKeys.health[0]) {
        return
      }
      // 401 交给登录弹窗、断连交给横幅；这里只兜住真正需要提示的失败
      notifyError(error)
    },
  }),
  defaultOptions: {
    queries: {
      staleTime: 15_000,
      gcTime: 5 * 60_000,
      refetchOnWindowFocus: true,
      // 标签页切后台即暂停轮询，切回前台由 refetchOnWindowFocus 立即补拉
      refetchIntervalInBackground: false,
      retry: shouldRetry,
    },
    mutations: {
      retry: 0,
    },
  },
})
