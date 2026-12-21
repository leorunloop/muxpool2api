import type { MediaFormState } from '@/features/media/payload'
import type { MediaModel, MediaTask } from '@/features/media/types'
import { useMutation, useQuery, useQueryClient } from '@tanstack/vue-query'
import { computed, onBeforeUnmount, reactive, ref, watch } from 'vue'
import { onBeforeRouteLeave } from 'vue-router'
import { toast } from 'vue-sonner'
import { fetchMediaModels, fetchMediaTasks } from '@/api/modules/media'
import { fetchSettingsDetail, saveSettingsPatch } from '@/api/modules/settings'
import { queryKeys } from '@/api/queryKeys'
import { confirm } from '@/components/common/confirm-dialog/useConfirm'
import { isMediaTaskActive, normalizeMediaConfig } from '@/features/media/normalize'
import { buildMediaPatch, mediaFormFrom, mediaSignature, validateMediaSettings } from '@/features/media/payload'
import { useTopbarStore } from '@/stores/topbar'

const TASKS_LIMIT = 50

/** 媒体生成页的数据与配置表单：查询、脏态、校验与保存全部收在这里。 */
export function useMediaData() {
  const topbar = useTopbarStore()
  const queryClient = useQueryClient()
  // ------------------------------------------------------------------ 查询
  const configQuery = useQuery({
    queryKey: queryKeys.settings.detail,
    queryFn: fetchSettingsDetail,
  })

  const config = computed(() => normalizeMediaConfig(configQuery.data.value))
  const previewRealmOverride = ref('')
  const previewRealm = computed(() => previewRealmOverride.value || config.value.realm)

  const modelsQuery = useQuery({
    queryKey: computed(() => queryKeys.media.models(previewRealm.value)),
    queryFn: async () => fetchMediaModels(previewRealm.value),
  })

  const tasksQuery = useQuery({
    queryKey: queryKeys.media.tasks(TASKS_LIMIT),
    queryFn: async () => fetchMediaTasks(TASKS_LIMIT),
    refetchInterval: (query) => {
      const data = query.state.data
      if (!data) {
        return false
      }
      return data.stats.pending > 0 || data.tasks.some(task => isMediaTaskActive(task.status))
        ? 3000
        : false
    },
  })

  const models = computed<MediaModel[]>(() => modelsQuery.data.value?.models ?? [])
  const tasks = computed<MediaTask[]>(() => tasksQuery.data.value?.tasks ?? [])
  const stats = computed(() => tasksQuery.data.value?.stats ?? null)
  const hasActiveTasks = computed(() => (stats.value?.pending ?? 0) > 0
    || tasks.value.some(task => isMediaTaskActive(task.status)))
  const busy = computed(() => modelsQuery.isFetching.value || tasksQuery.isFetching.value)

  function refreshAll(): void {
    void configQuery.refetch()
    void modelsQuery.refetch()
    void tasksQuery.refetch()
  }

  // ------------------------------------------------------------------ 配置表单
  const form = reactive<MediaFormState>(mediaFormFrom(normalizeMediaConfig({})))
  const baseline = ref<MediaFormState | null>(null)

  function cloneForm(source: MediaFormState): MediaFormState {
    return { ...source }
  }

  watch(() => configQuery.data.value, (raw) => {
    if (raw === undefined || raw === null) {
      return
    }
    const next = mediaFormFrom(normalizeMediaConfig(raw))
    if (baseline.value === null) {
      baseline.value = cloneForm(next)
      Object.assign(form, cloneForm(next))
      return
    }
    if (mediaSignature(form) !== mediaSignature(baseline.value)) {
      return
    }
    baseline.value = cloneForm(next)
    Object.assign(form, cloneForm(next))
  }, { immediate: true })

  const errors = computed(() => validateMediaSettings(form))
  const dirty = computed(() => baseline.value !== null
    && mediaSignature(form) !== mediaSignature(baseline.value))

  const statusText = computed(() => {
    if (dirty.value) {
      return '有未保存的修改'
    }
    return config.value.enabled
      ? '媒体路由已开启'
      : '媒体路由已关闭'
  })

  watch([statusText, dirty, hasActiveTasks], () => {
    topbar.setActions({
      statusText: statusText.value,
      statusTone: dirty.value ? 'fallback' : 'muted',
      syncLabel: hasActiveTasks.value ? '轮询 · 3s' : undefined,
      refresh: refreshAll,
      busy,
    })
  }, { immediate: true })

  onBeforeUnmount(() => topbar.clearActions())

  onBeforeRouteLeave(async () => {
    if (!dirty.value) {
      return true
    }
    return confirm({
      title: '离开媒体生成页？',
      description: '媒体能力配置还有未保存的修改，确定要放弃吗？',
      danger: true,
    })
  })

  const saveMutation = useMutation({
    mutationFn: async (patch: Record<string, unknown>) => saveSettingsPatch(patch),
    onSuccess: async () => {
      baseline.value = cloneForm(form)
      previewRealmOverride.value = ''
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: queryKeys.settings.detail }),
        queryClient.invalidateQueries({ queryKey: queryKeys.media.all }),
      ])
      toast.success(form.enabled
        ? '媒体路由已开启：/v1/images/* 与 /v1/videos/* 可用'
        : '媒体路由已关闭：相关接口返回 404')
    },
    onError: (error: unknown) => {
      toast.error(error instanceof Error
        ? error.message
        : '保存失败')
    },
  })

  function reset(): void {
    if (baseline.value) {
      Object.assign(form, cloneForm(baseline.value))
    }
  }

  function submit(): void {
    if (Object.keys(errors.value).length > 0) {
      toast.error('请先修正表单中的错误')
      return
    }
    if (baseline.value === null) {
      toast.error('还没有读到服务器配置')
      return
    }
    const patch = buildMediaPatch(baseline.value, form)
    if (Object.keys(patch).length === 0) {
      toast.info('没有需要保存的更改')
      return
    }
    saveMutation.mutate(patch)
  }

  function toggleEnabled(): void {
    form.enabled = !form.enabled
  }
  return {
    configQuery,
    config,
    previewRealmOverride,
    previewRealm,
    modelsQuery,
    tasksQuery,
    models,
    tasks,
    stats,
    hasActiveTasks,
    busy,
    refreshAll,
    form,
    baseline,
    errors,
    dirty,
    statusText,
    saveMutation,
    reset,
    submit,
    toggleEnabled,
  }
}
