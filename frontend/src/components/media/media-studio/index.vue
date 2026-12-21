<script setup lang="ts">
import type { MediaModel, MediaTask } from '@/features/media/types'
import {
  ArrowUp,
  Copy,
  Download,
  Film,
  Image as ImageIcon,
  Link2,
  Loader2,
  Play,
  RotateCcw,
  Sparkles,
  Upload,
  Wand2,
  X,
} from 'lucide-vue-next'
import { computed, nextTick, ref, watch } from 'vue'
import { toast } from 'vue-sonner'
import { editMediaImage, generateMediaImage, submitMediaVideo } from '@/api/modules/media'
import Select from '@/components/ui/select/index.vue'
import { useCopyFeedback } from '@/composables/useCopyFeedback'
import { mediaTaskStatusMeta } from '@/features/media/normalize'

export type MediaStudioMode = 'image' | 'edit' | 'video'

interface StudioEntry {
  id: string
  mode: MediaStudioMode
  model: string
  prompt: string
  spec: string
  referenceImage: string
  referenceLabel: string
  createdAt: number
  status: 'loading' | 'done' | 'error'
  error: string
  imageUrl: string
  imageB64: string
  credit: number | null
  hint: string
  taskId: string
  queuePosition: number | null
}

interface PresetStarter {
  label: string
  mode: MediaStudioMode
  prompt: string
}

const props = defineProps<{
  enabled: boolean
  videoMaxSeconds: number
  models: MediaModel[]
  tasks: MediaTask[]
  selectedModel?: MediaModel | null
  selectedVersion?: number
}>()

const emit = defineEmits<{
  videoSubmitted: []
  previewVideo: [task: MediaTask]
  cancelVideo: [task: MediaTask]
  openConfig: []
}>()

const MAX_UPLOAD_BYTES = 10 * 1024 * 1024
const STORAGE_KEY = 'muxpool2api:media-studio-entries:v1'
const MAX_STORED_ENTRIES = 16

const IMAGE_SIZE_OPTIONS = [
  { value: '', label: '默认尺寸' },
  { value: '1024x1024', label: '1024×1024' },
  { value: '1024x1536', label: '1024×1536' },
  { value: '1536x1024', label: '1536×1024' },
]

const STARTERS: PresetStarter[] = [
  {
    label: '棚拍白瓷咖啡杯（文生图）',
    mode: 'image',
    prompt: '极简商业棚拍风格，一只温润白瓷手冲咖啡杯放在浅色橡木桌上，柔和自然窗光与微弱阴影，高质感细节',
  },
  {
    label: '雨夜霓虹街景（文生图）',
    mode: 'image',
    prompt: '东京雨夜小巷，暖橙与青蓝霓虹灯光倒映在湿润石板路上，胶片摄影质感，浅景深',
  },
  {
    label: '清晨松林慢推镜头（文生视频）',
    mode: 'video',
    prompt: '清晨薄雾缓缓掠过高山松林，金色晨光穿透树梢，电影级缓慢推进镜头，自然流畅',
  },
]

const { copy } = useCopyFeedback()

const feedRef = ref<HTMLElement | null>(null)
const promptRef = ref<HTMLTextAreaElement | null>(null)
const fileInputRef = ref<HTMLInputElement | null>(null)

const mode = ref<MediaStudioMode>('image')
const selectedModelId = ref('')
const prompt = ref('')
const imageSize = ref('1024x1024')
const videoSeconds = ref('5')
const videoResolution = ref('')
const videoAspectRatio = ref('')

const referenceImageUrl = ref('')
const referenceImageData = ref('')
const referenceLabel = ref('')
const showUrlInput = ref(false)

const submitting = ref(false)
const entries = ref<StudioEntry[]>(loadStoredEntries())

function loadStoredEntries(): StudioEntry[] {
  try {
    const raw = window.sessionStorage.getItem(STORAGE_KEY)
    if (!raw) {
      return []
    }
    const parsed = JSON.parse(raw)
    return Array.isArray(parsed)
      ? parsed as StudioEntry[]
      : []
  }
  catch {
    return []
  }
}

function persistEntries(): void {
  try {
    const slim = entries.value
      .slice(-MAX_STORED_ENTRIES)
      .map(item => ({
        ...item,
        referenceImage: item.referenceImage.startsWith('data:')
          ? ''
          : item.referenceImage,
        imageB64: '',
      }))
    window.sessionStorage.setItem(STORAGE_KEY, JSON.stringify(slim))
  }
  catch {
    // 忽略浏览器隐私模式或配额异常
  }
}

watch(entries, () => {
  persistEntries()
}, { deep: true })

const taskMap = computed(() => {
  const map = new Map<string, MediaTask>()
  for (const task of props.tasks) {
    map.set(task.id, task)
  }
  return map
})

const imageModels = computed(() =>
  props.models.filter(model => model.tags.includes('text-to-image')),
)

const editModels = computed(() =>
  props.models.filter(model => model.tags.includes('image-to-image')),
)

const videoModels = computed(() =>
  props.models.filter(model =>
    model.tags.includes('text-to-video') || model.tags.includes('image-to-video'),
  ),
)

const currentModeModels = computed(() => {
  if (mode.value === 'image') {
    return imageModels.value
  }
  if (mode.value === 'edit') {
    return editModels.value
  }
  return videoModels.value
})

const modelOptions = computed(() =>
  currentModeModels.value.map(model => ({
    value: model.id,
    label: model.name,
  })),
)

const activeModel = computed<MediaModel | null>(() =>
  currentModeModels.value.find(item => item.id === selectedModelId.value)
  ?? currentModeModels.value[0]
  ?? null,
)

const activeReferenceImage = computed(() =>
  referenceImageData.value !== ''
    ? referenceImageData.value
    : referenceImageUrl.value.trim(),
)

const supportsReference = computed(() =>
  mode.value === 'edit'
  || (mode.value === 'video' && Boolean(activeModel.value?.tags.includes('image-to-video'))),
)

const videoBounds = computed(() => {
  const gen = activeModel.value?.videoGeneration
  const min = gen?.minSeconds ?? 3
  const modelMax = gen?.maxSeconds ?? 15
  const effectiveMax = props.videoMaxSeconds > 0
    ? Math.min(modelMax, props.videoMaxSeconds)
    : modelMax
  const max = Math.max(min, effectiveMax)
  const fallback = gen?.defaultSeconds ?? min
  const defaultVal = Math.min(Math.max(fallback, min), max)
  return { min, max, defaultVal }
})

const resolutionOptions = computed(() =>
  (activeModel.value?.videoGeneration?.resolutions ?? []).map(item => ({
    value: item,
    label: item,
  })),
)

const ratioOptions = computed(() =>
  (activeModel.value?.videoGeneration?.aspectRatios ?? []).map(item => ({
    value: item,
    label: item,
  })),
)

const promptMaxLength = computed(() =>
  mode.value === 'video'
    ? activeModel.value?.videoGeneration?.maxPromptLength ?? null
    : null,
)

const promptPlaceholder = computed(() => {
  if (!props.enabled) {
    return '媒体路由未开启，请先打开「路由配置」开启并保存…'
  }
  if (mode.value === 'edit') {
    return '描述要对原图做的修改（⌘/Ctrl + Enter 发送）'
  }
  if (mode.value === 'video') {
    return activeReferenceImage.value !== ''
      ? '描述首帧图之后的镜头运动与画面变化（⌘/Ctrl + Enter 提交）'
      : '描述你想生成的视频画面与运镜（⌘/Ctrl + Enter 提交）'
  }
  return '输入提示词，直接生成图片（⌘/Ctrl + Enter 发送）'
})

const sendLabel = computed(() => {
  if (submitting.value) {
    return mode.value === 'video'
      ? '提交中'
      : '生成中'
  }
  if (mode.value === 'edit') {
    return '改图'
  }
  if (mode.value === 'video') {
    return activeReferenceImage.value !== ''
      ? '图生视频'
      : '生视频'
  }
  return '生成'
})

function modeForModel(model: MediaModel): MediaStudioMode {
  if (model.tags.includes('text-to-video') || model.tags.includes('image-to-video')) {
    return 'video'
  }
  if (model.tags.includes('image-to-image') && !model.tags.includes('text-to-image')) {
    return 'edit'
  }
  return 'image'
}

function syncVideoDefaults(): void {
  const gen = activeModel.value?.videoGeneration
  videoSeconds.value = String(videoBounds.value.defaultVal)
  videoResolution.value = gen?.defaultResolution || gen?.resolutions[0] || ''
  videoAspectRatio.value = gen?.aspectRatios[0] || ''
}

function syncModelForMode(preferred?: MediaModel | null): void {
  const list = currentModeModels.value
  if (preferred && list.some(item => item.id === preferred.id)) {
    selectedModelId.value = preferred.id
  }
  else if (!list.some(item => item.id === selectedModelId.value)) {
    selectedModelId.value = list[0]?.id ?? ''
  }
  if (mode.value === 'video') {
    syncVideoDefaults()
  }
}

watch(() => props.models, () => {
  if (currentModeModels.value.length === 0) {
    if (imageModels.value.length > 0) {
      mode.value = 'image'
    }
    else if (videoModels.value.length > 0) {
      mode.value = 'video'
    }
    else if (editModels.value.length > 0) {
      mode.value = 'edit'
    }
  }
  syncModelForMode()
}, { immediate: true })

watch(mode, () => {
  syncModelForMode()
})

watch(selectedModelId, () => {
  if (mode.value === 'video') {
    syncVideoDefaults()
  }
})

watch(() => props.selectedVersion, () => {
  if (!props.selectedModel) {
    return
  }
  mode.value = modeForModel(props.selectedModel)
  syncModelForMode(props.selectedModel)
  void nextTick(() => promptRef.value?.focus())
})

const canSubmit = computed(() => {
  if (!props.enabled || submitting.value || currentModeModels.value.length === 0) {
    return false
  }
  const trimmed = prompt.value.trim()
  if (trimmed === '') {
    return false
  }
  if (mode.value === 'edit' && activeReferenceImage.value === '') {
    return false
  }
  if (promptMaxLength.value !== null && trimmed.length > promptMaxLength.value) {
    return false
  }
  return true
})

async function scrollToBottom(): Promise<void> {
  await nextTick()
  if (feedRef.value) {
    feedRef.value.scrollTop = feedRef.value.scrollHeight
  }
}

function triggerFilePick(): void {
  fileInputRef.value?.click()
}

function clearReference(): void {
  referenceImageData.value = ''
  referenceImageUrl.value = ''
  referenceLabel.value = ''
  showUrlInput.value = false
  if (fileInputRef.value) {
    fileInputRef.value.value = ''
  }
}

function onReferenceFileChange(event: Event): void {
  const target = event.target as HTMLInputElement | null
  const file = target?.files?.[0]
  if (!file) {
    return
  }
  if (!file.type.startsWith('image/')) {
    toast.error('请选择 PNG / JPG / WebP 图片')
    return
  }
  if (file.size > MAX_UPLOAD_BYTES) {
    toast.error('图片不能超过 10 MB')
    return
  }
  const reader = new FileReader()
  reader.onload = () => {
    if (typeof reader.result === 'string') {
      referenceImageData.value = reader.result
      referenceImageUrl.value = ''
      referenceLabel.value = file.name
      showUrlInput.value = false
    }
  }
  reader.onerror = () => {
    toast.error('读取图片失败')
  }
  reader.readAsDataURL(file)
}

function applyStarter(starter: PresetStarter): void {
  if (starter.mode === 'video' && videoModels.value.length > 0) {
    mode.value = 'video'
  }
  else if (starter.mode === 'image' && imageModels.value.length > 0) {
    mode.value = 'image'
  }
  prompt.value = starter.prompt
  void nextTick(() => promptRef.value?.focus())
}

function entryImageSrc(entry: StudioEntry): string {
  if (entry.imageUrl !== '') {
    return entry.imageUrl
  }
  if (entry.imageB64 !== '') {
    return `data:image/png;base64,${entry.imageB64}`
  }
  return ''
}

function entryTask(entry: StudioEntry): MediaTask | null {
  if (entry.taskId === '') {
    return null
  }
  return taskMap.value.get(entry.taskId) ?? null
}

function entryModeLabel(entry: StudioEntry): string {
  if (entry.mode === 'edit') {
    return '改图'
  }
  if (entry.mode === 'video') {
    return entry.referenceImage !== ''
      ? '图生视频'
      : '文生视频'
  }
  return '文生图'
}

function chainToEdit(entry: StudioEntry): void {
  const src = entryImageSrc(entry)
  if (src === '' || editModels.value.length === 0) {
    return
  }
  mode.value = 'edit'
  if (src.startsWith('data:')) {
    referenceImageData.value = src
    referenceImageUrl.value = ''
  }
  else {
    referenceImageUrl.value = src
    referenceImageData.value = ''
  }
  referenceLabel.value = '来自上一轮生成图'
  showUrlInput.value = false
  prompt.value = ''
  void nextTick(() => promptRef.value?.focus())
}

function chainToVideo(entry: StudioEntry): void {
  const src = entryImageSrc(entry)
  if (src === '' || videoModels.value.length === 0) {
    return
  }
  mode.value = 'video'
  const i2vModel = videoModels.value.find(item => item.tags.includes('image-to-video'))
  if (i2vModel) {
    selectedModelId.value = i2vModel.id
  }
  if (src.startsWith('data:')) {
    referenceImageData.value = src
    referenceImageUrl.value = ''
  }
  else {
    referenceImageUrl.value = src
    referenceImageData.value = ''
  }
  referenceLabel.value = '来自上一轮生成图'
  showUrlInput.value = false
  void nextTick(() => promptRef.value?.focus())
}

function reuseEntry(entry: StudioEntry): void {
  mode.value = entry.mode
  if (entry.model !== '') {
    selectedModelId.value = entry.model
  }
  prompt.value = entry.prompt
  if (entry.referenceImage !== '') {
    if (entry.referenceImage.startsWith('data:')) {
      referenceImageData.value = entry.referenceImage
      referenceImageUrl.value = ''
    }
    else {
      referenceImageUrl.value = entry.referenceImage
      referenceImageData.value = ''
    }
    referenceLabel.value = entry.referenceLabel || '复用参考图'
  }
  void nextTick(() => promptRef.value?.focus())
}

function clearEntries(): void {
  entries.value = []
}

async function copyUrl(url: string): Promise<void> {
  await copy(url, '图片链接')
}

async function submit(): Promise<void> {
  if (!canSubmit.value) {
    return
  }
  const currentMode = mode.value
  const currentPrompt = prompt.value.trim()
  const currentModel = selectedModelId.value || activeModel.value?.id || ''
  const currentRef = activeReferenceImage.value
  const currentRefLabel = referenceLabel.value || (
    currentRef !== ''
      ? 'URL 参考图'
      : ''
  )

  const parsedSeconds = Number.parseInt(videoSeconds.value, 10)
  const clampedSeconds = Number.isFinite(parsedSeconds)
    ? Math.min(Math.max(parsedSeconds, videoBounds.value.min), videoBounds.value.max)
    : videoBounds.value.defaultVal

  const specParts: string[] = []
  if (currentMode === 'video') {
    specParts.push(`${clampedSeconds} 秒`)
    if (videoResolution.value !== '') {
      specParts.push(videoResolution.value)
    }
    if (videoAspectRatio.value !== '') {
      specParts.push(videoAspectRatio.value)
    }
  }
  else if (imageSize.value !== '') {
    specParts.push(imageSize.value)
  }

  const entry: StudioEntry = {
    id: `${Date.now()}-${Math.random().toString(36).slice(2, 7)}`,
    mode: currentMode,
    model: currentModel,
    prompt: currentPrompt,
    spec: specParts.join(' · '),
    referenceImage: currentRef,
    referenceLabel: currentRefLabel,
    createdAt: Date.now(),
    status: 'loading',
    error: '',
    imageUrl: '',
    imageB64: '',
    credit: null,
    hint: '',
    taskId: '',
    queuePosition: null,
  }

  entries.value.push(entry)
  const target = entries.value[entries.value.length - 1]!
  prompt.value = ''
  submitting.value = true
  await scrollToBottom()

  try {
    if (currentMode === 'image') {
      const outcome = await generateMediaImage({
        prompt: currentPrompt,
        model: currentModel || undefined,
        size: imageSize.value || undefined,
      })
      if (!outcome.ok) {
        target.status = 'error'
        target.error = outcome.message
        return
      }
      target.status = 'done'
      target.imageUrl = outcome.url
      target.imageB64 = outcome.b64Json
      target.credit = outcome.credit
      target.hint = outcome.hint
      if (outcome.model !== '') {
        target.model = outcome.model
      }
      await scrollToBottom()
      return
    }

    if (currentMode === 'edit') {
      const outcome = await editMediaImage({
        prompt: currentPrompt,
        image: currentRef,
        model: currentModel || undefined,
        size: imageSize.value || undefined,
      })
      if (!outcome.ok) {
        target.status = 'error'
        target.error = outcome.message
        return
      }
      target.status = 'done'
      target.imageUrl = outcome.url
      target.imageB64 = outcome.b64Json
      target.credit = outcome.credit
      target.hint = outcome.hint
      if (outcome.model !== '') {
        target.model = outcome.model
      }
      await scrollToBottom()
      return
    }

    const outcome = await submitMediaVideo({
      prompt: currentPrompt,
      model: currentModel || undefined,
      seconds: clampedSeconds,
      resolution: videoResolution.value || undefined,
      aspect_ratio: videoAspectRatio.value || undefined,
      image: currentRef || undefined,
    })
    if (!outcome.ok) {
      target.status = 'error'
      target.error = outcome.message
      return
    }
    target.status = 'done'
    target.taskId = outcome.taskId
    target.queuePosition = outcome.queuePosition
    target.hint = outcome.hint
    emit('videoSubmitted')
    await scrollToBottom()
  }
  finally {
    submitting.value = false
  }
}

function onPromptKeydown(event: KeyboardEvent): void {
  if (event.key === 'Enter' && (event.metaKey || event.ctrlKey)) {
    event.preventDefault()
    void submit()
  }
}

defineExpose({
  clearEntries,
  entryCount: computed(() => entries.value.length),
})
</script>

<template>
  <div class="ms-root">
    <div ref="feedRef" class="ms-feed">
      <div v-if="!enabled" class="ms-banner-warn">
        <span>媒体路由当前已关闭，开启并保存后即可直接生图、改图和生视频。</span>
        <button
          type="button"
          class="ms-banner-btn"
          @click="emit('openConfig')"
        >
          打开配置
        </button>
      </div>

      <div v-if="entries.length === 0" class="ms-empty">
        <div class="ms-empty-icon">
          <Sparkles :size="20" aria-hidden="true" />
        </div>
        <h3 class="ms-empty-title">
          媒体创作台
        </h3>
        <p class="ms-empty-desc">
          输入提示词即可生图、改图或生成视频；产出图片后可一键继续「拿去改图」或「转图生视频」。
        </p>
        <div class="ms-starters">
          <button
            v-for="starter in STARTERS"
            :key="starter.label"
            type="button"
            class="ms-starter-chip"
            @click="applyStarter(starter)"
          >
            <Film v-if="starter.mode === 'video'" :size="12" aria-hidden="true" />
            <ImageIcon v-else :size="12" aria-hidden="true" />
            {{ starter.label }}
          </button>
        </div>
      </div>

      <div v-else class="ms-stream">
        <article v-for="entry in entries" :key="entry.id" class="ms-turn">
          <div class="ms-user-msg">
            <div class="ms-user-content">
              <img
                v-if="entry.referenceImage"
                :src="entry.referenceImage"
                alt="参考图"
                class="ms-ref-mini"
              >
              <p class="ms-prompt-text">
                {{ entry.prompt }}
              </p>
            </div>
            <div class="ms-user-meta">
              <span class="ms-meta-chip">{{ entryModeLabel(entry) }}</span>
              <span class="ms-mono ms-faint">{{ entry.model }}</span>
              <span v-if="entry.spec" class="ms-faint">{{ entry.spec }}</span>
              <button
                type="button"
                class="ms-reuse-btn"
                title="将本条提示词与参数填回输入框"
                @click="reuseEntry(entry)"
              >
                <RotateCcw :size="11" aria-hidden="true" />
                复用
              </button>
            </div>
          </div>

          <div
            class="ms-assistant-msg"
            :class="entry.mode === 'video' ? 'is-video' : 'is-image'"
          >
            <div v-if="entry.status === 'loading'" class="ms-loading-box">
              <Loader2 :size="14" class="ms-spin" aria-hidden="true" />
              <span>
                {{ entry.mode === 'video'
                  ? '正在提交视频任务…'
                  : '正在生成图片（通常需 10–30 秒）…' }}
              </span>
            </div>

            <div v-else-if="entry.status === 'error'" class="ms-error-box">
              <span>{{ entry.error }}</span>
              <button
                type="button"
                class="mp-btn is-compact is-ghost"
                @click="reuseEntry(entry)"
              >
                填入重试
              </button>
            </div>

            <template v-else-if="entry.mode !== 'video'">
              <div v-if="entryImageSrc(entry)" class="ms-media-card">
                <a
                  class="ms-image-link"
                  :href="entryImageSrc(entry)"
                  target="_blank"
                  rel="noopener"
                  title="点击新窗口查看大图"
                >
                  <img :src="entryImageSrc(entry)" :alt="entry.prompt" class="ms-result-img">
                </a>
                <div class="ms-result-foot">
                  <div class="ms-result-meta">
                    <span v-if="entry.credit !== null" class="ms-mono">
                      {{ entry.credit }} 积分
                    </span>
                    <span
                      v-if="entry.imageUrl"
                      class="ms-faint ms-ttl-tag"
                      :title="entry.hint || 'COS 签名链接约 24 小时失效，长期保留请及时下载'"
                    >
                      · 链接约 24h 有效
                    </span>
                  </div>
                  <div class="ms-result-actions">
                    <div class="ms-chain-actions">
                      <button
                        v-if="editModels.length > 0"
                        type="button"
                        class="ms-action-pill"
                        @click="chainToEdit(entry)"
                      >
                        <Wand2 :size="12" aria-hidden="true" />
                        拿去改图
                      </button>
                      <button
                        v-if="videoModels.length > 0"
                        type="button"
                        class="ms-action-pill"
                        @click="chainToVideo(entry)"
                      >
                        <Film :size="12" aria-hidden="true" />
                        转图生视频
                      </button>
                    </div>
                    <div class="ms-util-actions">
                      <button
                        v-if="entry.imageUrl"
                        type="button"
                        class="ms-icon-btn"
                        title="复制图片链接"
                        @click="copyUrl(entry.imageUrl)"
                      >
                        <Copy :size="13" aria-hidden="true" />
                      </button>
                      <a
                        class="ms-icon-btn"
                        :href="entryImageSrc(entry)"
                        download="muxpool2api-image.png"
                        title="下载图片"
                      >
                        <Download :size="13" aria-hidden="true" />
                      </a>
                    </div>
                  </div>
                </div>
              </div>
              <p v-else class="ms-faint">
                图片已完成（刷新后仅保留链接记录）。
              </p>
            </template>

            <template v-else>
              <div class="ms-video-card">
                <div class="ms-video-head">
                  <span class="ms-mono">{{ entry.taskId }}</span>
                  <span
                    v-if="entryTask(entry)"
                    class="ms-status-badge"
                    :class="`is-${mediaTaskStatusMeta(entryTask(entry)!).tone}`"
                  >
                    {{ mediaTaskStatusMeta(entryTask(entry)!).label }}
                  </span>
                  <span v-else class="ms-status-badge is-queued">
                    {{ entry.queuePosition !== null ? `排队第 ${entry.queuePosition} 位` : '已提交' }}
                  </span>
                  <span
                    v-if="entryTask(entry)?.credit !== null && entryTask(entry)?.credit !== undefined"
                    class="ms-mono ms-faint"
                  >
                    {{ entryTask(entry)?.credit }} 积分
                  </span>
                </div>

                <div v-if="entryTask(entry)?.url" class="ms-video-player-wrap">
                  <video class="ms-video-player" :src="entryTask(entry)!.url" controls preload="metadata" />
                  <div class="ms-video-actions">
                    <button
                      type="button"
                      class="ms-action-pill"
                      @click="emit('previewVideo', entryTask(entry)!)"
                    >
                      <Play :size="12" aria-hidden="true" />
                      放大预览
                    </button>
                    <a
                      class="ms-action-pill"
                      :href="entryTask(entry)!.url"
                      download
                      target="_blank"
                      rel="noopener"
                    >
                      <Download :size="12" aria-hidden="true" />
                      下载 MP4
                    </a>
                  </div>
                </div>

                <div v-else-if="entryTask(entry)?.error" class="ms-error-inline">
                  {{ entryTask(entry)!.error!.message || entryTask(entry)!.error!.code }}
                </div>

                <div v-else class="ms-video-pending">
                  <span class="ms-faint">
                    <Loader2 :size="12" class="ms-spin ms-inline-icon" aria-hidden="true" />
                    视频生成中，每 3 秒自动同步进度…
                  </span>
                  <button
                    v-if="entryTask(entry) && (entryTask(entry)!.status === 'queued' || entryTask(entry)!.status === 'pending')"
                    type="button"
                    class="mp-btn is-compact is-ghost is-danger"
                    @click="emit('cancelVideo', entryTask(entry)!)"
                  >
                    <X :size="12" aria-hidden="true" />
                    取消排队
                  </button>
                </div>
              </div>
            </template>
          </div>
        </article>
      </div>
    </div>

    <div class="ms-composer-outer">
      <div class="ms-composer-box">
        <div
          v-if="supportsReference && (activeReferenceImage !== '' || showUrlInput || mode === 'edit')"
          class="ms-ref-strip"
        >
          <template v-if="activeReferenceImage !== ''">
            <img :src="activeReferenceImage" alt="参考图" class="ms-ref-thumb">
            <span class="ms-ref-name">
              {{ referenceLabel || 'URL 参考图' }}
            </span>
            <button
              type="button"
              class="ms-icon-btn"
              :disabled="submitting"
              title="移除参考图"
              @click="clearReference"
            >
              <X :size="13" aria-hidden="true" />
            </button>
          </template>
          <template v-else-if="showUrlInput">
            <input
              v-model="referenceImageUrl"
              class="ms-url-input"
              :disabled="submitting"
              placeholder="粘贴公网图片 URL，粘贴后自动生效"
            >
            <button
              type="button"
              class="ms-link-toggle"
              @click="showUrlInput = false"
            >
              收起
            </button>
          </template>
          <template v-else>
            <span class="ms-faint">
              改图需先添加原图，可在历史图片上点「拿去改图」或
            </span>
            <button
              type="button"
              class="ms-link-toggle"
              @click="triggerFilePick"
            >
              上传本地图片
            </button>
            <span class="ms-faint">/</span>
            <button
              type="button"
              class="ms-link-toggle"
              @click="showUrlInput = true"
            >
              贴 URL
            </button>
          </template>
        </div>

        <textarea
          ref="promptRef"
          v-model="prompt"
          rows="2"
          class="ms-textarea"
          :disabled="submitting"
          :placeholder="promptPlaceholder"
          @keydown="onPromptKeydown"
        />

        <div class="ms-toolbar">
          <div class="ms-toolbar-left">
            <div class="mp-tabs ms-mode-tabs" role="tablist" aria-label="创作模式">
              <button
                type="button"
                role="tab"
                class="mp-tab"
                :class="{ 'is-active': mode === 'image' }"
                :aria-selected="mode === 'image'"
                :disabled="submitting || imageModels.length === 0"
                @click="mode = 'image'"
              >
                文生图
              </button>
              <button
                type="button"
                role="tab"
                class="mp-tab"
                :class="{ 'is-active': mode === 'edit' }"
                :aria-selected="mode === 'edit'"
                :disabled="submitting || editModels.length === 0"
                @click="mode = 'edit'"
              >
                改图
              </button>
              <button
                type="button"
                role="tab"
                class="mp-tab"
                :class="{ 'is-active': mode === 'video' }"
                :aria-selected="mode === 'video'"
                :disabled="submitting || videoModels.length === 0"
                @click="mode = 'video'"
              >
                生视频
              </button>
            </div>

            <Select
              :model-value="selectedModelId"
              :options="modelOptions"
              :disabled="submitting || modelOptions.length === 0"
              trigger-class="h-[26px] min-w-[136px] text-[11.5px]"
              @update:model-value="(value) => { selectedModelId = String(value) }"
            />

            <Select
              v-if="mode !== 'video'"
              :model-value="imageSize"
              :options="IMAGE_SIZE_OPTIONS"
              :disabled="submitting"
              trigger-class="h-[26px] min-w-[96px] text-[11.5px]"
              @update:model-value="(value) => { imageSize = String(value) }"
            />

            <template v-else>
              <label class="ms-sec-pill" title="视频时长（秒）">
                <input
                  v-model="videoSeconds"
                  class="ms-sec-input"
                  inputmode="numeric"
                  :disabled="submitting"
                >
                <span class="ms-sec-unit">s</span>
              </label>

              <Select
                v-if="resolutionOptions.length > 0"
                :model-value="videoResolution"
                :options="resolutionOptions"
                :disabled="submitting"
                trigger-class="h-[26px] min-w-[74px] text-[11.5px]"
                @update:model-value="(value) => { videoResolution = String(value) }"
              />

              <Select
                v-if="ratioOptions.length > 0"
                :model-value="videoAspectRatio"
                :options="ratioOptions"
                :disabled="submitting"
                trigger-class="h-[26px] min-w-[76px] text-[11.5px]"
                @update:model-value="(value) => { videoAspectRatio = String(value) }"
              />
            </template>

            <template v-if="supportsReference">
              <input
                ref="fileInputRef"
                type="file"
                accept="image/png,image/jpeg,image/webp"
                class="ms-file-hidden"
                @change="onReferenceFileChange"
              >
              <button
                type="button"
                class="ms-tool-pill"
                :disabled="submitting"
                :title="mode === 'edit' ? '上传本地原图' : '上传首帧参考图'"
                @click="triggerFilePick"
              >
                <Upload :size="12" aria-hidden="true" />
                {{ mode === 'edit' ? '原图' : '首帧图' }}
              </button>
              <button
                type="button"
                class="ms-tool-pill is-icon"
                :class="{ 'is-active': showUrlInput }"
                :disabled="submitting"
                title="粘贴参考图 URL"
                @click="showUrlInput = !showUrlInput"
              >
                <Link2 :size="12" aria-hidden="true" />
              </button>
            </template>
          </div>

          <div class="ms-toolbar-right">
            <span
              v-if="promptMaxLength !== null && prompt.trim().length > 0"
              class="ms-char-count"
              :class="{ 'is-over': prompt.trim().length > promptMaxLength }"
            >
              {{ prompt.trim().length }}/{{ promptMaxLength }}
            </span>
            <button
              type="button"
              class="mp-btn is-compact is-primary ms-send-btn"
              :disabled="!canSubmit"
              @click="submit"
            >
              <Loader2 v-if="submitting" :size="13" class="ms-spin" aria-hidden="true" />
              <ArrowUp v-else :size="13" aria-hidden="true" />
              {{ sendLabel }}
            </button>
          </div>
        </div>
      </div>
    </div>
  </div>
</template>

<style scoped>
.ms-root {
  display: flex;
  flex-direction: column;
  height: 100%;
  min-height: 0;
}

.ms-feed {
  display: flex;
  flex: 1;
  flex-direction: column;
  min-height: 0;
  overflow-y: auto;
  padding: 16px 20px 12px;
}

.ms-banner-warn {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  width: 100%;
  margin: 0 0 14px;
  padding: 8px 12px;
  border: 1px solid color-mix(in srgb, var(--amber) 35%, transparent);
  border-radius: 8px;
  background: color-mix(in srgb, var(--amber) 10%, transparent);
  font-size: 12px;
  color: var(--amber);
}

.ms-banner-btn {
  flex-shrink: 0;
  padding: 3px 10px;
  border: 1px solid color-mix(in srgb, var(--amber) 45%, transparent);
  border-radius: 6px;
  background: transparent;
  font-size: 11.5px;
  font-weight: 500;
  color: var(--amber);
  cursor: pointer;
}

.ms-banner-btn:hover {
  background: color-mix(in srgb, var(--amber) 14%, transparent);
}

.ms-empty {
  display: flex;
  flex: 1;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 8px;
  padding: 20px;
  text-align: center;
}

.ms-empty-icon {
  display: grid;
  place-items: center;
  width: 40px;
  height: 40px;
  border: 1px solid var(--border-subtle);
  border-radius: 10px;
  background: var(--bg-sunken);
  color: var(--text-muted);
}

.ms-empty-title {
  margin: 2px 0 0;
  font-size: 14px;
  font-weight: 600;
  color: var(--text-strong);
}

.ms-empty-desc {
  max-width: 440px;
  margin: 0;
  font-size: 12px;
  line-height: 1.6;
  color: var(--text-muted);
}

.ms-starters {
  display: flex;
  flex-wrap: wrap;
  justify-content: center;
  gap: 8px;
  margin-top: 8px;
}

.ms-starter-chip {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 6px 11px;
  border: 1px solid var(--border-default);
  border-radius: 999px;
  background: var(--bg-surface);
  font-size: 12px;
  color: var(--text-secondary);
  cursor: pointer;
  transition: border-color 0.15s ease, color 0.15s ease, background 0.15s ease;
}

.ms-starter-chip:hover {
  border-color: var(--text-muted);
  background: var(--bg-subtle);
  color: var(--text-strong);
}

/* ---------------------------------------------------------------- 对话流 */
.ms-stream {
  display: flex;
  flex-direction: column;
  gap: 18px;
  width: 100%;
}

.ms-turn {
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.ms-user-msg {
  align-self: flex-end;
  max-width: 78%;
  padding: 10px 13px;
  border: 1px solid var(--border-subtle);
  border-radius: 12px 12px 3px 12px;
  background: var(--bg-sunken);
}

.ms-user-content {
  display: flex;
  align-items: flex-start;
  gap: 8px;
}

.ms-ref-mini {
  width: 40px;
  height: 40px;
  flex-shrink: 0;
  border-radius: 6px;
  object-fit: cover;
  border: 1px solid var(--border-subtle);
}

.ms-prompt-text {
  margin: 0;
  font-size: 13px;
  line-height: 1.55;
  color: var(--text-strong);
  white-space: pre-wrap;
  word-break: break-word;
}

.ms-user-meta {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
  margin-top: 6px;
}

.ms-meta-chip {
  padding: 0 5px;
  border-radius: 4px;
  background: var(--bg-surface);
  border: 1px solid var(--border-subtle);
  font-size: 10.5px;
  color: var(--text-muted);
}

.ms-reuse-btn {
  display: inline-flex;
  align-items: center;
  gap: 3px;
  margin-left: auto;
  padding: 0 2px;
  border: 0;
  background: transparent;
  font-size: 11px;
  color: var(--text-faint);
  opacity: 0.72;
  cursor: pointer;
  transition: opacity 0.15s ease, color 0.15s ease;
}

.ms-user-msg:hover .ms-reuse-btn {
  opacity: 1;
}

.ms-reuse-btn:hover {
  color: var(--text-primary);
}

.ms-assistant-msg {
  align-self: flex-start;
  max-width: 100%;
}

.ms-assistant-msg.is-image {
  width: fit-content;
  max-width: min(100%, 460px);
}

.ms-assistant-msg.is-video {
  width: 100%;
  max-width: 540px;
}

.ms-loading-box {
  display: inline-flex;
  align-items: center;
  gap: 8px;
  padding: 9px 13px;
  border: 1px solid var(--border-subtle);
  border-radius: 12px 12px 12px 3px;
  background: var(--bg-surface);
  font-size: 12px;
  color: var(--text-muted);
}

.ms-error-box {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding: 9px 13px;
  border: 1px solid color-mix(in srgb, var(--red) 35%, transparent);
  border-radius: 12px 12px 12px 3px;
  background: color-mix(in srgb, var(--red) 8%, transparent);
  font-size: 12px;
  color: var(--red);
}

/* 零灰边图片卡片 */
.ms-media-card {
  display: inline-flex;
  flex-direction: column;
  width: fit-content;
  max-width: 100%;
  overflow: hidden;
  border: 1px solid var(--border-subtle);
  border-radius: 12px;
  background: var(--bg-surface);
}

.ms-image-link {
  display: block;
  line-height: 0;
  overflow: hidden;
}

.ms-result-img {
  display: block;
  width: auto;
  height: auto;
  max-width: 100%;
  max-height: 380px;
}

.ms-result-foot {
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding: 9px 11px 10px;
  border-top: 1px solid var(--border-subtle);
}

.ms-result-meta {
  display: flex;
  align-items: center;
  gap: 4px;
  font-size: 11px;
  color: var(--text-muted);
}

.ms-ttl-tag {
  cursor: help;
}

.ms-result-actions {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.ms-chain-actions,
.ms-util-actions,
.ms-video-actions {
  display: flex;
  align-items: center;
  gap: 6px;
}

.ms-action-pill {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  height: 26px;
  padding: 0 9px;
  border: 1px solid var(--border-default);
  border-radius: 6px;
  background: var(--bg-surface);
  font-size: 11.5px;
  color: var(--text-primary);
  text-decoration: none;
  cursor: pointer;
  transition: background 0.15s ease, border-color 0.15s ease;
}

.ms-action-pill:hover {
  border-color: var(--text-muted);
  background: var(--bg-subtle);
}

.ms-icon-btn {
  display: inline-grid;
  place-items: center;
  width: 26px;
  height: 26px;
  border: 1px solid transparent;
  border-radius: 6px;
  background: transparent;
  color: var(--text-muted);
  text-decoration: none;
  cursor: pointer;
  transition: background 0.15s ease, color 0.15s ease, border-color 0.15s ease;
}

.ms-icon-btn:hover {
  border-color: var(--border-subtle);
  background: var(--bg-subtle);
  color: var(--text-strong);
}

.ms-video-card {
  display: flex;
  flex-direction: column;
  gap: 9px;
  padding: 10px 12px;
  border: 1px solid var(--border-subtle);
  border-radius: 12px;
  background: var(--bg-surface);
}

.ms-video-head {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
}

.ms-video-player-wrap {
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.ms-video-player {
  display: block;
  width: 100%;
  max-height: 320px;
  border-radius: 8px;
  background: var(--bg-sunken);
}

.ms-video-pending {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.ms-error-inline {
  font-size: 12px;
  color: var(--red);
}

.ms-inline-icon {
  display: inline-block;
  margin-right: 4px;
  vertical-align: -2px;
}

.ms-status-badge {
  display: inline-flex;
  align-items: center;
  padding: 1px 6px;
  border-radius: 999px;
  background: var(--bg-subtle);
  font-size: 11px;
  color: var(--text-muted);
}

.ms-status-badge.is-completed {
  background: color-mix(in srgb, var(--emerald) 14%, transparent);
  color: var(--emerald);
}

.ms-status-badge.is-queued,
.ms-status-badge.is-pending {
  background: color-mix(in srgb, var(--amber) 14%, transparent);
  color: var(--amber);
}

.ms-status-badge.is-in_progress,
.ms-status-badge.is-running {
  background: color-mix(in srgb, var(--accent-ink) 14%, transparent);
  color: var(--accent-ink);
}

.ms-status-badge.is-failed {
  background: color-mix(in srgb, var(--red) 14%, transparent);
  color: var(--red);
}

/* ---------------------------------------------------------------- 一体化底部创作输入盒 */
.ms-composer-outer {
  flex-shrink: 0;
  padding: 8px 20px 14px;
}

.ms-composer-box {
  display: flex;
  flex-direction: column;
  width: 100%;
  border: 1px solid var(--border-default);
  border-radius: 12px;
  background: var(--bg-surface);
  transition: border-color 0.15s ease, box-shadow 0.15s ease;
}

.ms-composer-box:focus-within {
  border-color: var(--text-muted);
  box-shadow: 0 2px 10px color-mix(in srgb, var(--text-strong) 5%, transparent);
}

.ms-ref-strip {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
  padding: 7px 10px;
  border-bottom: 1px solid var(--border-subtle);
  background: var(--bg-sunken);
  border-radius: 11px 11px 0 0;
}

.ms-ref-thumb {
  width: 30px;
  height: 30px;
  border-radius: 4px;
  object-fit: cover;
  background: var(--bg-surface);
}

.ms-ref-name {
  flex: 1;
  min-width: 0;
  overflow: hidden;
  font-size: 11.5px;
  color: var(--text-secondary);
  text-overflow: ellipsis;
  white-space: nowrap;
}

.ms-url-input {
  flex: 1;
  min-width: 180px;
  height: 24px;
  padding: 0 6px;
  border: 1px solid var(--border-default);
  border-radius: 5px;
  background: var(--bg-surface);
  font-size: 11.5px;
  color: var(--text-primary);
}

.ms-url-input:focus {
  border-color: var(--text-muted);
  outline: none;
}

.ms-link-toggle {
  padding: 0;
  border: 0;
  background: transparent;
  font-size: 11.5px;
  color: var(--accent-ink);
  cursor: pointer;
}

.ms-link-toggle:hover {
  text-decoration: underline;
}

.ms-textarea {
  width: 100%;
  min-height: 52px;
  max-height: 120px;
  padding: 10px 12px 6px;
  border: 0;
  background: transparent;
  font-family: inherit;
  font-size: 13px;
  line-height: 1.55;
  color: var(--text-primary);
  resize: none;
}

.ms-textarea:focus {
  outline: none;
}

.ms-toolbar {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 6px 10px 8px;
}

.ms-toolbar-left,
.ms-toolbar-right {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
}

.ms-mode-tabs {
  height: 26px;
}

.ms-sec-pill {
  display: inline-flex;
  align-items: center;
  height: 26px;
  padding: 0 7px 0 4px;
  border: 1px solid var(--border-default);
  border-radius: 6px;
  background: var(--bg-surface);
}

.ms-sec-input {
  width: 30px;
  height: 100%;
  border: 0;
  background: transparent;
  font-family: var(--font-mono);
  font-size: 11.5px;
  color: var(--text-primary);
  text-align: center;
}

.ms-sec-input:focus {
  outline: none;
}

.ms-sec-unit {
  font-family: var(--font-mono);
  font-size: 11px;
  color: var(--text-faint);
}

.ms-file-hidden {
  display: none;
}

.ms-tool-pill {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  height: 26px;
  padding: 0 8px;
  border: 1px solid var(--border-default);
  border-radius: 6px;
  background: var(--bg-surface);
  font-size: 11.5px;
  color: var(--text-secondary);
  cursor: pointer;
  transition: background 0.15s ease, border-color 0.15s ease, color 0.15s ease;
}

.ms-tool-pill.is-icon {
  padding: 0 7px;
}

.ms-tool-pill:hover,
.ms-tool-pill.is-active {
  border-color: var(--text-muted);
  background: var(--bg-subtle);
  color: var(--text-strong);
}

.ms-char-count {
  font-family: var(--font-mono);
  font-size: 11px;
  color: var(--text-faint);
}

.ms-char-count.is-over {
  color: var(--red);
}

.ms-send-btn {
  height: 28px;
  padding: 0 11px;
  border-radius: 7px;
  white-space: nowrap;
}

.ms-mono {
  font-family: var(--font-mono);
  font-size: 11px;
  font-variant-numeric: tabular-nums;
}

.ms-faint {
  font-size: 11px;
  color: var(--text-faint);
}

.ms-spin {
  animation: ms-spin 0.9s linear infinite;
}

@keyframes ms-spin {
  to {
    transform: rotate(360deg);
  }
}
</style>
