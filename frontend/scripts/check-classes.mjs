#!/usr/bin/env node
// 静态校验：模板里用到的项目私有类名，必须在「本文件 <style> / 同页 CSS / src/styles 全局原语」中有定义。
import { readdirSync, readFileSync, statSync } from 'node:fs'
import { dirname, join } from 'node:path'
import process from 'node:process'

const ROOT = new URL('..', import.meta.url).pathname
const SRC = join(ROOT, 'src')
const PREFIX = /^(?:mp|ap|at|ri|md|ax|kx|tx|sx|ux|mx)-/
const TW_MX = /^mx-(?:auto|0|px|\[|-?[\d.])/

function walk(dir, out = []) {
  for (const name of readdirSync(dir)) {
    const full = join(dir, name)
    if (statSync(full).isDirectory())
      walk(full, out)
    else out.push(full)
  }
  return out
}

const files = walk(SRC)
const cssFiles = files.filter(f => f.endsWith('.css'))
const vueFiles = files.filter(f => f.endsWith('.vue'))

function classesOf(css) {
  const set = new Set()
  for (const m of css.matchAll(/\.(-?[a-z_][\w-]*)/gi)) set.add(m[1])
  return set
}

const globalDefs = new Set()
for (const f of cssFiles) {
  if (f.includes('/styles/')) {
    for (const c of classesOf(readFileSync(f, 'utf8'))) globalDefs.add(c)
  }
}

// 每个页面的页面级 CSS（views/<name>/<name>.css）只对本页面视图生效
const pageDefs = new Map()
for (const f of cssFiles) {
  const m = f.match(/\/views\/([^/]+)\//)
  if (!m)
    continue
  const key = m[1]
  if (!pageDefs.has(key))
    pageDefs.set(key, new Set())
  for (const c of classesOf(readFileSync(f, 'utf8'))) pageDefs.get(key).add(c)
}

function tokensOf(template) {
  const tokens = new Set()
  const attrRe = /:?class=(?:"([^"]*)"|'([^']*)')/g
  for (const m of template.matchAll(attrRe)) {
    const raw = m[1] ?? m[2] ?? ''
    if (raw.includes('`') || raw.includes('${'))
      continue
    for (const t of raw.split(/\s+/)) {
      if (!t)
        continue
      const clean = t.replace(/[^\w-]/g, '')
      if (PREFIX.test(clean) && !TW_MX.test(clean))
        tokens.add(clean.split(':')[0])
    }
  }
  // :class 对象/数组里的字符串字面量
  for (const m of template.matchAll(/:class="([^"]*)"|:class='([^']*)'/g)) {
    const expr = m[1] ?? m[2] ?? ''
    if (expr.includes('+'))
      continue
    for (const s of expr.matchAll(/['"]([a-z][\w-]*)['"]/g)) {
      const t = s[1]
      if (PREFIX.test(t) && !TW_MX.test(t))
        tokens.add(t)
    }
  }
  return tokens
}

let orphans = 0
const lines = []
for (const f of vueFiles) {
  const src = readFileSync(f, 'utf8')
  const tStart = src.indexOf('<template')
  const tEnd = src.lastIndexOf('</template>')
  if (tStart < 0 || tEnd < 0)
    continue
  const template = src.slice(tStart, tEnd)
  const own = new Set()
  for (const m of src.matchAll(/<style[^>]*>([\s\S]*?)<\/style>/g)) {
    for (const c of classesOf(m[1])) own.add(c)
  }
  // style src 引用的同目录 css 也算本文件定义
  for (const m of src.matchAll(/<style[^>]*src="([^"]+)"/g)) {
    const p = join(dirname(f), m[1])
    try {
      for (const c of classesOf(readFileSync(p, 'utf8'))) own.add(c)
    }
    catch {}
  }
  const pm = f.match(/\/views\/([^/]+)\//)
  const page = pm && !f.includes('/components/')
    ? pageDefs.get(pm[1]) ?? new Set()
    : new Set()
  const used = [
    ...tokensOf(template),
  ].sort()
  const missing = used.filter(c => !own.has(c) && !globalDefs.has(c) && !page.has(c))
  if (missing.length) {
    orphans += missing.length
    lines.push(`${f.replace(ROOT, '')}: ${missing.join(', ')}`)
  }
}
if (lines.length) {
  console.log(`✖ 孤立类名 ${orphans} 个，涉及 ${lines.length} 个文件`)
  for (const l of lines) console.log(`  ${l}`)
  process.exit(1)
}
console.log('✔ 模板类名全部有定义')
