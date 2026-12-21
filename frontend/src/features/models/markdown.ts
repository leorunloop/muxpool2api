export interface TextSegment {
  kind: 'text'
  text: string
}

export interface CodeSegment {
  kind: 'code'
  lang: string
  code: string
  /** 流式输出时围栏可能尚未闭合，此时 closed=false，仍按代码块渲染。 */
  closed: boolean
}

export type MessageSegment = TextSegment | CodeSegment

/** 返回围栏语言（闭合围栏也返回空串），非围栏行返回 null。 */
function fenceInfo(line: string): string | null {
  const trimmed = line.trim()
  if (!trimmed.startsWith('```')) {
    return null
  }
  const rest = trimmed.slice(3).trim()
  if (rest.includes('`')) {
    return null
  }
  return rest
}

/**
 * 只解析 Markdown 围栏代码块，其余一律保留原始文本：
 * - 不引入完整 Markdown 解析器，避免体积与 XSS 面；
 * - 未闭合围栏按代码块处理，保证流式输出时不闪烁；
 * - 文本段落与代码块顺序保持原文顺序。
 */
export function parseFencedSegments(input: string): MessageSegment[] {
  if (input === '') {
    return []
  }
  const segments: MessageSegment[] = []
  const lines = input.split('\n')
  let textBuffer: string[] = []
  let codeBuffer: string[] | null = null
  let codeLang = ''
  let codeClosed = false

  const flushText = (): void => {
    if (textBuffer.length > 0) {
      segments.push({
        kind: 'text',
        text: textBuffer.join('\n'),
      })
      textBuffer = []
    }
  }

  for (const line of lines) {
    const fence = fenceInfo(line)
    if (fence !== null) {
      if (codeBuffer === null) {
        flushText()
        codeBuffer = []
        codeLang = fence
        codeClosed = false
      }
      else {
        segments.push({
          kind: 'code',
          lang: codeLang,
          code: codeBuffer.join('\n'),
          closed: true,
        })
        codeBuffer = null
        codeLang = ''
        codeClosed = true
      }
      continue
    }
    if (codeBuffer !== null) {
      codeBuffer.push(line)
    }
    else {
      textBuffer.push(line)
    }
  }

  if (codeBuffer !== null) {
    // 流式未闭合：保留已输出内容，标记 closed=false
    segments.push({
      kind: 'code',
      lang: codeLang,
      code: codeBuffer.join('\n'),
      closed: codeClosed,
    })
  }
  flushText()
  return segments
}
