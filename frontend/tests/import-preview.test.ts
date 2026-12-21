import { describe, expect, it } from 'vitest'
import { previewBatchJson } from '@/features/accounts/shared/importPreview'

describe('import batch preview', () => {
  it('数组与 accounts 包裹都识别，并统计条数', () => {
    expect(previewBatchJson('[{"uid":"a"},{"uid":"b"}]').count).toBe(2)
    expect(previewBatchJson('{"accounts":[{"uid":"a"}]}').count).toBe(1)
  })

  it('脱敏预览不泄露 token/cookie', () => {
    const { preview } = previewBatchJson('[{"uid":"a","refreshToken":"super-secret-token","cookie":"sid=123456789"}]')
    expect(preview).not.toContain('super-secret-token')
    expect(preview).not.toContain('123456789')
    expect(preview).toContain('****')
  })

  it('非法输入给出错误且 count 为 0', () => {
    expect(previewBatchJson('{').error).toContain('JSON 解析失败')
    expect(previewBatchJson('{"foo":1}').error).toContain('没有识别到账号数组')
    expect(previewBatchJson('').count).toBe(0)
  })
})
