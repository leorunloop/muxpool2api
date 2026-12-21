import { describe, expect, it } from 'vitest'
import { normalizeAutomationSettings } from '@/features/settings/normalize'
import {
  automationFormFrom,
  buildAutomationPatch,
  validateAutomationSettings,
} from '@/features/settings/payload'

const RAW = {
  credits_refresh_hours: 12,
  schedule: {
    checkin: [9, 21],
    travel: [9, 21],
    keepalive: [22],
    cat: [1],
    daily_chat: [],
    daily_chat_effective: ['09:17', '21:17'],
    daily_chat_random: true,
  },
  daily_activity: true,
  daily_chat_web: true,
  daily_chat_startup_catchup: true,
  daily_chat_web_fallback_activity: false,
  daily_chat_web_random_prompt: false,
  daily_chat_budget: 600,
  daily_chat_budget_default: 600,
  daily_chat_budget_max: 7200,
  daily_chat_web_timeout: 120,
  daily_chat_web_timeout_default: 120,
  daily_chat_web_timeout_max: 3600,
  daily_chat_web_retry_backoff: 5,
  daily_chat_web_retry_backoff_default: 5,
  daily_chat_web_retry_backoff_max: 60,
  daily_chat_models: [],
  daily_chat_models_max: 8,
  daily_chat_web_prompts: [],
  daily_chat_web_prompts_max: 500,
  daily_chat_web_builtin_prompts: ['周末去哪', '吃什么好'],
}

describe('设置 · 任务与打卡 · 归一化', () => {
  it('读取排程、随机生效时间与内置词库', () => {
    const settings = normalizeAutomationSettings(RAW)
    expect(settings.schedule.checkin).toEqual([9, 21])
    expect(settings.schedule.dailyChat).toEqual([])
    expect(settings.schedule.dailyChatRandom).toBe(true)
    expect(settings.schedule.dailyChatEffective).toEqual(['09:17', '21:17'])
    expect(settings.dailyChatModelsMax).toBe(8)
    expect(settings.dailyChatWebBuiltinPrompts).toEqual(['周末去哪', '吃什么好'])
  })

  it('缺省回退默认值', () => {
    const settings = normalizeAutomationSettings({})
    expect(settings.creditsRefreshHours).toBe(12)
    expect(settings.dailyChatBudget).toBe(600)
    expect(settings.dailyChatWebTimeout).toBe(120)
    expect(settings.dailyChatWebRetryBackoff).toBe(5)
    expect(settings.schedule.checkin).toEqual([9, 21])
    expect(settings.dailyChatWebPromptsMax).toBe(500)
  })
})

describe('设置 · 任务与打卡 · 校验', () => {
  const form = () => automationFormFrom(normalizeAutomationSettings(RAW))

  it('小时列表允许逗号/空格分隔并去重升序', () => {
    const current = form()
    current.schedule.checkin = '21, 9 9'
    expect(validateAutomationSettings(current)['schedule.checkin']).toBeUndefined()
  })

  it('小时越界或为空时报字段错误', () => {
    const current = form()
    current.schedule.checkin = '24'
    current.schedule.keepalive = ''
    const errors = validateAutomationSettings(current)
    expect(errors['schedule.checkin']).toContain('0–23')
    expect(errors['schedule.keepalive']).toContain('至少')
  })

  it('hH:MM 格式与模型/提示词边界', () => {
    const current = form()
    current.schedule.dailyChat = '9:5\n09:30'
    current.dailyChatModelsText = 'bad model\nok-model_1'
    current.dailyChatWebPromptsText = '好'.repeat(67)
    const errors = validateAutomationSettings(current)
    expect(errors['schedule.daily_chat']).toContain('HH:MM')
    expect(errors.daily_chat_models).toContain('模型 id')
    expect(errors.daily_chat_web_prompts).toContain('200 字节')
  })

  it('提示词 200 字节边界：66 个汉字通过，67 个超限', () => {
    const current = form()
    current.dailyChatWebPromptsText = '好'.repeat(66)
    expect(validateAutomationSettings(current).daily_chat_web_prompts).toBeUndefined()
  })

  it('数值范围与整数约束', () => {
    const current = form()
    current.creditsRefreshHours = '721'
    current.dailyChatBudget = '7201'
    current.dailyChatWebTimeout = '0'
    current.dailyChatWebRetryBackoff = '1.5'
    const errors = validateAutomationSettings(current)
    expect(errors.credits_refresh_hours).toBeTruthy()
    expect(errors.daily_chat_budget).toBeTruthy()
    expect(errors.daily_chat_web_timeout).toBeTruthy()
    expect(errors.daily_chat_web_retry_backoff).toContain('必须是整数')
  })

  it('校验上限遵循动态传入的 limits 参数', () => {
    const current = form()
    current.dailyChatBudget = '101'
    current.dailyChatWebRetryBackoff = '11'
    current.dailyChatModelsText = 'a\nb\nc'
    current.dailyChatWebPromptsText = 'p1\np2'
    const errors = validateAutomationSettings(current, {
      dailyChatBudgetMax: 100,
      dailyChatWebRetryBackoffMax: 10,
      dailyChatModelsMax: 2,
      dailyChatWebPromptsMax: 1,
    })
    expect(errors.daily_chat_budget).toContain('100')
    expect(errors.daily_chat_web_retry_backoff).toContain('10')
    expect(errors.daily_chat_models).toContain('2')
    expect(errors.daily_chat_web_prompts).toContain('1')
  })
})

describe('设置 · 任务与打卡 · 补丁构建', () => {
  it('排程变更时附带 restart_scheduler，且不含只读字段', () => {
    const baseline = automationFormFrom(normalizeAutomationSettings(RAW))
    const current = automationFormFrom(normalizeAutomationSettings(RAW))
    current.schedule.checkin = '8, 20'
    const patch = buildAutomationPatch(current, baseline, { restartScheduler: true })
    expect(patch.schedule).toEqual({
      checkin: [8, 20],
      travel: [9, 21],
      keepalive: [22],
      cat: [1],
      daily_chat: [],
    })
    expect(patch.restart_scheduler).toBe(true)
    const text = JSON.stringify(patch)
    expect(text).not.toContain('daily_chat_effective')
    expect(text).not.toContain('daily_chat_random')
  })

  it('未勾选重启或排程未变更时不带 restart_scheduler', () => {
    const baseline = automationFormFrom(normalizeAutomationSettings(RAW))
    const current = automationFormFrom(normalizeAutomationSettings(RAW))
    current.dailyChatBudget = '900'
    expect(buildAutomationPatch(current, baseline, { restartScheduler: true })).toEqual({
      daily_chat_budget: 900,
    })
    current.schedule.cat = '2'
    expect(buildAutomationPatch(current, baseline, { restartScheduler: false })).not.toHaveProperty('restart_scheduler')
  })

  it('数组字段按行解析去重', () => {
    const baseline = automationFormFrom(normalizeAutomationSettings(RAW))
    const current = automationFormFrom(normalizeAutomationSettings(RAW))
    current.dailyChatModelsText = 'a\nb\na\n'
    current.dailyChatWebPromptsText = ' hello \n\n'
    const patch = buildAutomationPatch(current, baseline)
    expect(patch.daily_chat_models).toEqual(['a', 'b'])
    expect(patch.daily_chat_web_prompts).toEqual(['hello'])
  })
})
