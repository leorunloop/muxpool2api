import { describe, expect, it } from 'vitest'
import { escapeHtml, highlightCode, resolveLanguage } from '@/lib/highlight'

describe('highlightCode', () => {
  it('高亮三种已注册语言', () => {
    const json = highlightCode('{"a":1}', 'json')
    expect(json.language).toBe('json')
    expect(json.html).toContain('hljs-attr')

    const bash = highlightCode('curl -X POST', 'bash')
    expect(bash.language).toBe('bash')
    expect(bash.html.length).toBeGreaterThan(0)

    const yaml = highlightCode('name: muxpool2api', 'yaml')
    expect(yaml.language).toBe('yaml')
    expect(yaml.html).toContain('hljs-attr')
  })

  it('语言别名归一，未知语言按纯文本转义', () => {
    expect(resolveLanguage('YML')).toBe('yaml')
    expect(resolveLanguage('shell')).toBe('bash')
    expect(resolveLanguage('python')).toBeNull()

    const python = highlightCode('<script>alert(1)</script>', 'python')
    expect(python.language).toBeNull()
    expect(python.html).not.toContain('<script>')
    expect(python.html).toContain('&lt;script&gt;')
  })

  it('转义工具函数覆盖五种字符', () => {
    expect(escapeHtml('&<>"\'')).toBe('&amp;&lt;&gt;&quot;&#39;')
  })
})
