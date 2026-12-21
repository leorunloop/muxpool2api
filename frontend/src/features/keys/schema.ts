import { z } from 'zod'

export const REALM_OPTIONS = [
  { value: '', label: '全部渠道（跟随面板）' },
  { value: 'auto', label: '全局自动（临期优先）' },
  { value: 'cn', label: 'WorkBuddy 国内' },
  { value: 'intl', label: 'WorkBuddy 国际' },
  { value: 'codearts', label: 'CodeArts' },
  { value: 'quwork', label: 'QuWork' },
  { value: 'doubaowork', label: '豆包工作' },
  { value: 'trae', label: 'Trae' },
] as const

export const keySchema = z.object({
  name: z.string().trim().min(1, '名称不能为空').max(60, '名称最多 60 个字符'),
  key: z.string().trim().min(4, '密钥至少 4 个字符').max(200, '密钥格式不正确'),
  realm: z.enum([
    '',
    'auto',
    'cn',
    'intl',
    'codearts',
    'quwork',
    'doubaowork',
    'trae',
  ]),
  enabled: z.boolean(),
})

export type KeyInput = z.infer<typeof keySchema>

/** 吊销/删除不走表单，只做一次 id 非空防护。 */
export function requireKeyId(value: unknown): string {
  if (typeof value !== 'string' || value.trim() === '') {
    throw new Error('缺少密钥 id')
  }
  return value.trim()
}

export function maskSecret(secret: string): string {
  const trimmed = secret.trim()
  if (trimmed === '')
    return '—'
  if (trimmed.length <= 8)
    return '*'.repeat(trimmed.length)
  return `${trimmed.slice(0, 4)}******${trimmed.slice(-4)}`
}
