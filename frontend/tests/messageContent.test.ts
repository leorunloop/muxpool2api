import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import MessageContent from '@/components/chat/message-content/index.vue'
import { parseFencedSegments } from '@/features/models/markdown'

const highlightCalls: string[] = []
let highlightImported = false

vi.mock('@/lib/highlight', async () => {
  highlightImported = true
  return {
    highlightCode: (code: string, lang: string) => {
      highlightCalls.push(`${lang}:${code}`)
      return { lang, html: `<span class="hljs-keyword">${code.replace(/</g, '&lt;')}</span>` }
    },
    escapeHtml: (value: string) => value.replace(/</g, '&lt;'),
    resolveLanguage: (value: string) => value,
  }
})

beforeEach(() => {
  highlightCalls.length = 0
})

describe('parseFencedSegments', () => {
  it('按围栏切分文本与代码，保留语言与顺序', () => {
    const segments = parseFencedSegments('说明\n```ts\nconst a = 1\n```\n尾巴')
    expect(segments).toHaveLength(3)
    expect(segments[0]).toEqual({ kind: 'text', text: '说明' })
    expect(segments[1]).toMatchObject({
      kind: 'code',
      lang: 'ts',
      code: 'const a = 1',
      closed: true,
    })
    expect(segments[2]).toEqual({ kind: 'text', text: '尾巴' })
  })

  it('流式未闭合围栏仍作为代码段，closed=false', () => {
    const segments = parseFencedSegments('```js\nlet x = 1')
    expect(segments).toHaveLength(1)
    expect(segments[0]).toMatchObject({ kind: 'code', lang: 'js', closed: false })
  })

  it('纯文本不产生代码段', () => {
    expect(parseFencedSegments('只有文字')).toEqual([
      { kind: 'text', text: '只有文字' },
    ])
  })
})

describe('messageContent 懒加载高亮', () => {
  it('纯文本不加载 highlight 模块', async () => {
    highlightImported = false
    const wrapper = mount(MessageContent, {
      props: { content: '普通 **文本**' },
    })
    await flushPromises()
    expect(highlightImported).toBe(false)
    expect(wrapper.text()).toContain('普通 **文本**')
    expect(wrapper.find('pre').exists()).toBe(false)
  })

  it('围栏代码块触发懒加载并渲染高亮 HTML', async () => {
    highlightImported = false
    const wrapper = mount(MessageContent, {
      props: { content: '看代码\n```ts\nconst a = 1\n```' },
    })
    expect(wrapper.text()).toContain('看代码')
    // 加载前回退纯文本，未注入未转义 HTML
    expect(wrapper.find('pre').text()).toContain('const a = 1')
    await flushPromises()
    expect(highlightImported).toBe(true)
    expect(highlightCalls[0]).toBe('ts:const a = 1')
    expect(wrapper.find('pre code.hljs').html()).toContain('hljs-keyword')
  })

  it('streaming 且内容为空时显示思考中', async () => {
    const wrapper = mount(MessageContent, {
      props: { content: '', streaming: true },
    })
    await flushPromises()
    expect(wrapper.text()).toContain('思考中')
  })
})
