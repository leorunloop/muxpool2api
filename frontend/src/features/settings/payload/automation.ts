import type { AutomationSettings } from '../types'
import { num, numberError, utf8Bytes } from './shared'

// ------------------------------------------------------------------ 任务与打卡
export interface ScheduleFormState {
  checkin: string
  travel: string
  keepalive: string
  cat: string
  dailyChat: string
}

export interface AutomationFormState {
  creditsRefreshHours: string
  schedule: ScheduleFormState
  dailyActivity: boolean
  dailyChatWeb: boolean
  dailyChatStartupCatchup: boolean
  dailyChatWebFallbackActivity: boolean
  dailyChatWebRandomPrompt: boolean
  dailyChatBudget: string
  dailyChatWebTimeout: string
  dailyChatWebRetryBackoff: string
  dailyChatWebConcurrency: string
  dailyChatModelsText: string
  dailyChatWebPromptsText: string
}

export interface AutomationValidationLimits {
  dailyChatBudgetMax: number
  dailyChatWebTimeoutMax: number
  dailyChatWebRetryBackoffMax: number
  dailyChatWebConcurrencyMax: number
  dailyChatModelsMax: number
  dailyChatWebPromptsMax: number
}

export const DAILY_CHAT_TIME_PATTERN = /^([01]\d|2[0-3]):[0-5]\d$/
export const DAILY_CHAT_MODEL_PATTERN = /^[\w.:-]+$/
export const MAX_DAILY_CHAT_PROMPT_BYTES = 200

export function automationFormFrom(settings: AutomationSettings): AutomationFormState {
  return {
    creditsRefreshHours: num(settings.creditsRefreshHours),
    schedule: {
      checkin: settings.schedule.checkin.join(', '),
      travel: settings.schedule.travel.join(', '),
      keepalive: settings.schedule.keepalive.join(', '),
      cat: settings.schedule.cat.join(', '),
      dailyChat: settings.schedule.dailyChat.join('\n'),
    },
    dailyActivity: settings.dailyActivity,
    dailyChatWeb: settings.dailyChatWeb,
    dailyChatStartupCatchup: settings.dailyChatStartupCatchup,
    dailyChatWebFallbackActivity: settings.dailyChatWebFallbackActivity,
    dailyChatWebRandomPrompt: settings.dailyChatWebRandomPrompt,
    dailyChatBudget: num(settings.dailyChatBudget),
    dailyChatWebTimeout: num(settings.dailyChatWebTimeout),
    dailyChatWebRetryBackoff: num(settings.dailyChatWebRetryBackoff),
    dailyChatWebConcurrency: num(settings.dailyChatWebConcurrency),
    dailyChatModelsText: settings.dailyChatModels.join('\n'),
    dailyChatWebPromptsText: settings.dailyChatWebPrompts.join('\n'),
  }
}

export function automationSignature(form: AutomationFormState): string {
  return JSON.stringify(form)
}

/** 逗号/空格/换行分隔的小时列表；返回去重升序结果，非法项保留原样以便校验报错。 */
export function parseHoursText(text: string): { hours: number[], invalid: string[] } {
  const tokens = text.split(/[\s,，]+/).map(item => item.trim()).filter(item => item !== '')
  const hours: number[] = []
  const invalid: string[] = []
  for (const token of tokens) {
    if (!/^\d{1,2}$/.test(token)) {
      invalid.push(token)
      continue
    }
    const value = Number(token)
    if (value < 0 || value > 23) {
      invalid.push(token)
      continue
    }
    hours.push(value)
  }
  return {
    hours: [
      ...new Set(hours),
    ].sort((a, b) => a - b),
    invalid,
  }
}

export function parseDailyChatText(text: string): { times: string[], invalid: string[] } {
  const tokens = text.split(/[\s,，;；]+/).map(item => item.trim()).filter(item => item !== '')
  const times: string[] = []
  const invalid: string[] = []
  for (const token of tokens) {
    if (!DAILY_CHAT_TIME_PATTERN.test(token)) {
      invalid.push(token)
      continue
    }
    times.push(token)
  }
  return {
    times: [
      ...new Set(times),
    ].sort(),
    invalid,
  }
}

export function splitLines(text: string): string[] {
  return text.split(/\r?\n/).map(item => item.trim()).filter(item => item !== '')
}

/** 模型列表：去重保序。 */
export function uniqueLines(lines: string[]): string[] {
  return [
    ...new Set(lines),
  ]
}

export function validateAutomationSettings(
  form: AutomationFormState,
  limits: Partial<AutomationValidationLimits> = {},
): Record<string, string> {
  const budgetMax = limits.dailyChatBudgetMax ?? 7200
  const timeoutMax = limits.dailyChatWebTimeoutMax ?? 3600
  const backoffMax = limits.dailyChatWebRetryBackoffMax ?? 60
  const concurrencyMax = limits.dailyChatWebConcurrencyMax ?? 10
  const modelsMax = limits.dailyChatModelsMax ?? 8
  const promptsMax = limits.dailyChatWebPromptsMax ?? 500
  const errors: Record<string, string> = {}
  const hours = [
    'checkin',
    'travel',
    'keepalive',
    'cat',
  ] as const
  for (const key of hours) {
    const parsed = parseHoursText(form.schedule[key])
    if (parsed.invalid.length > 0) {
      errors[`schedule.${key}`] = `仅支持 0–23 的整数小时：${parsed.invalid.join('、')}`
    }
    else if (parsed.hours.length === 0) {
      errors[`schedule.${key}`] = '至少填写一个小时'
    }
  }
  const chat = parseDailyChatText(form.schedule.dailyChat)
  if (chat.invalid.length > 0) {
    errors['schedule.daily_chat'] = `时间需为 HH:MM：${chat.invalid.join('、')}`
  }
  else if (chat.times.length > 24) {
    errors['schedule.daily_chat'] = '最多 24 个时间点'
  }
  const refresh = numberError(form.creditsRefreshHours, 0, 720)
  if (refresh !== '') {
    errors.credits_refresh_hours = refresh
  }
  const budget = numberError(form.dailyChatBudget, 0, budgetMax, true)
  if (budget !== '') {
    errors.daily_chat_budget = budget
  }
  const timeout = numberError(form.dailyChatWebTimeout, 1, timeoutMax, true)
  if (timeout !== '') {
    errors.daily_chat_web_timeout = timeout
  }
  const backoff = numberError(form.dailyChatWebRetryBackoff, 0, backoffMax, true)
  if (backoff !== '') {
    errors.daily_chat_web_retry_backoff = backoff
  }
  const concurrency = numberError(form.dailyChatWebConcurrency, 1, concurrencyMax, true)
  if (concurrency !== '') {
    errors.daily_chat_web_concurrency = concurrency
  }
  const models = splitLines(form.dailyChatModelsText)
  if (models.length > modelsMax) {
    errors.daily_chat_models = `最多 ${modelsMax} 个候选模型`
  }
  else {
    const bad = models.filter(item => item.length > 64 || !DAILY_CHAT_MODEL_PATTERN.test(item))
    if (bad.length > 0) {
      errors.daily_chat_models = `模型 id 只支持字母数字与 ._:-（≤64 字符）：${bad.slice(0, 3).join('、')}`
    }
  }
  const prompts = splitLines(form.dailyChatWebPromptsText)
  if (prompts.length > promptsMax) {
    errors.daily_chat_web_prompts = `最多 ${promptsMax} 条提示词`
  }
  else {
    const tooLong = prompts.filter(item => utf8Bytes(item) > MAX_DAILY_CHAT_PROMPT_BYTES)
    if (tooLong.length > 0) {
      errors.daily_chat_web_prompts = `每条提示词不超过 ${MAX_DAILY_CHAT_PROMPT_BYTES} 字节（中文约 66 字）`
    }
  }
  return errors
}

function scheduleValues(form: ScheduleFormState): Record<string, unknown> {
  return {
    checkin: parseHoursText(form.checkin).hours,
    travel: parseHoursText(form.travel).hours,
    keepalive: parseHoursText(form.keepalive).hours,
    cat: parseHoursText(form.cat).hours,
    daily_chat: parseDailyChatText(form.dailyChat).times,
  }
}

function scheduleSignature(form: ScheduleFormState): string {
  return JSON.stringify(scheduleValues(form))
}

/** 只提交变更字段；schedule 变更且勾选时附带顶层 restart_scheduler。 */
export function buildAutomationPatch(
  current: AutomationFormState,
  baseline: AutomationFormState,
  options: { restartScheduler?: boolean } = {},
): Record<string, unknown> {
  const patch: Record<string, unknown> = {}
  if (current.creditsRefreshHours.trim() !== baseline.creditsRefreshHours.trim()) {
    patch.credits_refresh_hours = Number(current.creditsRefreshHours)
  }
  const booleans = [
    'dailyActivity',
    'dailyChatWeb',
    'dailyChatStartupCatchup',
    'dailyChatWebFallbackActivity',
    'dailyChatWebRandomPrompt',
  ] as const
  const booleanKeys: Record<typeof booleans[number], string> = {
    dailyActivity: 'daily_activity',
    dailyChatWeb: 'daily_chat_web',
    dailyChatStartupCatchup: 'daily_chat_startup_catchup',
    dailyChatWebFallbackActivity: 'daily_chat_web_fallback_activity',
    dailyChatWebRandomPrompt: 'daily_chat_web_random_prompt',
  }
  for (const key of booleans) {
    if (current[key] !== baseline[key]) {
      patch[booleanKeys[key]] = current[key]
    }
  }
  const numeric = [
    ['dailyChatBudget', 'daily_chat_budget'],
    ['dailyChatWebTimeout', 'daily_chat_web_timeout'],
    ['dailyChatWebRetryBackoff', 'daily_chat_web_retry_backoff'],
    ['dailyChatWebConcurrency', 'daily_chat_web_concurrency'],
  ] as const
  for (const [key, field] of numeric) {
    if (current[key].trim() !== baseline[key].trim()) {
      patch[field] = Number(current[key])
    }
  }
  if (current.dailyChatModelsText.trim() !== baseline.dailyChatModelsText.trim()) {
    patch.daily_chat_models = uniqueLines(splitLines(current.dailyChatModelsText))
  }
  if (current.dailyChatWebPromptsText.trim() !== baseline.dailyChatWebPromptsText.trim()) {
    patch.daily_chat_web_prompts = splitLines(current.dailyChatWebPromptsText)
  }
  if (scheduleSignature(current.schedule) !== scheduleSignature(baseline.schedule)) {
    patch.schedule = scheduleValues(current.schedule)
    if (options.restartScheduler === true) {
      patch.restart_scheduler = true
    }
  }
  return patch
}
