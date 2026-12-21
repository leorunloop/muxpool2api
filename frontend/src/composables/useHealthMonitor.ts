import type { UseQueryReturnType } from '@tanstack/vue-query'
import type { HealthResponse } from '@/types/health'
import { useQuery } from '@tanstack/vue-query'
import { computed, readonly, ref, shallowRef, watch } from 'vue'
import { toast } from 'vue-sonner'
import { setErrorToastSuppressor } from '@/api/errorNotifier'
import { ApiError } from '@/api/errors'
import { fetchHealth } from '@/api/health'
import { queryClient } from '@/api/queryClient'
import { queryKeys } from '@/api/queryKeys'

/** 轮询间隔：15s，页面切后台自动暂停（refetchIntervalInBackground: false）。 */
export const HEALTH_POLL_INTERVAL = 15_000
/** 连续失败阈值：2 次才判定断连，避免后端重启抖动误报。 */
export const HEALTH_FAILURE_THRESHOLD = 2

type HealthQuery = UseQueryReturnType<HealthResponse, Error>

/**
 * 探活状态机是**模块级单例**，副作用只在 initHealthMonitor() 里挂一次：
 * 组件无论调用多少次 useHealthMonitor()，都只是读同一份状态，
 * 不会各自注册 watch 把一次失败重复计数（曾经 3 个消费方 → 1 次失败记 3 次）。
 */
const consecutiveFailures = ref(0)
const outageActive = ref(false)
const lastSuccessAt = ref<number | null>(null)
const activeQuery = shallowRef<HealthQuery | null>(null)
let initialized = false
/** 断连阈值可被测试下调，默认 2 次。 */
let failureThreshold = HEALTH_FAILURE_THRESHOLD

type HealthProbe = (signal?: AbortSignal) => Promise<HealthResponse>

export interface HealthMonitorOptions {
  /** 探活实现，默认走真实 /health；测试可注入假探针，避免依赖网络层打桩。 */
  probe?: HealthProbe
  /** 轮询间隔（毫秒）。 */
  interval?: number
  /** 连续失败多少次判定断连。 */
  threshold?: number
}

/** 502/503/504 与连接失败都属于“后端在重启”这一类噪声，不该逐条弹 Toast。 */
export function isBackendRestartError(error: unknown): boolean {
  if (!(error instanceof ApiError)) {
    return false
  }
  return error.isNetworkError || error.status === 502 || error.status === 503 || error.status === 504
}

function suppressTransientToast(error: unknown): boolean {
  if (outageActive.value) {
    return true
  }
  // 首次探测刚失败、尚未判定断连的窗口期，同样压住 5xx 重启噪声
  return consecutiveFailures.value > 0 && isBackendRestartError(error)
}

function onProbeFailed(): void {
  consecutiveFailures.value += 1
  if (!outageActive.value && consecutiveFailures.value >= failureThreshold) {
    outageActive.value = true
  }
}

function onProbeSucceeded(stamp: number): void {
  consecutiveFailures.value = 0
  lastSuccessAt.value = stamp
  if (!outageActive.value) {
    return
  }
  outageActive.value = false
  toast.success('后端连接已恢复')
  // 恢复后静默刷新活跃查询，避免页面停留在断连期间的旧数据；排除 health 自身，防止递归
  void queryClient.invalidateQueries({
    predicate: query => query.queryKey[0] !== queryKeys.health[0],
    refetchType: 'active',
  })
}

/**
 * 唯一的初始化点：必须在组件 setup 中调用（内部用 useQuery，需要注入上下文）。
 * 幂等，重复调用不会创建第二个观察者。
 */
export function initHealthMonitor(options: HealthMonitorOptions = {}): void {
  if (initialized) {
    return
  }
  const probe = options.probe ?? fetchHealth
  failureThreshold = options.threshold ?? HEALTH_FAILURE_THRESHOLD
  const query = useQuery({
    queryKey: queryKeys.health,
    queryFn: async ({ signal }) => probe(signal),
    // 断连判定自己算，不让 query 层重试掩盖失败次数
    retry: false,
    refetchInterval: options.interval ?? HEALTH_POLL_INTERVAL,
  })
  activeQuery.value = query
  watch(() => query.error.value, (error) => {
    if (error) {
      onProbeFailed()
    }
  })
  watch(() => query.dataUpdatedAt.value, (stamp) => {
    if (stamp > 0) {
      onProbeSucceeded(stamp)
    }
  })
  setErrorToastSuppressor(suppressTransientToast)
  initialized = true
}

/** 只读视图：任意数量组件调用都安全，不产生副作用。 */
export function useHealthMonitor() {
  const health = computed<HealthResponse | undefined>(() => activeQuery.value?.data.value)
  const isChecking = computed(() => {
    const query = activeQuery.value
    return query !== null && (query.isPending.value || query.isFetching.value)
  })

  /** 断连横幅上的“立即重试”：手动触发一次，失败计数由观察者统一累加。 */
  async function retryNow(): Promise<void> {
    try {
      await activeQuery.value?.refetch()
    }
    catch {
      // 失败已由观察者计数并驱动横幅，不向上抛（避免按钮点击产生未捕获拒绝）
    }
  }

  async function refetch(): Promise<unknown> {
    return activeQuery.value?.refetch() ?? Promise.resolve()
  }

  return {
    health,
    isChecking,
    isOffline: readonly(outageActive),
    consecutiveFailures: readonly(consecutiveFailures),
    lastSuccessAt: readonly(lastSuccessAt),
    isMonitorReady: computed(() => activeQuery.value !== null),
    retryNow,
    refetch,
  }
}

/** 仅供测试：清掉单例状态，模拟一次全新启动。 */
export function resetHealthMonitorForTests(): void {
  initialized = false
  activeQuery.value = null
  failureThreshold = HEALTH_FAILURE_THRESHOLD
  consecutiveFailures.value = 0
  outageActive.value = false
  lastSuccessAt.value = null
}
