export interface ApiErrorInit {
  status: number
  message: string
  code?: string | number | null
  isNetworkError?: boolean
  raw?: unknown
  cause?: unknown
}

/** 归一化后的统一错误类型：所有网络层失败都收敛成它。 */
export class ApiError extends Error {
  readonly status: number
  readonly code: string | number | null
  readonly isNetworkError: boolean
  readonly raw: unknown

  constructor(init: ApiErrorInit) {
    super(init.message, init.cause === undefined
      ? undefined
      : { cause: init.cause })
    this.name = 'ApiError'
    this.status = init.status
    this.code = init.code ?? null
    this.isNetworkError = init.isNetworkError ?? false
    this.raw = init.raw ?? null
  }

  /** 401：交给登录弹窗接管，业务层不再弹通用错误。 */
  get isAuthError(): boolean {
    return this.status === 401
  }

  get isClientError(): boolean {
    return this.status >= 400 && this.status < 500
  }

  /** 4xx 与断连态不重试（queryClient 的 retry 判定依据）。 */
  get isRetryable(): boolean {
    return !this.isNetworkError && !this.isClientError && this.status > 0
  }

  toJSON(): Record<string, unknown> {
    return {
      name: this.name,
      status: this.status,
      code: this.code,
      message: this.message,
      isNetworkError: this.isNetworkError,
    }
  }
}

const STATUS_TEXT: Record<number, string> = {
  400: '请求参数有误',
  401: '需要登录后才能继续',
  403: '没有访问权限',
  404: '请求的资源不存在',
  409: '资源状态冲突',
  413: '请求体过大',
  429: '请求过于频繁，请稍后重试',
  500: '后端服务内部错误',
  502: '上游服务异常',
  503: '服务暂时不可用',
  504: '上游服务超时',
}

export function describeStatus(status: number): string {
  const known = STATUS_TEXT[status]
  if (known !== undefined) {
    return known
  }
  if (status >= 500) {
    return `服务异常（HTTP ${status}）`
  }
  if (status >= 400) {
    return `请求失败（HTTP ${status}）`
  }
  return '请求未能完成'
}

function asRecord(input: unknown): Record<string, unknown> | null {
  return typeof input === 'object' && input !== null && !Array.isArray(input)
    ? input as Record<string, unknown>
    : null
}

function asText(input: unknown): string | null {
  if (typeof input === 'string') {
    const text = input.trim()
    return text === ''
      ? null
      : text
  }
  if (typeof input === 'number' && Number.isFinite(input)) {
    return String(input)
  }
  return null
}

/** `error` 字段既可能是字符串，也可能是 `{message, type, code}` 对象。 */
function fromErrorField(value: unknown): string | null {
  const direct = asText(value)
  if (direct !== null) {
    return direct
  }
  const record = asRecord(value)
  if (!record) {
    return null
  }
  return asText(record.message) ?? asText(record.detail) ?? asText(record.error)
}

/**
 * 错误文案提取器，优先级：data.error → data.message → data.detail → 纯文本 → 状态码兜底。
 * 后端 `_error()` 的真实形态是 `{"error": {"message", "type", "code"}}`。
 */
export function extractErrorMessage(payload: unknown, status = 0): string {
  const record = asRecord(payload)
  if (record) {
    const candidates: Array<unknown> = [
      record.error,
      record.message,
      record.detail,
      record.error_description,
    ]
    for (const candidate of candidates) {
      const text = candidate === record.error
        ? fromErrorField(candidate)
        : asText(candidate)
      if (text !== null) {
        return text
      }
    }
  }
  const plain = asText(payload)
  if (plain !== null) {
    return plain.length > 300
      ? `${plain.slice(0, 300)}…`
      : plain
  }
  return describeStatus(status)
}

/** 从后端错误体里抽出机器可读的错误码（type 优先，其次 code）。 */
export function extractErrorCode(payload: unknown): string | number | null {
  const record = asRecord(payload)
  if (!record) {
    return null
  }
  const nested = asRecord(record.error)
  const candidates = [
    nested?.type,
    nested?.code,
    record.type,
    record.code,
  ]
  for (const candidate of candidates) {
    if (typeof candidate === 'string' && candidate.trim() !== '') {
      return candidate
    }
    if (typeof candidate === 'number' && Number.isFinite(candidate)) {
      return candidate
    }
  }
  return null
}

/** 构造把任意未知失败归一化为 ApiError。 */
export function toApiError(input: unknown, status = 0): ApiError {
  if (input instanceof ApiError) {
    return input
  }
  const payload = asRecord(input)
  const body = payload && 'data' in payload
    ? payload.data
    : input
  const httpStatus = typeof status === 'number' && status > 0
    ? status
    : 0
  return new ApiError({
    status: httpStatus,
    message: extractErrorMessage(body, httpStatus),
    code: extractErrorCode(body),
    raw: body,
    cause: input,
  })
}

/** 网络层不可达（DNS/连接被拒/断连）统一文案，交给断连横幅接管展示。 */
export function networkApiError(detail?: string): ApiError {
  return new ApiError({
    status: 0,
    message: detail !== undefined && detail.trim() !== ''
      ? detail
      : '无法连接后端服务',
    isNetworkError: true,
  })
}

/** 主动中断（AbortController / 组件卸载）不算错误，调用方据此静默。 */
export function isAbortError(input: unknown): boolean {
  return input instanceof DOMException
    ? input.name === 'AbortError'
    : asRecord(input)?.name === 'AbortError'
}
