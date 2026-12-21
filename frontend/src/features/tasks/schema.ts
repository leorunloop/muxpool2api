import { z } from 'zod'

/** 槽位表单：url 允许 http/https/socks5，空 url 表示直连（与后端一致）。 */
export const proxySlotSchema = z.object({
  name: z.string().trim().min(1, '名称不能为空').max(40, '名称最多 40 个字符'),
  url: z.string().trim().refine((value) => {
    if (value === '') {
      return true
    }
    return /^(?:https?|socks5h?):\/\/\S+$/i.test(value)
  }, '必须是 http(s) 或 socks5 代理地址'),
  enabled: z.boolean(),
})

export type ProxySlotForm = z.infer<typeof proxySlotSchema>
