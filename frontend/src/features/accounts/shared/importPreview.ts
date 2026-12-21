import { redactJson } from './redact'

export interface BatchPreview {
  count: number
  error: string
  preview: string
}

/** 批量 JSON 预检：只解析不入库；预览固定脱敏，最多展示前 3 条。 */
export function previewBatchJson(text: string): BatchPreview {
  const trimmed = text.trim()
  if (trimmed === '') {
    return { count: 0, error: '', preview: '' }
  }
  try {
    const parsed: unknown = JSON.parse(trimmed)
    const list = Array.isArray(parsed)
      ? parsed
      : Array.isArray((parsed as Record<string, unknown>).accounts)
        ? (parsed as Record<string, unknown>).accounts as unknown[]
        : []
    if (list.length === 0) {
      return { count: 0, error: '没有识别到账号数组（支持数组或 {"accounts": [...]}）', preview: '' }
    }
    return {
      count: list.length,
      error: '',
      preview: JSON.stringify(redactJson(list.slice(0, 3)), null, 2),
    }
  }
  catch {
    return { count: 0, error: 'JSON 解析失败，请检查括号与引号', preview: '' }
  }
}
