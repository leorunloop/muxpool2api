<script setup lang="ts">
import type { ImportKind } from '@/features/accounts/actions'
import type { ChannelAdapter } from '@/features/accounts/adapters/base'
import { Check, Copy, ExternalLink, LoaderCircle } from 'lucide-vue-next'
import { computed, onBeforeUnmount, reactive, ref, watch } from 'vue'
import { toast } from 'vue-sonner'
import { z } from 'zod'
import { postAccountAction } from '@/api/channels/pool'
import { ApiError } from '@/api/errors'
import Button from '@/components/ui/button/index.vue'
import Dialog from '@/components/ui/dialog/index.vue'
import Input from '@/components/ui/input/index.vue'
import { useCopyFeedback } from '@/composables/useCopyFeedback'
import { previewBatchJson } from '@/features/accounts/shared/importPreview'
import { cn } from '@/lib/cn'

const props = defineProps<{
  open: boolean
  adapter: ChannelAdapter | null
}>()

const emit = defineEmits<{
  'update:open': [value: boolean]
  'done': [message: string]
}>()

const { copy } = useCopyFeedback()

const kinds = computed<ImportKind[]>(() => props.adapter?.imports ?? [])
const activeId = ref<string>('')
const active = computed<ImportKind | null>(() => kinds.value.find(item => item.id === activeId.value) ?? kinds.value[0] ?? null)

const busy = ref(false)
const jsonText = ref('')

const jsonPreview = computed(() => previewBatchJson(jsonText.value))

/** 渠道差异引导：把 adapter 声明的导入方式逐条翻译成一句人话。 */
const modeGuide = computed(() => {
  const modeText: Record<string, string> = {
    json: '粘贴批量 JSON（数组或 {"accounts":[...]}）',
    secret: '填写上游凭据字段，提交时直接换取登录态',
    scan: '扫描本机已登录目录，读取已有会话',
    oauth: '生成授权链接，在浏览器完成登录后自动回收',
  }
  return (props.adapter?.imports ?? []).map(kind => ({
    id: kind.id,
    label: kind.label,
    text: kind.mode
      ? (modeText[kind.mode] ?? kind.description)
      : kind.description,
  }))
})
const fieldValues = reactive<Record<string, string>>({})
const dirValue = ref('')
const notice = ref('')
const fieldErrors = reactive<Record<string, string>>({})
const qrData = ref('')
let qrToken = 0

const callbackInput = ref('')
const callbackBusy = ref(false)

const oauth = reactive({
  running: false,
  url: '',
  image: '',
  idKey: '',
  id: '',
  status: '',
  message: '',
  remain: 0,
  error: '',
})

const qrSrc = computed(() => oauth.image || qrData.value)

let timer: ReturnType<typeof setInterval> | null = null
let deadline = 0

watch(() => props.open, (open) => {
  if (open) {
    activeId.value = kinds.value[0]?.id ?? ''
    jsonText.value = ''
    dirValue.value = ''
    callbackInput.value = ''
    notice.value = ''
    oauth.running = false
    oauth.url = ''
    oauth.image = ''
    oauth.status = ''
    oauth.message = ''
    oauth.remain = 0
    oauth.error = ''
    qrData.value = ''
    for (const key of Object.keys(fieldErrors))
      delete fieldErrors[key]
  }
  else {
    stopPolling()
    // 凭据类输入不做多一次展示，关闭即清空
    for (const key of Object.keys(fieldValues))
      fieldValues[key] = ''
  }
})

onBeforeUnmount(stopPolling)

function stopPolling(): void {
  if (timer !== null) {
    clearInterval(timer)
    timer = null
  }
  oauth.running = false
}

function pick(record: Record<string, unknown>, keys: string[] | undefined): string | null {
  for (const key of keys ?? []) {
    const value = record[key]
    if (typeof value === 'string' && value.trim())
      return value
    if (typeof value === 'number' && value)
      return String(value)
  }
  return null
}

function failText(error: unknown): string {
  return error instanceof ApiError
    ? error.message
    : '请求失败'
}

/** 凭据类字段用 zod 声明：必填/可选只在 schema 里写一次，提交前 safeParse */
function fieldSchema(kind: ImportKind) {
  const shape: Record<string, z.ZodTypeAny> = {}
  for (const field of kind.fields ?? []) {
    const message = `${field.label} 不能为空`
    // 未输入时值是 undefined：只给 min 的话 zod 先报默认 "Required"，自定义文案不会出现
    const base = z.string({ required_error: message, invalid_type_error: message }).trim()
    shape[field.key] = field.required
      ? base.min(1, message)
      : base.optional()
  }
  return z.object(shape)
}

function clearFieldError(key: string): void {
  delete fieldErrors[key]
}

function clearFieldErrors(): void {
  for (const key of Object.keys(fieldErrors))
    delete fieldErrors[key]
}

// 二维码按需加载（qrcode 不进首屏 chunk），URL 变化时作废上一帧
watch(() => oauth.url, async (url) => {
  qrToken += 1
  const mine = qrToken
  qrData.value = ''
  if (!url)
    return
  try {
    const { default: QRCode } = await import('qrcode')
    const dataUrl = await QRCode.toDataURL(url, { margin: 1, width: 200 })
    if (mine === qrToken)
      qrData.value = dataUrl
  }
  catch {
    // 二维码只是辅助入口，失败仍可复制链接，不打扰用户
  }
})

function close(): void {
  stopPolling()
  emit('update:open', false)
}

async function submitJson(): Promise<void> {
  if (!active.value)
    return
  let parsed: unknown
  try {
    parsed = JSON.parse(jsonText.value)
  }
  catch {
    notice.value = 'JSON 解析失败，请检查格式（支持数组或 {"accounts": [...]}）'
    return
  }
  busy.value = true
  notice.value = ''
  try {
    const result = await postAccountAction<Record<string, unknown>>(active.value.endpoint, { data: parsed })
    const imported = result.imported ?? result.count ?? result.added
    emit('done', typeof imported === 'number'
      ? `已导入 ${imported} 个账号`
      : '导入完成')
    close()
  }
  catch (error) {
    notice.value = failText(error)
  }
  finally {
    busy.value = false
  }
}

async function submitFields(): Promise<void> {
  if (!active.value)
    return
  clearFieldErrors()
  const parsed = fieldSchema(active.value).safeParse({ ...fieldValues })
  if (!parsed.success) {
    for (const issue of parsed.error.issues) {
      const key = String(issue.path[0] ?? '')
      if (key && !fieldErrors[key])
        fieldErrors[key] = issue.message
    }
    notice.value = '请检查标红的必填项'
    return
  }
  const body: Record<string, unknown> = { ...active.value.extraBody }
  const data = parsed.data as Record<string, string>
  for (const field of active.value.fields ?? []) {
    const value = (data[field.key] ?? '').trim()
    if (value)
      body[field.key] = value
  }
  busy.value = true
  notice.value = ''
  try {
    await postAccountAction(active.value.endpoint, body)
    emit('done', '已提交，账号入池')
    close()
  }
  catch (error) {
    notice.value = failText(error)
  }
  finally {
    busy.value = false
  }
}

async function submitScan(): Promise<void> {
  if (!active.value)
    return
  busy.value = true
  notice.value = ''
  try {
    const body: Record<string, unknown> = { ...active.value.extraBody }
    if (active.value.dir && dirValue.value.trim())
      body[active.value.dir.key] = dirValue.value.trim()
    const result = await postAccountAction<Record<string, unknown>>(active.value.endpoint, body)
    const parts: string[] = []
    const importedCount = Array.isArray(result.imported)
      ? result.imported.length
      : typeof result.imported === 'number'
        ? result.imported
        : null
    if (importedCount !== null)
      parts.push(`导入 ${importedCount}`)
    if (typeof result.updated === 'number')
      parts.push(`更新 ${result.updated}`)
    const skippedCount = Array.isArray(result.skipped)
      ? result.skipped.length
      : typeof result.skipped === 'number'
        ? result.skipped
        : null
    if (skippedCount !== null && skippedCount > 0)
      parts.push(`跳过 ${skippedCount}`)
    const message = typeof result.message === 'string'
      ? result.message.trim()
      : ''
    if ((importedCount === 0 || importedCount === null) && !(typeof result.updated === 'number' && result.updated > 0) && message) {
      notice.value = message
      return
    }
    emit('done', parts.length
      ? `扫描完成：${parts.join(' / ')}`
      : '扫描完成')
    close()
  }
  catch (error) {
    notice.value = failText(error)
  }
  finally {
    busy.value = false
  }
}

async function startOAuth(): Promise<void> {
  const kind = active.value
  if (!kind?.oauth)
    return
  busy.value = true
  notice.value = ''
  oauth.error = ''
  oauth.message = ''
  oauth.remain = 0
  try {
    const result = await postAccountAction<Record<string, unknown>>(kind.endpoint, { ...kind.extraBody })
    const url = pick(result, kind.oauth.urlFields)
    const idKey = (kind.oauth.idFields ?? []).find((key) => {
      const value = result[key]
      return typeof value === 'string' || typeof value === 'number'
    })
    const id = idKey
      ? String(result[idKey])
      : ''
    if (!url && !id)
      throw new Error('后端未返回授权链接或会话标识')
    oauth.url = url ?? ''
    oauth.image = pick(result, kind.oauth.imageFields) ?? ''
    oauth.idKey = idKey ?? ''
    oauth.id = id
    oauth.status = 'pending'
    const exp = Number(result.expires_at ?? 0)
    if (exp > 0)
      oauth.remain = Math.max(0, exp - Math.floor(Date.now() / 1000))
    oauth.running = true
    startPolling(kind)
  }
  catch (error) {
    oauth.error = failText(error)
  }
  finally {
    busy.value = false
  }
}

function startPolling(kind: ImportKind): void {
  if (!kind.oauth || !oauth.idKey)
    return
  stopPolling()
  oauth.running = true
  deadline = Date.now() + (kind.oauth.timeoutMs ?? 600_000)
  timer = setInterval(async () => {
    if (Date.now() > deadline) {
      oauth.error = '授权超时，请重新发起'
      stopPolling()
      return
    }
    try {
      const result = await postAccountAction<Record<string, unknown>>(kind.oauth!.pollEndpoint, { [oauth.idKey]: oauth.id })
      const status = String(result.status ?? result.state ?? '')
      oauth.status = status
      oauth.message = typeof result.message === 'string'
        ? result.message
        : ''
      const exp2 = Number(result.expires_at ?? 0)
      if (exp2 > 0)
        oauth.remain = Math.max(0, exp2 - Math.floor(Date.now() / 1000))
      if ((kind.oauth!.doneValues ?? []).includes(status) || (result.ok === true && result.account)) {
        stopPolling()
        emit('done', '授权成功，账号已入池')
        close()
      }
      else if ([
        'failed',
        'expired',
        'cancelled',
        'error',
      ].includes(status)) {
        oauth.error = typeof result.error === 'string' && result.error
          ? result.error
          : status === 'expired'
            ? '二维码已过期，请重新生成'
            : '授权未完成'
        stopPolling()
        if (status === 'expired' || status === 'cancelled') {
          // 回到「生成授权链接」入口，便于一键重新生成。
          oauth.url = ''
          oauth.image = ''
        }
      }
    }
    catch (error) {
      oauth.error = failText(error)
      stopPolling()
    }
  }, kind.oauth.intervalMs ?? 2500)
}

async function submitOAuthCallback(): Promise<void> {
  const kind = active.value
  const manual = kind?.oauth?.manualCallback
  if (!manual)
    return
  const raw = callbackInput.value.trim()
  if (!raw) {
    oauth.error = '请先粘贴浏览器地址栏里的回调链接'
    return
  }
  if (!oauth.idKey || !oauth.id) {
    oauth.error = '请先生成授权链接，再提交回调'
    return
  }
  callbackBusy.value = true
  oauth.error = ''
  try {
    const result = await postAccountAction<Record<string, unknown>>(manual.endpoint, {
      [oauth.idKey]: oauth.id,
      [manual.fieldKey]: raw,
    })
    callbackInput.value = ''
    if (manual.completesDirectly) {
      stopPolling()
      emit('done', '回调校验成功，账号已入池')
      close()
      return
    }
    const nextUrl = typeof result.next_url === 'string' && result.next_url.trim()
      ? result.next_url.trim()
      : ''
    if (nextUrl) {
      oauth.url = nextUrl
      window.open(nextUrl, '_blank', 'noopener,noreferrer')
    }
    oauth.status = typeof result.message === 'string' && result.message.trim()
      ? result.message.trim()
      : '回调已接收，继续等待授权…'
    toast.success(oauth.status)
  }
  catch (error) {
    oauth.error = failText(error)
  }
  finally {
    callbackBusy.value = false
  }
}

async function cancelOAuth(): Promise<void> {
  const kind = active.value
  stopPolling()
  if (kind?.oauth?.cancelEndpoint && oauth.idKey) {
    try {
      await postAccountAction(kind.oauth.cancelEndpoint, { [oauth.idKey]: oauth.id })
    }
    catch (error) {
      toast.error('取消授权失败', {
        description: failText(error),
      })
    }
  }
  oauth.url = ''
  oauth.image = ''
  oauth.status = ''
  oauth.message = ''
  oauth.remain = 0
  callbackInput.value = ''
}

function selectKind(id: string): void {
  if (id === activeId.value)
    return
  stopPolling()
  activeId.value = id
  notice.value = ''
  oauth.url = ''
  oauth.image = ''
  oauth.status = ''
  oauth.message = ''
  oauth.remain = 0
  oauth.error = ''
}

function submit(): void {
  const kind = active.value
  if (!kind)
    return
  if (kind.mode === 'json')
    void submitJson()
  else if (kind.mode === 'secret')
    void submitFields()
  else if (kind.mode === 'scan')
    void submitScan()
  else if (kind.mode === 'oauth' && !oauth.url && !oauth.image && !oauth.running)
    void startOAuth()
}
</script>

<template>
  <Dialog
    :open="open"
    :title="`导入账号 · ${adapter?.label ?? ''}`"
    description="凭据只提交给本机后端，前端不做持久化，关闭弹窗即清空输入。"
    size="md"
    @update:open="(next: boolean) => { if (!next) close() }"
  >
    <div class="mt-4 space-y-3">
      <div v-if="kinds.length > 1" class="flex flex-wrap gap-1">
        <button
          v-for="kind in kinds"
          :key="kind.id"
          type="button"
          :class="cn(
            'rounded-md border px-2.5 py-1 text-xs transition-colors',
            active?.id === kind.id ? 'border-primary/40 bg-primary/10 text-primary' : 'border-border text-muted-foreground hover:text-foreground',
          )"
          @click="selectKind(kind.id)"
        >
          {{ kind.label }}
        </button>
      </div>

      <p v-if="active" class="text-xs text-muted-foreground">
        {{ active.description }}
      </p>
      <ul class="flex flex-wrap gap-1 text-[11px] text-muted-foreground">
        <li v-for="guide in modeGuide" :key="guide.id" class="rounded bg-muted px-1.5 py-0.5">
          {{ guide.label }}：{{ guide.text }}
        </li>
      </ul>

      <template v-if="active?.mode === 'json'">
        <textarea
          v-model="jsonText"
          rows="8"
          class="w-full rounded-md border border-border bg-background p-2 font-mono text-xs focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
          placeholder="粘贴导出文档或数组，例如 [{&quot;uid&quot;:&quot;u_1&quot;,&quot;refreshToken&quot;:&quot;...&quot;}]"
          aria-label="账号 JSON"
        />
        <div class="space-y-1">
          <p v-if="jsonPreview.error" class="text-[11px] text-destructive" role="alert">
            {{ jsonPreview.error }}
          </p>
          <p v-else-if="jsonPreview.count > 0" class="text-[11px] text-muted-foreground">
            可导入 <span class="font-medium text-foreground">{{ jsonPreview.count }}</span> 条；下方预览已脱敏。
          </p>
          <pre
            v-if="jsonPreview.preview"
            class="max-h-40 overflow-auto rounded-md border border-border bg-muted/40 p-2 font-mono text-[11px] leading-relaxed"
          >{{ jsonPreview.preview }}</pre>
        </div>
      </template>

      <template v-else-if="active?.mode === 'secret'">
        <div v-for="field in active.fields ?? []" :key="field.key" class="space-y-1">
          <label class="text-xs text-muted-foreground" :for="`field-${field.key}`">{{ field.label }}</label>
          <textarea
            v-if="field.type === 'textarea'"
            :id="`field-${field.key}`"
            v-model="fieldValues[field.key]"
            rows="4"
            :placeholder="field.placeholder"
            autocomplete="off"
            class="w-full rounded-md border border-border bg-background p-2 font-mono text-xs focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
            :aria-invalid="Boolean(fieldErrors[field.key])"
            :class="fieldErrors[field.key] ? 'border-destructive' : ''"
            @input="clearFieldError(field.key)"
          />
          <Input
            v-else
            :id="`field-${field.key}`"
            v-model="fieldValues[field.key]"
            :type="field.type === 'password' ? 'password' : 'text'"
            :placeholder="field.placeholder"
            autocomplete="off"
            class="h-8 text-xs"
            :aria-invalid="Boolean(fieldErrors[field.key])"
            :class="fieldErrors[field.key] ? 'border-destructive' : ''"
            @input="clearFieldError(field.key)"
          />
          <p v-if="fieldErrors[field.key]" class="text-[11px] text-destructive" role="alert">
            {{ fieldErrors[field.key] }}
          </p>
        </div>
      </template>

      <template v-else-if="active?.mode === 'scan'">
        <div v-if="active.dir" class="space-y-1">
          <label class="text-xs text-muted-foreground" :for="`dir-${active.id}`">{{ active.dir.label }}</label>
          <Input :id="`dir-${active.id}`" v-model="dirValue" :placeholder="active.dir.placeholder" class="h-8 text-xs" />
        </div>
        <p v-else class="text-xs text-muted-foreground">
          将读取本机登录态，不会改动源文件。
        </p>
      </template>

      <template v-else-if="active?.mode === 'oauth'">
        <div v-if="oauth.url || oauth.image" class="space-y-2">
          <div v-if="oauth.url" class="flex items-center gap-2">
            <Input :model-value="oauth.url" readonly class="h-8 flex-1 text-xs" aria-label="授权链接" />
            <Button variant="outline" size="sm" @click="copy(oauth.url, '授权链接')">
              <Copy class="size-3.5" aria-hidden="true" />
            </Button>
            <Button variant="outline" size="sm" as="a" :href="oauth.url" target="_blank" rel="noopener">
              <ExternalLink class="size-3.5" aria-hidden="true" />
            </Button>
          </div>
          <img
            v-if="oauth.image || qrData"
            :src="qrSrc"
            alt="授权链接二维码"
            class="size-[200px] rounded-md border border-border bg-white p-1"
            width="200"
            height="200"
          >
          <p class="flex items-center gap-1.5 text-xs text-muted-foreground">
            <LoaderCircle v-if="oauth.running" class="size-3.5 animate-spin" aria-hidden="true" />
            <Check v-else class="size-3.5 text-emerald-500" aria-hidden="true" />
            {{ oauth.running ? '等待授权完成…' : `当前状态：${oauth.status || '待开始'}` }}<template v-if="oauth.running && oauth.remain > 0">
              · 二维码剩余约 {{ oauth.remain }} 秒
            </template>
          </p>
          <p v-if="oauth.message" class="text-xs text-amber-600" role="status">
            {{ oauth.message }}
          </p>
          <div v-if="active?.oauth?.manualCallback" class="space-y-1.5 rounded-md border border-border bg-muted/30 p-2.5">
            <label class="text-[11px] text-muted-foreground" for="oauth-manual-callback">
              远程部署或自动回调失败时，可手动粘贴回调地址：
            </label>
            <div class="flex items-center gap-2">
              <Input
                id="oauth-manual-callback"
                v-model="callbackInput"
                :placeholder="active.oauth.manualCallback.placeholder ?? '粘贴完整回调 URL'"
                autocomplete="off"
                class="h-8 flex-1 text-xs"
                @keydown.enter.prevent="submitOAuthCallback"
              />
              <Button variant="outline" size="sm" :disabled="callbackBusy" @click="submitOAuthCallback">
                <LoaderCircle v-if="callbackBusy" class="size-3.5 animate-spin" aria-hidden="true" />
                提交回调
              </Button>
            </div>
          </div>
          <Button v-if="oauth.running" variant="outline" size="sm" @click="cancelOAuth">
            取消授权
          </Button>
        </div>
        <p v-else class="text-xs text-muted-foreground">
          点击下方按钮生成授权链接，登录完成后账号会自动入池。
        </p>
      </template>

      <p v-if="notice" class="text-xs text-destructive" role="alert">
        {{ notice }}
      </p>
      <p v-if="oauth.error" class="text-xs text-destructive" role="alert">
        {{ oauth.error }}
      </p>

      <div class="flex justify-end gap-2">
        <Button variant="outline" size="sm" @click="close">
          关闭
        </Button>
        <Button v-if="active?.mode !== 'oauth' || (!oauth.url && !oauth.image && !oauth.running)" size="sm" :disabled="busy" @click="submit">
          <LoaderCircle v-if="busy" class="size-3.5 animate-spin" aria-hidden="true" />
          {{ active?.mode === 'oauth' ? '生成授权链接' : active?.mode === 'scan' ? '开始扫描' : '提交' }}
        </Button>
      </div>
    </div>
  </Dialog>
</template>
