import type { AxiosError, AxiosInstance, AxiosRequestConfig } from 'axios'
import type { ApiError } from './errors'
import axios from 'axios'
import { networkApiError, toApiError } from './errors'
import { getPanelToken, PANEL_TOKEN_HEADER } from './session'

export type UnauthorizedHandler = (error: ApiError) => void

let unauthorizedHandler: UnauthorizedHandler | null = null
let unauthorizedHandled = false

/**
 * 401 统一接管的注入点（禁止引入 mitt 之类全局事件总线）。
 * 并发 401 只回调一次：登录弹窗不会叠出多个，其它受阻请求等登录后统一重取。
 */
export function setUnauthorizedHandler(handler: UnauthorizedHandler | null): void {
  unauthorizedHandler = handler
  unauthorizedHandled = false
}

/** 登录成功后调用，重新允许下一次 401 触发登录弹窗。 */
export function resetUnauthorizedGuard(): void {
  unauthorizedHandled = false
}

/**
 * 401 的唯一下游入口：axios 拦截器与 stream.ts 的 fetch 通道都调它，
 * 两条通道共用同一个防重入开关与同一个 handler。
 */
export function notifyUnauthorized(error: ApiError): void {
  if (!unauthorizedHandler || unauthorizedHandled) {
    return
  }
  unauthorizedHandled = true
  unauthorizedHandler(error)
}

export const http: AxiosInstance = axios.create({
  // 同源访问：开发期由 Vite 代理 20 个前缀，生产期挂 /next/ 也仍是同源
  withCredentials: true,
  timeout: 60_000,
  headers: { Accept: 'application/json' },
})

http.interceptors.request.use((config) => {
  const token = getPanelToken()
  if (token !== null && token !== '') {
    config.headers.set(PANEL_TOKEN_HEADER, token)
  }
  return config
})

http.interceptors.response.use(
  response => response,
  async (error: AxiosError) => {
    const status = error.response?.status ?? 0
    const apiError = status === 0
      ? networkApiError(error.message)
      : toApiError(error.response?.data, status)
    if (apiError.isAuthError) {
      notifyUnauthorized(apiError)
    }
    return Promise.reject(apiError)
  },
)

/** 统一请求入口：返回已解包的数据，失败一律是 ApiError。 */
export async function request<T>(config: AxiosRequestConfig): Promise<T> {
  const response = await http.request<T>(config)
  return response.data
}

export async function apiGet<T>(url: string, config: AxiosRequestConfig = {}): Promise<T> {
  return request<T>({ ...config, url, method: 'GET' })
}

export async function apiPost<T>(url: string, body?: unknown, config: AxiosRequestConfig = {}): Promise<T> {
  return request<T>({
    ...config,
    url,
    method: 'POST',
    data: body,
  })
}

export async function apiPut<T>(url: string, body?: unknown, config: AxiosRequestConfig = {}): Promise<T> {
  return request<T>({
    ...config,
    url,
    method: 'PUT',
    data: body,
  })
}

export async function apiDelete<T>(url: string, config: AxiosRequestConfig = {}): Promise<T> {
  return request<T>({ ...config, url, method: 'DELETE' })
}
