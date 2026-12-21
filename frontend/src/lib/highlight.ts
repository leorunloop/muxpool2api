/**
 * highlight.js 唯一注册入口：只注册 json / bash / yaml 三种语言，
 * 禁止 `import hljs from 'highlight.js'` 全量引入（会把全部语言打进 chunk）。
 */
import hljs from 'highlight.js/lib/core'
import bash from 'highlight.js/lib/languages/bash'
import json from 'highlight.js/lib/languages/json'
import yaml from 'highlight.js/lib/languages/yaml'

const LANGUAGES = ['json', 'bash', 'yaml'] as const
export type SupportedLanguage = typeof LANGUAGES[number]

hljs.registerLanguage('json', json)
hljs.registerLanguage('bash', bash)
hljs.registerLanguage('yaml', yaml)

const ALIAS: Record<string, SupportedLanguage> = {
  json: 'json',
  jsonc: 'json',
  bash: 'bash',
  sh: 'bash',
  shell: 'bash',
  zsh: 'bash',
  yaml: 'yaml',
  yml: 'yaml',
}

/** 语言别名归一；未知语言返回 null，由调用方转义为纯文本。 */
export function resolveLanguage(input: string | undefined | null): SupportedLanguage | null {
  if (input === null || input === undefined)
    return null
  const normalized = input.trim().toLowerCase()
  return ALIAS[normalized] ?? null
}

export function escapeHtml(text: string): string {
  return text
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;')
    .replace(/'/g, '&#39;')
}

/**
 * 返回可直接 v-html 的安全字符串：
 * - 已知语言由 highlight.js 输出 `<span class="hljs-*">`；
 * - 未知语言一律整体转义，绝不让模型输出当 HTML 解释。
 */
export function highlightCode(code: string, language?: string | null): { html: string, language: SupportedLanguage | null } {
  const resolved = resolveLanguage(language)
  if (resolved === null) {
    return {
      html: escapeHtml(code),
      language: null,
    }
  }
  try {
    return {
      html: hljs.highlight(code, { language: resolved, ignoreIllegals: true }).value,
      language: resolved,
    }
  }
  catch {
    return {
      html: escapeHtml(code),
      language: null,
    }
  }
}

export { LANGUAGES }
