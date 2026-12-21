import { describe, expect, it, vi } from 'vitest'
import { downloadBlob, downloadJson, downloadText, safeFilename } from '@/lib/download'

function stubObjectUrl(): { created: Blob[], revoked: string[] } {
  const created: Blob[] = []
  const revoked: string[] = []
  Object.defineProperty(URL, 'createObjectURL', {
    value: vi.fn((blob: Blob | MediaSource) => {
      created.push(blob as Blob)
      return `blob:mock-${created.length}`
    }),
    writable: true,
    configurable: true,
  })
  Object.defineProperty(URL, 'revokeObjectURL', {
    value: vi.fn((url: string) => {
      revoked.push(url)
    }),
    writable: true,
    configurable: true,
  })
  return { created, revoked }
}

/** 拦截 appendChild，避免真实 anchor 被插入 body；同时记录被点击的链接。 */
function captureAnchors(): { anchors: HTMLAnchorElement[], clicked: () => number } {
  const anchors: HTMLAnchorElement[] = []
  const click = vi.fn()
  const realCreate = document.createElement.bind(document)
  vi.spyOn(document, 'createElement').mockImplementation((tag: string) => {
    const el = realCreate(tag)
    if (tag === 'a') {
      const anchor = el as HTMLAnchorElement
      anchor.click = click
      anchors.push(anchor)
    }
    return el
  })
  vi.spyOn(document.body, 'appendChild').mockImplementation((node: Node) => node)
  return {
    anchors,
    clicked: () => click.mock.calls.length,
  }
}

describe('safeFilename', () => {
  it('把路径分隔符与非法字符替换为连字符', () => {
    expect(safeFilename('a/b\\c:d*e?f"g<h>i|j.txt')).toBe('a-b-c-d-e-f-g-h-i-j.txt')
  })

  it('压缩空白与连续连字符', () => {
    expect(safeFilename('  报告   2026  Q1  ')).toBe('报告-2026-Q1')
  })

  it('空名回落到 fallback', () => {
    expect(safeFilename('   ', 'fallback')).toBe('fallback')
    expect(safeFilename('///')).toBe('download')
  })
})

describe('download helpers', () => {
  it('downloadBlob 创建临时链接触发下载并延迟回收', () => {
    vi.useFakeTimers()
    const { revoked } = stubObjectUrl()
    const { anchors, clicked } = captureAnchors()

    downloadBlob(new Blob(['x']), 'a/b.txt')

    expect(clicked()).toBe(1)
    expect(anchors[0]?.download).toBe('a-b.txt')
    expect(revoked).toHaveLength(0)

    vi.advanceTimersByTime(1000)
    expect(revoked).toEqual(['blob:mock-1'])
    vi.useRealTimers()
  })

  it('downloadText / downloadJson 用对应 MIME 走 Blob 通道', () => {
    const { created } = stubObjectUrl()
    captureAnchors()

    downloadText('hello', 'note.txt')
    downloadJson({ a: 1 }, 'data.json')

    expect(created).toHaveLength(2)
    expect(created[0]?.type).toContain('text/plain')
    expect(created[1]?.type).toContain('application/json')
  })
})
