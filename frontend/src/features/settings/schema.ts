import { z } from 'zod'

/** 改面板密码：两次输入必须一致；新密码至少 4 位（与后端一致）。 */
export const passwordChangeSchema = z.object({
  current: z.string().min(1, '请输入当前密码').max(200),
  next: z.string().min(4, '新密码至少 4 个字符').max(200),
  confirm: z.string().min(1, '请再次输入新密码'),
}).refine(values => values.next === values.confirm, {
  path: ['confirm'],
  message: '两次输入不一致',
})

export type PasswordChangeInput = z.infer<typeof passwordChangeSchema>

/**
 * 定价开关表单：后端把「刷新间隔」存成分钟，0 表示不自动取价。
 * 用 coerce 承接 <input type="number"> 的字符串值，越界直接拒绝。
 */
export const pricingSchema = z.object({
  masterEnabled: z.boolean(),
  refreshMinutes: z.coerce.number({ invalid_type_error: '请输入数字' })
    .int('必须是整数分钟')
    .min(0, '不能为负数')
    .max(10_080, '最多 10080 分钟（7 天）'),
  variantInherit: z.boolean(),
})

export type PricingInput = z.infer<typeof pricingSchema>

/**
 * 脏检查只比较可编辑字段，避免把 query 状态算进变更。
 * 参数放宽成可选，因为 vee-validate 的 values 在表单未填满时是 Partial。
 */
export function pricingSignature(value: {
  masterEnabled?: boolean
  refreshMinutes?: number | string
  variantInherit?: boolean
}): string {
  return `${value.masterEnabled ? 1 : 0}|${value.refreshMinutes ?? ''}|${value.variantInherit ? 1 : 0}`
}
