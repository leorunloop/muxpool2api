<script setup lang="ts">
import type { MediaGuideMode } from '@/components/media/media-guide-dialog/index.vue'
import type { MediaModel, MediaTask } from '@/features/media/types'
import {
  Clapperboard,
  Code2,
  Copy,
  Download,
  PanelLeftClose,
  Play,
  RefreshCw,
  RotateCcw,
  Save,
  SlidersHorizontal,
  Sparkles,
  Trash2,
  X,
} from 'lucide-vue-next'
import { computed, ref, watch } from 'vue'
import { toast } from 'vue-sonner'
import { cancelMediaVideoTask } from '@/api/modules/media'
import { confirm } from '@/components/common/confirm-dialog/useConfirm'
import DataTable from '@/components/common/data-table/index.vue'
import MediaGuideDialog from '@/components/media/media-guide-dialog/index.vue'
import MediaStudio from '@/components/media/media-studio/index.vue'
import Dialog from '@/components/ui/dialog/index.vue'
import Select from '@/components/ui/select/index.vue'
import { useCopyFeedback } from '@/composables/useCopyFeedback'
import { useRowActionLock } from '@/composables/useRowActionLock'
import {
  formatMediaModelCredit,
  mediaTaskStatusMeta,
} from '@/features/media/normalize'
import {
  MEDIA_LIMITS,
} from '@/features/media/payload'
import { formatDateTime } from '@/lib/format'
import { useMediaData } from './useMediaData'

type RightTab = 'studio' | 'models' | 'tasks'

const { isLocked, run } = useRowActionLock()
const { copy } = useCopyFeedback()

const TAG_LABELS: Record<string, string> = {
  'text-to-image': '文生图',
  'image-to-image': '改图',
  'text-to-video': '文生视频',
  'image-to-video': '图生视频',
}

const REALM_LABELS: Record<string, string> = {
  cn: '国内版',
  intl: '国际版',
}

const IDENTITY_LABELS: Record<string, string> = {
  desktop: '桌面身份',
  cli: 'CLI 身份',
}

const {
  configQuery,
  modelsQuery,
  tasksQuery,
  config,
  previewRealmOverride,
  previewRealm,
  models,
  tasks,
  stats,

  form,
  errors,
  dirty,
  saveMutation,
  reset,
  submit,
  toggleEnabled,
} = useMediaData()

const realmOptions = computed(() => config.value.realms.map(item => ({
  value: item,
  label: REALM_LABELS[item] ?? item,
})))

const identityOptions = computed(() => config.value.identities.map(item => ({
  value: item,
  label: IDENTITY_LABELS[item] ?? item,
})))

// ------------------------------------------------------------------ 左侧配置面板折叠（路由开启时默认收起，给创作台完整视口）
const configOpen = ref(false)
const configTouched = ref(false)

watch(
  () => [configQuery.isFetched.value, config.value.enabled] as const,
  ([fetched, enabled]) => {
    if (!fetched || configTouched.value) {
      return
    }
    configOpen.value = !enabled
  },
  { immediate: true },
)

function toggleConfigPanel(): void {
  configTouched.value = true
  configOpen.value = !configOpen.value
}

function openConfigPanel(): void {
  configTouched.value = true
  configOpen.value = true
}

// ------------------------------------------------------------------ 右侧 3-Tab 与创作台联动
const activeTab = ref<RightTab>('studio')
const studioRef = ref<InstanceType<typeof MediaStudio> | null>(null)
const studioModel = ref<MediaModel | null>(null)
const studioSelectVersion = ref(0)

const guideOpen = ref(false)
const guideModel = ref<MediaModel | null>(null)
const guideMode = ref<MediaGuideMode | undefined>(undefined)

function openGuide(model: MediaModel | null = null, presetMode?: MediaGuideMode): void {
  guideModel.value = model
  guideMode.value = presetMode
  guideOpen.value = true
}

function useModelInStudio(model: MediaModel): void {
  studioModel.value = model
  studioSelectVersion.value += 1
  activeTab.value = 'studio'
}

async function copyModelId(modelId: string): Promise<void> {
  await copy(modelId, '模型 ID')
}

function handleVideoSubmitted(): void {
  void tasksQuery.refetch()
}

function clearStudio(): void {
  studioRef.value?.clearEntries()
}

// ------------------------------------------------------------------ 任务操作 & 视频预览
const cancellingId = ref('')
const previewTask = ref<MediaTask | null>(null)

async function cancelTask(task: MediaTask): Promise<void> {
  const approved = await confirm({
    title: `取消任务 ${task.id}？`,
    description: '取消后本地轮询会停止。排队中取消不扣积分；若刚被上游受理并开始生成，积分可能已经扣过。',
    confirmText: '取消任务',
    cancelText: '保留',
    danger: true,
  })
  if (approved !== true) {
    return
  }
  cancellingId.value = task.id
  try {
    const result = await run(task.id, () => cancelMediaVideoTask(task.id))
    await tasksQuery.refetch()
    if (result?.ok) {
      toast.success(result.message || '取消请求已发送')
      return
    }
    toast.error(result?.message || '取消失败')
  }
  finally {
    cancellingId.value = ''
  }
}

function canCancel(task: MediaTask): boolean {
  return (task.status === 'queued' || task.status === 'pending') && !isLocked(task.id)
}

// ------------------------------------------------------------------ 展示辅助
function tagLabel(tag: string): string {
  return TAG_LABELS[tag] ?? tag
}

function formatCredit(value: number): string {
  return Number.isInteger(value)
    ? String(value)
    : value.toFixed(2).replace(/\.?0+$/, '')
}

function modelSeconds(model: MediaModel): string {
  const generation = model.videoGeneration
  if (!generation) {
    return '—'
  }
  if (generation.minSeconds !== null && generation.maxSeconds !== null) {
    return `${generation.minSeconds}–${generation.maxSeconds} 秒`
  }
  return '—'
}

function modelResolutions(model: MediaModel): string {
  const list = model.videoGeneration?.resolutions ?? []
  return list.length > 0
    ? list.join(' / ')
    : '—'
}

function modelRatios(model: MediaModel): string {
  const list = model.videoGeneration?.aspectRatios ?? []
  return list.length > 0
    ? list.join(' / ')
    : '—'
}

function modelPromptLimit(model: MediaModel): string {
  const limit = model.videoGeneration?.maxPromptLength
  return limit === null || limit === undefined
    ? '—'
    : `${limit} 字符`
}

function modelVideoSpec(model: MediaModel): string[] {
  const generation = model.videoGeneration
  if (!generation) {
    return []
  }
  const lines: string[] = []
  const resolutions = modelResolutions(model)
  const ratios = modelRatios(model)
  const promptLimit = modelPromptLimit(model)
  if (resolutions !== '—') {
    lines.push(`分辨率 ${resolutions}`)
  }
  if (ratios !== '—') {
    lines.push(`比例 ${ratios}`)
  }
  if (promptLimit !== '—') {
    lines.push(`prompt ≤ ${promptLimit}`)
  }
  return lines
}

function taskSpecText(task: MediaTask): string {
  const parts: string[] = []
  if (task.seconds !== null) {
    parts.push(`${task.seconds} 秒`)
  }
  if (task.resolution !== '') {
    parts.push(task.resolution)
  }
  return parts.length > 0
    ? parts.join(' · ')
    : '—'
}

function creditText(task: MediaTask): string {
  return task.credit === null
    ? '—'
    : `${formatCredit(task.credit)} 积分`
}
</script>

<template>
  <div class="md-page">
    <section class="mp-metrics md-kpi-grid" aria-label="媒体概览">
      <article class="mp-metric md-kpi">
        <header class="mp-metric-head">
          <span>媒体路由</span>
          <span class="md-badge" :class="config.enabled ? 'is-ok' : 'is-off'">
            {{ config.enabled ? 'ON' : 'OFF' }}
          </span>
        </header>
        <p class="mp-metric-value is-tight" :class="config.enabled ? 'is-live' : 'is-off'">
          {{ config.enabled ? '已开启' : '已关闭' }}
        </p>
        <p class="mp-metric-sub">
          {{ config.enabled ? '/v1/images/* · /v1/videos/*' : '关闭时相关接口不存在' }}
        </p>
      </article>

      <article class="mp-metric md-kpi">
        <header class="mp-metric-head">
          <span>媒体出口</span>
        </header>
        <p class="mp-metric-value is-tight is-sm">
          {{ REALM_LABELS[config.realm] ?? config.realm }}
        </p>
        <p class="mp-metric-sub">
          出站身份 {{ IDENTITY_LABELS[config.identity] ?? config.identity }}
        </p>
      </article>

      <article class="mp-metric md-kpi">
        <header class="mp-metric-head">
          <span>可用模型</span>
        </header>
        <p class="mp-metric-value is-tight">
          {{ modelsQuery.isPending.value ? '—' : models.length }}
        </p>
        <p class="mp-metric-sub">
          {{ modelsQuery.isPending.value ? '读取中…' : `目录区 ${REALM_LABELS[modelsQuery.data.value?.realm || previewRealm] ?? previewRealm}` }}
        </p>
      </article>

      <article class="mp-metric md-kpi">
        <header class="mp-metric-head">
          <span>进行中任务</span>
        </header>
        <p class="mp-metric-value is-tight">
          {{ stats?.pending ?? 0 }}
        </p>
        <p class="mp-metric-sub">
          排队 {{ stats?.waiting ?? stats?.queueDepth ?? 0 }} · 并发 {{ stats?.active ?? 0 }}/{{ stats?.concurrency ?? config.videoConcurrency }}
        </p>
      </article>
    </section>

    <div class="md-grid">
      <div
        class="md-config-shell"
        :class="{ 'is-open': configOpen }"
        :aria-hidden="!configOpen"
      >
        <section
          class="mp-panel mp-panel-col md-card md-config"
          aria-label="媒体能力配置"
        >
          <header class="mp-panel-head md-card-head">
            <h2 class="mp-panel-title">
              媒体能力
              <span class="md-badge is-channel">WorkBuddy</span>
            </h2>
            <button
              class="mp-btn is-compact md-btn is-ghost"
              type="button"
              title="收起配置面板，给创作台更大空间"
              @click="toggleConfigPanel"
            >
              <PanelLeftClose aria-hidden="true" />
              收起
            </button>
          </header>

          <div class="mp-panel-body md-card-body">
            <button
              type="button"
              role="switch"
              class="mp-switch-row"
              :aria-checked="form.enabled"
              @click="toggleEnabled"
            >
              <span class="mp-switch-text">
                <span class="mp-switch-title">开启生图 / 生视频路由</span>
                <span class="mp-switch-desc">默认关闭；每次生成按上游规则扣除账号积分，不走 token 计费。</span>
              </span>
              <span class="mp-switch" :class="{ 'is-on': form.enabled }" aria-hidden="true" />
            </button>

            <div class="md-field-grid">
              <label class="mp-field">
                <span class="mp-field-label">媒体出口</span>
                <Select
                  :model-value="form.realm"
                  :options="realmOptions"
                  trigger-class="w-full"
                  @update:model-value="(value) => { form.realm = String(value) }"
                />
              </label>
              <label class="mp-field">
                <span class="mp-field-label">出站身份</span>
                <Select
                  :model-value="form.identity"
                  :options="identityOptions"
                  trigger-class="w-full"
                  @update:model-value="(value) => { form.identity = String(value) }"
                />
              </label>
              <label class="mp-field">
                <span class="mp-field-label">每分钟生图上限</span>
                <input
                  v-model="form.imageMaxPerMinute"
                  class="mp-input is-sm"
                  :class="{ 'is-invalid': Boolean(errors.image_max_per_minute) }"
                  inputmode="numeric"
                  :placeholder="String(MEDIA_LIMITS.imageMaxPerMinute.min)"
                >
                <span class="md-hint">范围 {{ MEDIA_LIMITS.imageMaxPerMinute.min }}–{{ MEDIA_LIMITS.imageMaxPerMinute.max }}</span>
                <span v-if="errors.image_max_per_minute" class="md-error">{{ errors.image_max_per_minute }}</span>
              </label>
              <label class="mp-field">
                <span class="mp-field-label">视频时长上限（秒）</span>
                <input
                  v-model="form.videoMaxSeconds"
                  class="mp-input is-sm"
                  :class="{ 'is-invalid': Boolean(errors.video_max_seconds) }"
                  inputmode="numeric"
                >
                <span class="md-hint">范围 {{ MEDIA_LIMITS.videoMaxSeconds.min }}–{{ MEDIA_LIMITS.videoMaxSeconds.max }}，与模型上限取小</span>
                <span v-if="errors.video_max_seconds" class="md-error">{{ errors.video_max_seconds }}</span>
              </label>
              <label class="mp-field">
                <span class="mp-field-label">生视频并发</span>
                <input
                  v-model="form.videoConcurrency"
                  class="mp-input is-sm"
                  :class="{ 'is-invalid': Boolean(errors.video_concurrency) }"
                  inputmode="numeric"
                >
                <span class="md-hint">范围 {{ MEDIA_LIMITS.videoConcurrency.min }}–{{ MEDIA_LIMITS.videoConcurrency.max }}，超出先排队</span>
                <span v-if="errors.video_concurrency" class="md-error">{{ errors.video_concurrency }}</span>
              </label>
              <label class="mp-field">
                <span class="mp-field-label">每 Key 每日积分上限</span>
                <input
                  v-model="form.dailyCreditsPerKey"
                  class="mp-input is-sm"
                  :class="{ 'is-invalid': Boolean(errors.daily_credits_per_key) }"
                  inputmode="numeric"
                >
                <span class="md-hint">0 表示不限</span>
                <span v-if="errors.daily_credits_per_key" class="md-error">{{ errors.daily_credits_per_key }}</span>
              </label>
            </div>

            <p class="md-note">
              可选扩展（仅 WorkBuddy 渠道可用）。出站身份对应客户端请求头模式，桌面账号保持默认即可；生视频并发达到上限时新任务自动排队，排队期间不提交上游、不扣积分。
            </p>
          </div>

          <footer class="md-save-bar">
            <span class="md-hint">{{ dirty ? '有未保存的修改' : '已与服务器同步' }}</span>
            <div class="md-card-actions">
              <button class="mp-btn is-compact md-btn" type="button" :disabled="!dirty" @click="reset">
                <RotateCcw aria-hidden="true" />
                重置
              </button>
              <button
                class="mp-btn is-compact md-btn is-primary"
                type="button"
                :disabled="!dirty || saveMutation.isPending.value"
                @click="submit"
              >
                <Save aria-hidden="true" />
                {{ saveMutation.isPending.value ? '保存中…' : '保存' }}
              </button>
            </div>
          </footer>
        </section>
      </div>

      <section class="mp-panel mp-panel-col md-card md-workspace" aria-label="媒体工作区">
        <header class="mp-panel-head md-card-head">
          <div class="mp-tabs" role="tablist" aria-label="媒体工作区视图">
            <button
              type="button"
              role="tab"
              class="mp-tab md-tab-with-icon"
              :class="{ 'is-active': activeTab === 'studio' }"
              :aria-selected="activeTab === 'studio'"
              @click="activeTab = 'studio'"
            >
              <Sparkles :size="12" aria-hidden="true" />
              <span>创作台</span>
            </button>
            <button
              type="button"
              role="tab"
              class="mp-tab md-tab-with-icon"
              :class="{ 'is-active': activeTab === 'models' }"
              :aria-selected="activeTab === 'models'"
              @click="activeTab = 'models'"
            >
              <span>可用模型</span>
              <span class="md-tab-count">{{ models.length }}</span>
            </button>
            <button
              type="button"
              role="tab"
              class="mp-tab md-tab-with-icon"
              :class="{ 'is-active': activeTab === 'tasks' }"
              :aria-selected="activeTab === 'tasks'"
              @click="activeTab = 'tasks'"
            >
              <span>任务队列</span>
              <span
                class="md-tab-count"
                :class="{ 'is-active-badge': (stats?.pending ?? 0) > 0 }"
              >
                {{ tasks.length }}
              </span>
            </button>
          </div>

          <div class="md-card-actions">
            <button
              v-if="activeTab === 'studio' && (studioRef?.entryCount ?? 0) > 0"
              class="mp-btn is-compact md-btn is-ghost"
              type="button"
              @click="clearStudio"
            >
              <Trash2 aria-hidden="true" />
              清空记录
            </button>

            <template v-if="activeTab === 'models'">
              <div class="mp-tabs" role="group" aria-label="预览出口">
                <button
                  v-for="item in config.realms"
                  :key="item"
                  type="button"
                  class="mp-tab"
                  :class="{ 'is-active': previewRealm === item }"
                  :aria-pressed="previewRealm === item"
                  @click="previewRealmOverride = item"
                >
                  {{ REALM_LABELS[item] ?? item }}
                </button>
              </div>
              <button
                class="mp-btn is-compact md-btn is-ghost"
                type="button"
                :disabled="modelsQuery.isFetching.value"
                @click="modelsQuery.refetch()"
              >
                <RefreshCw aria-hidden="true" :class="{ 'is-spinning': modelsQuery.isFetching.value }" />
                重新读取
              </button>
            </template>

            <button
              v-if="activeTab === 'tasks'"
              class="mp-btn is-compact md-btn is-ghost"
              type="button"
              :disabled="tasksQuery.isFetching.value"
              @click="tasksQuery.refetch()"
            >
              <RefreshCw aria-hidden="true" :class="{ 'is-spinning': tasksQuery.isFetching.value }" />
              刷新
            </button>

            <button
              class="mp-btn is-compact md-btn is-ghost"
              type="button"
              @click="openGuide()"
            >
              <Code2 aria-hidden="true" />
              接入示例
            </button>

            <button
              class="mp-btn is-compact md-btn"
              :class="configOpen ? 'is-ghost' : ''"
              type="button"
              @click="toggleConfigPanel"
            >
              <SlidersHorizontal aria-hidden="true" />
              <span>{{ configOpen ? '收起配置' : '路由配置' }}</span>
              <span v-if="dirty" class="md-dirty-dot" aria-hidden="true" />
            </button>
          </div>
        </header>

        <div class="mp-panel-body is-flush md-workspace-body">
          <MediaStudio
            v-show="activeTab === 'studio'"
            ref="studioRef"
            :enabled="config.enabled"
            :video-max-seconds="config.videoMaxSeconds"
            :models="models"
            :tasks="tasks"
            :selected-model="studioModel"
            :selected-version="studioSelectVersion"
            @video-submitted="handleVideoSubmitted"
            @preview-video="(task) => { previewTask = task }"
            @cancel-video="cancelTask"
            @open-config="openConfigPanel"
          />

          <template v-if="activeTab === 'models'">
            <div v-if="modelsQuery.isPending.value" class="mp-empty md-empty">
              <Clapperboard aria-hidden="true" />
              <p class="mp-empty-title">
                正在读取媒体目录
              </p>
            </div>
            <div v-else-if="modelsQuery.isError.value" class="mp-empty md-empty is-danger">
              <p class="mp-empty-title">
                读取失败
              </p>
              <p class="mp-empty-desc">
                {{ modelsQuery.error.value instanceof Error ? modelsQuery.error.value.message : '请稍后重试' }}
              </p>
            </div>
            <div v-else-if="models.length === 0" class="mp-empty md-empty">
              <Clapperboard aria-hidden="true" />
              <p class="mp-empty-title">
                该区目录里没有媒体模型
              </p>
              <p class="mp-empty-desc">
                账号可能没有生图 / 生视频权限，或该出口没有可用模型。
              </p>
            </div>
            <DataTable
              v-else
              :min-width="760"
              aria-label="媒体模型"
            >
              <template #colgroup>
                <col>
                <col style="width: 118px">
                <col style="width: 126px">
                <col style="width: 82px">
                <col style="width: 175px">
                <col style="width: 120px">
              </template>
              <template #head>
                <th scope="col">
                  模型
                </th>
                <th scope="col">
                  能力
                </th>
                <th scope="col">
                  积分
                </th>
                <th scope="col">
                  时长
                </th>
                <th scope="col">
                  视频参数
                </th>
                <th scope="col">
                  操作
                </th>
              </template>
              <tr v-for="model in models" :key="model.id">
                <td>
                  <div class="md-model-name">
                    {{ model.name }}
                  </div>
                  <button
                    type="button"
                    class="md-model-id-btn"
                    title="点击复制模型 ID"
                    @click="copyModelId(model.id)"
                  >
                    <span>{{ model.id }}</span>
                    <Copy class="md-copy-icon" aria-hidden="true" />
                  </button>
                </td>
                <td>
                  <span v-for="tag in model.tags" :key="tag" class="md-badge is-tag">{{ tagLabel(tag) }}</span>
                  <span v-if="model.tags.length === 0" class="md-faint">—</span>
                </td>
                <td class="md-mono">
                  <template v-if="formatMediaModelCredit(model).length > 0">
                    <div v-for="line in formatMediaModelCredit(model)" :key="line" class="md-nowrap">
                      {{ line }}
                    </div>
                  </template>
                  <span v-else class="md-faint">—</span>
                </td>
                <td class="md-nowrap">
                  {{ modelSeconds(model) }}
                </td>
                <td class="md-mono">
                  <template v-if="modelVideoSpec(model).length > 0">
                    <div v-for="line in modelVideoSpec(model)" :key="line">
                      {{ line }}
                    </div>
                  </template>
                  <span v-else class="md-faint">—</span>
                </td>
                <td>
                  <div class="md-row-actions">
                    <button
                      type="button"
                      class="mp-btn is-compact md-btn is-ghost"
                      title="查看该模型的调用代码"
                      @click="openGuide(model)"
                    >
                      示例
                    </button>
                    <button
                      type="button"
                      class="mp-btn is-compact md-btn is-ghost"
                      title="切到创作台使用该模型"
                      @click="useModelInStudio(model)"
                    >
                      去创作
                    </button>
                  </div>
                </td>
              </tr>
            </DataTable>
          </template>

          <template v-if="activeTab === 'tasks'">
            <div v-if="tasksQuery.isPending.value" class="mp-empty md-empty">
              <p class="mp-empty-title">
                正在读取任务
              </p>
            </div>
            <div v-else-if="tasksQuery.isError.value" class="mp-empty md-empty is-danger">
              <p class="mp-empty-title">
                读取任务失败
              </p>
              <p class="mp-empty-desc">
                {{ tasksQuery.error.value instanceof Error ? tasksQuery.error.value.message : '请稍后重试' }}
              </p>
            </div>
            <div v-else-if="tasks.length === 0" class="mp-empty md-empty">
              <Clapperboard aria-hidden="true" />
              <p class="mp-empty-title">
                还没有视频任务
              </p>
              <p class="mp-empty-desc">
                在创作台或通过 /v1/videos 提交后任务会出现在这里，存在进行中任务时每 3 秒自动刷新。
              </p>
              <div class="md-empty-actions">
                <button
                  type="button"
                  class="mp-btn is-compact md-btn"
                  @click="openGuide(null, 'video')"
                >
                  <Code2 aria-hidden="true" />
                  查看接入示例
                </button>
                <button
                  type="button"
                  class="mp-btn is-compact md-btn is-primary"
                  @click="activeTab = 'studio'"
                >
                  <Sparkles aria-hidden="true" />
                  前往创作台
                </button>
              </div>
            </div>
            <DataTable
              v-else
              :min-width="800"
              aria-label="最近媒体任务"
            >
              <template #colgroup>
                <col style="width: 200px">
                <col style="width: 150px">
                <col style="width: 110px">
                <col style="width: 110px">
                <col style="width: 80px">
                <col style="width: 130px">
                <col style="width: 120px">
              </template>
              <template #head>
                <th scope="col">
                  任务
                </th>
                <th scope="col">
                  状态
                </th>
                <th scope="col">
                  模型
                </th>
                <th scope="col">
                  规格
                </th>
                <th scope="col">
                  积分
                </th>
                <th scope="col">
                  提交时间
                </th>
                <th scope="col">
                  操作
                </th>
              </template>
              <tr v-for="task in tasks" :key="task.id">
                <td class="md-mono">
                  {{ task.id }}
                </td>
                <td>
                  <span class="md-badge" :class="`is-${mediaTaskStatusMeta(task).tone}`">
                    {{ mediaTaskStatusMeta(task).label }}
                  </span>
                  <div
                    v-if="task.error && mediaTaskStatusMeta(task).tone !== 'cancelled'"
                    class="md-error-line"
                    :title="task.error.message"
                  >
                    {{ task.error.code || '错误' }}{{ task.error.message ? `：${task.error.message}` : '' }}
                  </div>
                </td>
                <td class="md-mono">
                  {{ task.model || '—' }}
                </td>
                <td class="md-nowrap">
                  {{ taskSpecText(task) }}
                </td>
                <td class="md-mono md-nowrap">
                  {{ creditText(task) }}
                </td>
                <td class="md-nowrap">
                  {{ formatDateTime(task.createdAt) }}
                </td>
                <td>
                  <div v-if="task.url" class="md-task-actions">
                    <button
                      class="mp-btn is-compact md-btn is-ghost"
                      type="button"
                      @click="previewTask = task"
                    >
                      <Play aria-hidden="true" />
                      预览
                    </button>
                    <a class="md-link" :href="task.url" download target="_blank" rel="noopener">
                      <Download aria-hidden="true" />
                      下载
                    </a>
                  </div>
                  <button
                    v-else-if="canCancel(task)"
                    class="mp-btn is-compact md-btn is-ghost is-danger"
                    type="button"
                    :disabled="cancellingId === task.id || isLocked(task.id)"
                    @click="cancelTask(task)"
                  >
                    <X aria-hidden="true" />
                    {{ cancellingId === task.id ? '取消中…' : '取消' }}
                  </button>
                  <span v-else class="md-faint">—</span>
                </td>
              </tr>
            </DataTable>
          </template>
        </div>

        <footer v-if="activeTab === 'tasks' && stats" class="mp-panel-foot">
          排队 {{ stats.waiting }} 条 · 进行中 {{ stats.active }}/{{ stats.concurrency }} · 占用账号 {{ stats.busyAccounts }} · 共 {{ stats.total }} 条
        </footer>
      </section>
    </div>

    <MediaGuideDialog
      :open="guideOpen"
      :enabled="config.enabled"
      :models="models"
      :initial-model="guideModel"
      :initial-mode="guideMode"
      @update:open="(next) => { guideOpen = next }"
    />

    <Dialog
      :open="Boolean(previewTask)"
      size="lg"
      :title="previewTask?.id ?? ''"
      :description="previewTask?.model || undefined"
      @update:open="(next) => { if (!next) previewTask = null }"
    >
      <div v-if="previewTask" class="md-modal-body">
        <video class="md-video" :src="previewTask.url" controls autoplay />
      </div>
      <div v-if="previewTask" class="md-preview-actions">
        <a class="mp-btn is-compact md-btn" :href="previewTask.url" download target="_blank" rel="noopener">
          <Download aria-hidden="true" />
          下载
        </a>
        <button class="mp-btn is-compact md-btn is-ghost" type="button" @click="previewTask = null">
          <X aria-hidden="true" />
          关闭
        </button>
      </div>
    </Dialog>
  </div>
</template>

<style scoped src="./media.css"></style>
