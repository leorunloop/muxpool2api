import { ref } from 'vue'
import { toast } from 'vue-sonner'

/**
 * 统一复制反馈：navigator.clipboard 在非安全上下文（http + 局域网 IP）不可用，
 * 因此保留 execCommand 兜底，成功/失败都给出明确提示。
 */
export function useCopyFeedback() {
  const copied = ref<string | null>(null)

  /**
   * 复制并给出统一提示。
   * @param text 要写入剪贴板的文本
   * @param label 提示里的内容名，默认「内容」，会拼成「<label>已复制」
   * @param message 需要精确措辞时覆盖默认提示，例如「已复制密钥明文」
   */
  async function copy(text: string, label = '内容', message?: string): Promise<boolean> {
    const ok = await writeClipboard(text)
    if (ok) {
      copied.value = text
      toast.success(message ?? `${label}已复制`)
      return true
    }
    toast.error('复制失败，请手动选择文本复制')
    return false
  }

  return { copied, copy }
}

async function writeClipboard(text: string): Promise<boolean> {
  try {
    if (window.isSecureContext && typeof navigator.clipboard?.writeText === 'function') {
      await navigator.clipboard.writeText(text)
      return true
    }
  }
  catch {
    // 落到 execCommand 兜底
  }
  try {
    const area = document.createElement('textarea')
    area.value = text
    area.setAttribute('readonly', '')
    area.style.position = 'fixed'
    area.style.top = '-1000px'
    document.body.appendChild(area)
    area.select()
    const ok = document.execCommand('copy')
    document.body.removeChild(area)
    return ok
  }
  catch {
    return false
  }
}
