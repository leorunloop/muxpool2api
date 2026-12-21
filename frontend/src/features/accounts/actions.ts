import type { NormalizedAccount } from './types'

/**
 * 行操作声明式描述：渠道适配器只声明「打哪个接口、传什么 body、怎么解释结果」，
 * 执行、锁、loading、toast 全部由组件统一处理。
 */
export interface ActionSpec {
  id: string
  /** 文案可依赖账号当前状态（如 启用/停用 二合一） */
  label: string | ((account: NormalizedAccount) => string)
  endpoint: string
  /** 单行长耗时动作（如最小会话测试）可单独放宽请求超时（毫秒） */
  timeoutMs?: number
  /** 默认 body；返回 null 表示该动作对该账号不可用 */
  body?: (account: NormalizedAccount) => Record<string, unknown> | null
  /** 需要二次确认时的文案 */
  confirm?: (account: NormalizedAccount) => string
  danger?: boolean
  /** 结果 → toast 文案；null 表示静默成功 */
  describe?: (result: unknown, account: NormalizedAccount) => string | null
}

/** 工具栏批量动作（不针对单账号） */
export interface ToolbarSpec {
  id: string
  label: string
  endpoint: string
  /** 默认 POST；只读探测类动作可声明为 GET */
  method?: 'GET' | 'POST'
  /** 批量长耗时动作（如全员签到）可单独放宽请求超时（毫秒） */
  timeoutMs?: number
  /** 无后端批量接口时，按单账号 ActionSpec.id 对当前渠道全部目标账号批量执行 */
  batchActionId?: string
  body?: () => Record<string, unknown>
  confirm?: string
  danger?: boolean
  describe?: (result: unknown) => string | null
}

type Json = Record<string, unknown>

function asJson(value: unknown): Json | null {
  return typeof value === 'object' && value !== null
    ? value as Json
    : null
}

/** 读 `{ok:false, message|error}` 这条后端惯例，失败时给统一文案 */
export function describeFailure(result: unknown): string | null {
  const json = asJson(result)
  if (!json || json.ok !== false)
    return null
  const message = json.message ?? json.error
  return typeof message === 'string' && message.trim()
    ? message
    : '操作未成功'
}

/** 提取批量结果中失败项的去重原因（最多保留前两条，避免 toast 过长） */
function extractFailureReasons(results: Json[]): string[] {
  const reasons: string[] = []
  const seen = new Set<string>()
  for (const item of results) {
    if (item.ok !== false)
      continue
    const raw = item.message ?? item.error
    const text = typeof raw === 'string'
      ? raw.trim()
      : ''
    if (!text || seen.has(text))
      continue
    seen.add(text)
    reasons.push(text)
    if (reasons.length >= 2)
      break
  }
  return reasons
}

/** 判断 `{results:[{ok}]}` 批量结果的整体状态（用于决定 toast 级别） */
export function resultsSeverity(result: unknown): 'success' | 'warning' | 'error' | null {
  const json = asJson(result)
  const results = Array.isArray(json?.results)
    ? json.results as Json[]
    : []
  if (!results.length)
    return null
  const ok = results.filter(item => item.ok !== false).length
  if (ok === results.length)
    return 'success'
  if (ok === 0)
    return 'error'
  return 'warning'
}

/** `{results:[{ok}]}` 批量结果统计（失败时透出具体原因） */
export function describeResults(result: unknown, noun: string): string {
  const json = asJson(result)
  const results = Array.isArray(json?.results)
    ? json.results as Json[]
    : []
  if (!results.length) {
    const status = json?.status
    if (typeof status === 'string') {
      const message = typeof json?.message === 'string'
        ? json.message
        : ''
      const reward = typeof json?.reward === 'string'
        ? json.reward
        : ''
      if (status === 'ok') {
        return `${noun}成功${reward
          ? `：${reward}`
          : ''}`
      }
      if (status === 'already')
        return message || '今日已签到'
      return message || `${noun}未成功`
    }
    return `${noun}完成`
  }
  const ok = results.filter(item => item.ok !== false).length
  const failed = results.length - ok
  if (failed > 0) {
    const reasons = extractFailureReasons(results)
    const detail = reasons.length > 0
      ? `（${reasons.join('；')}）`
      : ''
    return `${noun}完成：成功 ${ok}，失败 ${failed}${detail}`
  }
  if (results.length === 1) {
    const msg = typeof results[0]?.message === 'string'
      ? results[0].message.trim()
      : ''
    if (msg)
      return msg
  }
  return `${noun}完成：${ok} 个全部成功`
}

export const okMessage = (noun: string) => (result: unknown) => describeFailure(result) ?? `${noun}成功`

export const resultMessage = (noun: string) => (result: unknown) => describeFailure(result) ?? describeResults(result, noun)

/** 最小会话测试的统一结果文案：优先透出后端 message（含耗时/模型/回复或真实错误） */
export function testMessage(result: unknown): string {
  const failure = describeFailure(result)
  if (failure !== null)
    return failure
  const json = asJson(result)
  const msg = typeof json?.message === 'string'
    ? json.message.trim()
    : ''
  if (msg)
    return msg
  const parts: string[] = []
  const latency = typeof json?.latency_ms === 'number'
    ? json.latency_ms
    : typeof json?.latencyMs === 'number'
      ? json.latencyMs
      : null
  if (latency !== null) {
    parts.push(latency >= 1000
      ? `${(latency / 1000).toFixed(1)}s`
      : `${Math.round(latency)}ms`)
  }
  const model = typeof json?.model === 'string'
    ? json.model.trim()
    : ''
  if (model)
    parts.push(model)
  const reply = typeof json?.reply === 'string'
    ? json.reply.trim()
    : ''
  if (reply)
    parts.push(`回复: ${reply}`)
  return parts.length > 0
    ? `对话测试通过（${parts.join(' · ')}）`
    : '对话测试通过'
}

/** 各渠道 upload/import 弹窗的差异只在接口与提示文案，统一在这里描述 */
export interface OAuthManualCallbackSpec {
  endpoint: string
  /** 传给后端的回调字段名（如 callback_url / callback） */
  fieldKey: string
  placeholder?: string
  /** true 表示提交后直接入池完成；false 表示中转后继续轮询 */
  completesDirectly?: boolean
}

export interface OAuthSpec {
  pollEndpoint: string
  cancelEndpoint?: string
  /** 远程访问或自动回调失败时，允许手动粘贴回调 URL 完成授权 */
  manualCallback?: OAuthManualCallbackSpec
  /** 首轮响应里可能出现授权链接的字段 */
  urlFields?: string[]
  /** 首轮响应里可能出现会话标识的字段（回传时沿用同名字段） */
  idFields?: string[]
  /** 首轮响应里可能直接携带的二维码图片（data URI），优先于按 urlFields 本地编码 */
  imageFields?: string[]
  /** 轮询结果的「完成」取值 */
  doneValues?: string[]
  intervalMs?: number
  timeoutMs?: number
}

export interface ImportField {
  key: string
  label: string
  placeholder?: string
  required?: boolean
  type?: 'text' | 'password' | 'textarea'
}

export interface ImportKind {
  id: string
  label: string
  description: string
  endpoint: string
  /** json=粘贴 JSON / secret=粘贴密钥 / oauth=扫码授权 / scan=本机扫描 */
  mode?: 'json' | 'secret' | 'oauth' | 'scan'
  /** secret 模式的表单字段（直接作为 body 提交） */
  fields?: ImportField[]
  /** oauth 模式的轮询配置 */
  oauth?: OAuthSpec
  /** scan 模式是否允许填写目录 */
  dir?: { key: string, label: string, placeholder?: string }
  /** 与表单字段一起提交的固定字段（如 realm） */
  extraBody?: Record<string, unknown>
}
