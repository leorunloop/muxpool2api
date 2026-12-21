<script setup lang="ts">
import type { MediaModel } from '@/features/media/types'
import { Check, Code2, Copy } from 'lucide-vue-next'
import { computed, ref, watch } from 'vue'
import Dialog from '@/components/ui/dialog/index.vue'
import { useCopyFeedback } from '@/composables/useCopyFeedback'

export type MediaGuideMode = 'image-gen' | 'image-edit' | 'video'
type CodeLang = 'curl' | 'python'

const props = defineProps<{
  open: boolean
  enabled: boolean
  models: MediaModel[]
  initialModel?: MediaModel | null
  initialMode?: MediaGuideMode
}>()

const emit = defineEmits<{
  'update:open': [value: boolean]
}>()

const { copy } = useCopyFeedback()
const mode = ref<MediaGuideMode>('image-gen')
const lang = ref<CodeLang>('curl')
const justCopied = ref(false)
let copyTimer: number | null = null

const baseUrl = computed(() => {
  if (typeof window === 'undefined' || !window.location?.origin) {
    return '<GATEWAY_ORIGIN>'
  }
  return window.location.origin
})

function modeForModel(model: MediaModel): MediaGuideMode {
  if (model.tags.includes('text-to-video') || model.tags.includes('image-to-video')) {
    return 'video'
  }
  if (model.tags.includes('image-to-image') && !model.tags.includes('text-to-image')) {
    return 'image-edit'
  }
  return 'image-gen'
}

watch(
  () => [props.open, props.initialModel, props.initialMode] as const,
  ([isOpen, model, presetMode]) => {
    if (!isOpen) {
      return
    }
    if (presetMode) {
      mode.value = presetMode
    }
    else if (model) {
      mode.value = modeForModel(model)
    }
  },
  { immediate: true },
)

const activeModel = computed<MediaModel | null>(() => {
  const tagByMode: Record<MediaGuideMode, string> = {
    'image-gen': 'text-to-image',
    'image-edit': 'image-to-image',
    'video': 'text-to-video',
  }
  const targetTag = tagByMode[mode.value]
  if (props.initialModel && props.initialModel.tags.includes(targetTag)) {
    return props.initialModel
  }
  return props.models.find(item => item.tags.includes(targetTag)) ?? null
})

const modelId = computed(() => {
  if (activeModel.value) {
    return activeModel.value.id
  }
  if (mode.value === 'image-edit') {
    return 'hunyuan-image-alpha-edit'
  }
  if (mode.value === 'video') {
    return 'kling-video-v3'
  }
  return 'hunyuan-image-alpha'
})

const endpointPath = computed(() => {
  if (mode.value === 'image-edit') {
    return '/v1/images/edits'
  }
  if (mode.value === 'video') {
    return '/v1/videos'
  }
  return '/v1/images/generations'
})

const videoSeconds = computed(() => {
  return activeModel.value?.videoGeneration?.defaultSeconds
    ?? activeModel.value?.videoGeneration?.minSeconds
    ?? 5
})

const videoResolution = computed(() => {
  return activeModel.value?.videoGeneration?.defaultResolution
    || activeModel.value?.videoGeneration?.resolutions[0]
    || '720P'
})

const videoRatio = computed(() => {
  return activeModel.value?.videoGeneration?.aspectRatios[0] || '16:9'
})

const snippet = computed(() => {
  const origin = baseUrl.value
  const id = modelId.value

  if (mode.value === 'image-gen') {
    if (lang.value === 'python') {
      return [
        'from openai import OpenAI',
        '',
        `client = OpenAI(base_url="${origin}/v1", api_key="YOUR_API_KEY")`,
        '',
        'resp = client.images.generate(',
        `    model="${id}",`,
        '    prompt="A minimal studio photo of a ceramic coffee cup on oak wood",',
        '    size="1024x1024",',
        ')',
        'print(resp.data[0].url)',
      ].join('\n')
    }
    return [
      `curl -X POST "${origin}/v1/images/generations" \\`,
      '  -H "Authorization: Bearer YOUR_API_KEY" \\',
      '  -H "Content-Type: application/json" \\',
      '  -d \'{',
      `    "model": "${id}",`,
      '    "prompt": "A minimal studio photo of a ceramic coffee cup on oak wood",',
      '    "size": "1024x1024",',
      '    "response_format": "url"',
      '  }\'',
    ].join('\n')
  }

  if (mode.value === 'image-edit') {
    if (lang.value === 'python') {
      return [
        'import requests',
        '',
        'resp = requests.post(',
        `    "${origin}/v1/images/edits",`,
        '    headers={"Authorization": "Bearer YOUR_API_KEY"},',
        '    json={',
        `        "model": "${id}",`,
        '        "prompt": "Change the background to a warm sunset studio",',
        '        "image": "<IMAGE_URL_OR_DATA_URL>",',
        '        "size": "1024x1024",',
        '    },',
        '    timeout=120,',
        ')',
        'print(resp.json())',
      ].join('\n')
    }
    return [
      `curl -X POST "${origin}/v1/images/edits" \\`,
      '  -H "Authorization: Bearer YOUR_API_KEY" \\',
      '  -H "Content-Type: application/json" \\',
      '  -d \'{',
      `    "model": "${id}",`,
      '    "prompt": "Change the background to a warm sunset studio",',
      '    "image": "<IMAGE_URL_OR_DATA_URL>",',
      '    "size": "1024x1024"',
      '  }\'',
    ].join('\n')
  }

  if (lang.value === 'python') {
    return [
      'import time, requests',
      '',
      'headers = {"Authorization": "Bearer YOUR_API_KEY"}',
      '',
      '# 1. 提交异步生视频任务（超过并发上限自动排队，不扣积分）',
      'submit = requests.post(',
      `    "${origin}/v1/videos",`,
      '    headers=headers,',
      '    json={',
      `        "model": "${id}",`,
      '        "prompt": "Slow dolly shot of morning mist over a pine forest",',
      `        "seconds": ${videoSeconds.value},`,
      `        "resolution": "${videoResolution.value}",`,
      `        "aspect_ratio": "${videoRatio.value}",`,
      '    },',
      '    timeout=60,',
      ').json()',
      'task_id = submit["id"]',
      '',
      '# 2. 轮询任务状态，完成后通过返回 url 下载 MP4',
      'while True:',
      `    status = requests.get(f"${origin}/v1/videos/{task_id}", headers=headers).json()`,
      '    if status.get("status") in ("completed", "failed", "cancelled"):',
      '        print(status)',
      '        break',
      '    time.sleep(3)',
    ].join('\n')
  }

  return [
    '# 1. 提交异步生视频任务',
    `curl -X POST "${origin}/v1/videos" \\`,
    '  -H "Authorization: Bearer YOUR_API_KEY" \\',
    '  -H "Content-Type: application/json" \\',
    '  -d \'{',
    `    "model": "${id}",`,
    '    "prompt": "Slow dolly shot of morning mist over a pine forest",',
    `    "seconds": ${videoSeconds.value},`,
    `    "resolution": "${videoResolution.value}",`,
    `    "aspect_ratio": "${videoRatio.value}"`,
    '  }\'',
    '',
    '# 2. 查询任务状态（将 <TASK_ID> 替换为上一步返回的 id）',
    `curl "${origin}/v1/videos/<TASK_ID>" \\`,
    '  -H "Authorization: Bearer YOUR_API_KEY"',
  ].join('\n')
})

async function copySnippet(): Promise<void> {
  const ok = await copy(snippet.value, '调用示例')
  if (!ok) {
    return
  }
  justCopied.value = true
  if (copyTimer !== null) {
    window.clearTimeout(copyTimer)
  }
  copyTimer = window.setTimeout(() => {
    justCopied.value = false
  }, 1600)
}

async function copyEndpoint(): Promise<void> {
  await copy(`${baseUrl.value}${endpointPath.value}`, '接口地址')
}
</script>

<template>
  <Dialog
    :open="open"
    size="lg"
    title="媒体 API 接入示例"
    description="兼容 OpenAI Images 与异步 Video 路由；将 YOUR_API_KEY 替换为在「API Key」页创建的密钥即可调用。"
    @update:open="(next) => emit('update:open', next)"
  >
    <template #icon>
      <Code2 :size="16" class="text-[var(--text-muted)]" aria-hidden="true" />
    </template>

    <div class="mg-body">
      <p v-if="!enabled" class="mg-warn">
        当前媒体路由已关闭（调用会返回 404）。请先在左侧打开「开启生图 / 生视频路由」并保存。
      </p>

      <div class="mg-toolbar">
        <div class="mp-tabs" role="tablist" aria-label="接口类型">
          <button
            type="button"
            role="tab"
            class="mp-tab"
            :class="{ 'is-active': mode === 'image-gen' }"
            :aria-selected="mode === 'image-gen'"
            @click="mode = 'image-gen'"
          >
            文生图
          </button>
          <button
            type="button"
            role="tab"
            class="mp-tab"
            :class="{ 'is-active': mode === 'image-edit' }"
            :aria-selected="mode === 'image-edit'"
            @click="mode = 'image-edit'"
          >
            改图
          </button>
          <button
            type="button"
            role="tab"
            class="mp-tab"
            :class="{ 'is-active': mode === 'video' }"
            :aria-selected="mode === 'video'"
            @click="mode = 'video'"
          >
            生视频
          </button>
        </div>

        <div class="mp-tabs" role="tablist" aria-label="代码语言">
          <button
            type="button"
            role="tab"
            class="mp-tab"
            :class="{ 'is-active': lang === 'curl' }"
            :aria-selected="lang === 'curl'"
            @click="lang = 'curl'"
          >
            cURL
          </button>
          <button
            type="button"
            role="tab"
            class="mp-tab"
            :class="{ 'is-active': lang === 'python' }"
            :aria-selected="lang === 'python'"
            @click="lang = 'python'"
          >
            Python
          </button>
        </div>
      </div>

      <div class="mg-endpoint-bar">
        <span class="mg-method">POST</span>
        <code class="mg-url">{{ baseUrl }}{{ endpointPath }}</code>
        <button
          type="button"
          class="mp-btn is-compact is-ghost mg-copy-inline"
          @click="copyEndpoint"
        >
          <Copy :size="12" aria-hidden="true" />
          复制地址
        </button>
      </div>

      <div class="mg-code-wrap">
        <pre class="mg-code"><code>{{ snippet }}</code></pre>
      </div>

      <div class="mg-foot">
        <span class="mg-tip">
          <template v-if="mode === 'video'">
            支持在 body 中附加 image / reference_images 切为图生视频；带 wait=1 可同步等待完成。
          </template>
          <template v-else-if="mode === 'image-edit'">
            image 字段支持公网 URL 或 Base64 data URL（单次请求体上限 24 MB）。
          </template>
          <template v-else>
            response_format 支持 url（默认，约 24 小时有效）或 b64_json。
          </template>
        </span>
        <button
          type="button"
          class="mp-btn is-compact is-primary"
          @click="copySnippet"
        >
          <Check v-if="justCopied" :size="13" aria-hidden="true" />
          <Copy v-else :size="13" aria-hidden="true" />
          {{ justCopied ? '已复制' : '复制示例' }}
        </button>
      </div>
    </div>
  </Dialog>
</template>

<style scoped>
.mg-body {
  display: flex;
  flex-direction: column;
  gap: 12px;
  margin-top: 14px;
}

.mg-warn {
  margin: 0;
  padding: 8px 10px;
  border: 1px solid color-mix(in srgb, var(--amber) 35%, transparent);
  border-radius: 6px;
  background: color-mix(in srgb, var(--amber) 10%, transparent);
  font-size: 12px;
  color: var(--amber);
}

.mg-toolbar {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.mg-endpoint-bar {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 6px 10px;
  border: 1px solid var(--border-subtle);
  border-radius: 6px;
  background: var(--bg-sunken);
}

.mg-method {
  padding: 1px 6px;
  border-radius: 4px;
  background: color-mix(in srgb, var(--emerald) 14%, transparent);
  font-family: var(--font-mono);
  font-size: 11px;
  font-weight: 600;
  color: var(--emerald);
}

.mg-url {
  flex: 1;
  min-width: 0;
  overflow: hidden;
  font-family: var(--font-mono);
  font-size: 11.5px;
  color: var(--text-primary);
  text-overflow: ellipsis;
  white-space: nowrap;
}

.mg-copy-inline {
  flex-shrink: 0;
  height: 24px;
  padding: 0 8px;
  font-weight: 400;
}

.mg-code-wrap {
  max-height: 360px;
  overflow: auto;
  border: 1px solid var(--border-subtle);
  border-radius: 8px;
  background: var(--bg-sunken);
}

.mg-code {
  margin: 0;
  padding: 12px 14px;
  font-family: var(--font-mono);
  font-size: 12px;
  line-height: 1.6;
  color: var(--text-primary);
  white-space: pre;
}

.mg-foot {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
}

.mg-tip {
  font-size: 11.5px;
  color: var(--text-muted);
}
</style>
