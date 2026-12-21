/**
 * 读取 hash 路由上的查询参数（如 `#/usage?tab=perf`）。
 * 视图里不直接依赖 vue-router 的注入上下文，便于单测挂载与截图。
 */
export function readHashQuery(name: string): string {
  const { hash } = window.location
  const index = hash.indexOf('?')
  if (index < 0) {
    return ''
  }
  return new URLSearchParams(hash.slice(index + 1)).get(name) ?? ''
}
