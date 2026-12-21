/** 原生 Blob 下载：自动 revoke，禁止依赖 file-saver。 */
export function downloadBlob(blob: Blob, filename: string): void {
  const url = URL.createObjectURL(blob)
  const anchor = document.createElement('a')
  anchor.href = url
  anchor.download = safeFilename(filename)
  anchor.rel = 'noopener'
  anchor.style.display = 'none'
  document.body.appendChild(anchor)
  anchor.click()
  anchor.remove()
  // 立即 revoke 会让部分浏览器丢下载，交出一帧后再回收
  setTimeout(() => URL.revokeObjectURL(url), 1000)
}

export function downloadText(text: string, filename: string, mime = 'text/plain;charset=utf-8'): void {
  downloadBlob(new Blob([text], { type: mime }), filename)
}

export function downloadJson(data: unknown, filename: string): void {
  downloadText(JSON.stringify(data, null, 2), filename, 'application/json;charset=utf-8')
}

/** 文件名安全化：去掉路径分隔符与控制字符，避免落盘到非法名字。 */
export function safeFilename(name: string, fallback = 'download'): string {
  const cleaned = name
    // 控制字符必须在落盘前剔除，这里刻意使用控制字符正则
    // eslint-disable-next-line no-control-regex
    .replace(/[\\/:*?"<>|\u0000-\u001F]/g, '-')
    .replace(/\s+/g, '-')
    .replace(/-+/g, '-')
    .replace(/^[-.]+|[-.]+$/g, '')
  return cleaned === ''
    ? fallback
    : cleaned
}
