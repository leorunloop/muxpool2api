<script setup lang="ts">
import type { SelectOption } from '@/components/ui/select/types'
import type { UpdatesConfigFormState } from '@/features/settings/payload'
import type { SettingsUpdates } from '@/features/settings/types'
import { useMutation, useQuery, useQueryClient } from '@tanstack/vue-query'
import { ArchiveRestore, CheckCircle2, Download, ExternalLink, PackageCheck, RefreshCw, SlidersHorizontal, UploadCloud } from 'lucide-vue-next'
import { computed, reactive, ref, watch } from 'vue'
import { toast } from 'vue-sonner'
import {
  checkUpdates,
  fetchSettingsDetail,
  fetchUpdateBackups,
  fetchUpdates,
  requestUpdateInstall,
  requestUpdateRollback,
  saveSettingsPatch,
} from '@/api/modules/settings'
import { queryKeys } from '@/api/queryKeys'
import { confirm } from '@/components/common/confirm-dialog/useConfirm'
import DataTable from '@/components/common/data-table/index.vue'
import Select from '@/components/ui/select/index.vue'
import {
  isUpdateInstallationActive,
  normalizeUpdatesConfig,
} from '@/features/settings/normalize'
import {
  buildUpdatesConfigPatch,
  updatesConfigFormFrom,
  updatesConfigSignature,
  validateUpdatesConfig,
} from '@/features/settings/payload'

const emit = defineEmits<{ 'update:dirty': [dirty: boolean] }>()
const queryClient = useQueryClient()

const STATE_LABELS: Record<string, string> = {
  idle: '空闲',
  queued: '排队中',
  downloading: '下载中',
  verifying: '校验中',
  backing_up: '备份中',
  stopping: '停止服务',
  applying: '写入中',
  restoring: '恢复中',
  restarting: '重启中',
  checking: '校验安装包',
  rolling_back: '回退中',
  succeeded: '安装成功',
  restored: '已恢复',
  rolled_back: '已回退',
  failed: '任务失败',
  unavailable: '不可用',
}

const updatesQuery = useQuery({
  queryKey: queryKeys.settings.updates,
  queryFn: fetchUpdates,
  // 安装任务进行中才轮询，空闲时完全不打扰后端
  refetchInterval: (query) => {
    const data = query.state.data as SettingsUpdates | undefined
    return data && isUpdateInstallationActive(data.installation.state)
      ? 2500
      : false
  },
})

const configQuery = useQuery({
  queryKey: queryKeys.settings.detail,
  queryFn: fetchSettingsDetail,
})

const backupsQuery = useQuery({
  queryKey: queryKeys.settings.updatesBackups,
  queryFn: fetchUpdateBackups,
})

const updates = computed(() => updatesQuery.data.value ?? null)
const backups = computed(() => backupsQuery.data.value ?? null)
const installState = computed(() => updates.value?.installation.state ?? 'idle')
const installActive = computed(() => isUpdateInstallationActive(installState.value))
const installLabel = computed(() => STATE_LABELS[installState.value] ?? installState.value)

watch(installActive, (active, previous) => {
  if (previous && !active) {
    void queryClient.invalidateQueries({ queryKey: queryKeys.settings.updatesBackups })
  }
})

// ------------------------------------------------------------------ 更新策略表单
const form = reactive<UpdatesConfigFormState>(updatesConfigFormFrom(normalizeUpdatesConfig({})))
const baseline = ref<UpdatesConfigFormState | null>(null)

const settings = computed(() => normalizeUpdatesConfig(configQuery.data.value))
const keepBackupsMax = computed(() => settings.value.keepBackupsMax)

function cloneForm(source: UpdatesConfigFormState): UpdatesConfigFormState {
  return { ...source }
}

const dirty = computed(() => baseline.value !== null
  && updatesConfigSignature(form) !== updatesConfigSignature(baseline.value))
const errors = computed(() => validateUpdatesConfig(form, keepBackupsMax.value))

watch(dirty, value => emit('update:dirty', value), { immediate: true })

watch(() => configQuery.data.value, (raw) => {
  if (!raw || dirty.value) {
    return
  }
  const formState = updatesConfigFormFrom(normalizeUpdatesConfig(raw))
  baseline.value = cloneForm(formState)
  Object.assign(form, cloneForm(formState))
}, { immediate: true })

// 代理槽位可能在其它页面被删掉：仍保留当前值展示，但提示已失效，不静默改写
const slotMissing = computed(() => form.updateCheckProxySlot !== ''
  && !settings.value.proxySlotOptions.some(item => item.id === form.updateCheckProxySlot))

const updateCheckProxySlotOptions = computed<SelectOption[]>(() => {
  const options: SelectOption[] = [
    { value: '', label: '直连（不使用代理槽位）' },
  ]
  if (slotMissing.value) {
    options.push({
      value: form.updateCheckProxySlot,
      label: `${form.updateCheckProxySlot}（已失效）`,
      disabled: true,
    })
  }
  for (const slot of settings.value.proxySlotOptions) {
    options.push({
      value: slot.id,
      label: `${slot.label}${slot.enabled ? '' : '（已禁用）'}`,
    })
  }
  return options
})

const saveMutation = useMutation({
  mutationFn: (patch: Record<string, unknown>) => saveSettingsPatch(patch),
  onSuccess: async (reply) => {
    baseline.value = cloneForm(form)
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: queryKeys.settings.detail }),
      queryClient.invalidateQueries({ queryKey: queryKeys.settings.updates }),
      queryClient.invalidateQueries({ queryKey: queryKeys.settings.updatesBackups }),
    ])
    const pruned = (reply as { pruned_backups?: unknown } | null)?.pruned_backups
    if (Array.isArray(pruned) && pruned.length > 0) {
      toast.success(`更新策略已保存，已清理 ${pruned.length} 份旧备份：${pruned.join('、')}`)
      return
    }
    toast.success('更新策略已保存')
  },
  onError: (error: unknown) => toast.error(error instanceof Error
    ? error.message
    : '保存失败'),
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
  const patch = buildUpdatesConfigPatch(baseline.value ?? form, form)
  if (Object.keys(patch).length === 0) {
    baseline.value = cloneForm(form)
    toast.info('没有需要保存的更改')
    return
  }
  saveMutation.mutate(patch)
}

// ------------------------------------------------------------------ 检查 / 安装 / 回退
const checkMutation = useMutation({
  mutationFn: checkUpdates,
  onSuccess: async () => {
    await queryClient.invalidateQueries({ queryKey: queryKeys.settings.updates })
    toast.success('已触发更新检查')
  },
  onError: error => toast.error(error instanceof Error
    ? error.message
    : '检查失败'),
})

const installPending = ref(false)
const rollbackVersion = ref('')

const canInstall = computed(() => {
  const value = updates.value
  if (!value) {
    return false
  }
  return value.installEnabled
    && value.updateAvailable
    && !installActive.value
    && value.lastError === ''
    && value.latestTag !== ''
    && value.releaseUrl !== ''
})

async function installUpdate(): Promise<void> {
  const value = updates.value
  if (!value || !canInstall.value || installPending.value) {
    return
  }
  const accepted = await confirm({
    title: '安装更新？',
    description: `将从 ${value.currentVersion} 升级到 ${value.latestTag || value.latestVersion}。安装期间服务会短暂停止并重启，面板可能断开数十秒。`,
    confirmText: '开始安装',
    danger: true,
  })
  if (!accepted) {
    return
  }
  installPending.value = true
  try {
    const result = await requestUpdateInstall()
    if (!result.ok) {
      toast.error(result.message || '安装更新失败')
      return
    }
    toast.success(result.message || '更新任务已排队，正在执行')
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: queryKeys.settings.updates }),
    ])
  }
  finally {
    installPending.value = false
  }
}

async function rollbackTo(version: string): Promise<void> {
  if (!backups.value?.rollbackEnabled || installActive.value || rollbackVersion.value !== '') {
    return
  }
  const accepted = await confirm({
    title: `回退到 ${version}？`,
    description: '回退会覆盖当前程序文件并重启服务，期间面板不可用；账号与用量数据不会被改动。',
    confirmText: '开始回退',
    danger: true,
  })
  if (!accepted) {
    return
  }
  rollbackVersion.value = version
  try {
    const result = await requestUpdateRollback(version)
    if (!result.ok) {
      toast.error(result.message || '回退失败')
      return
    }
    toast.success(result.message || `已开始回退到 ${version}`)
    await queryClient.invalidateQueries({ queryKey: queryKeys.settings.updates })
  }
  finally {
    rollbackVersion.value = ''
  }
}

function backupDisabledReason(version: string, complete: boolean): string {
  if (!backups.value?.rollbackEnabled) {
    return '当前部署未启用回退'
  }
  if (installActive.value) {
    return '已有更新任务在执行'
  }
  if (!complete) {
    return '备份不完整，不能回退'
  }
  if (version === (backups.value.currentVersion || updates.value?.currentVersion)) {
    return '已是当前运行版本'
  }
  return ''
}
</script>

<template>
  <div class="mp-stack">
    <section class="mp-panel">
      <header class="mp-panel-head">
        <h2 class="mp-panel-title">
          <UploadCloud aria-hidden="true" />
          更新检查
          <span
            v-if="updates"
            class="mp-badge"
            :class="updates.updateAvailable ? 'is-warn' : 'is-ok'"
          >
            <span class="sx-dot" :class="updates.updateAvailable ? 'is-warn' : 'is-ok'" />
            {{ updates.updateAvailable ? `可升级到 ${updates.latestVersion || updates.latestTag}` : '已是最新' }}
          </span>
        </h2>
        <div class="mp-panel-actions">
          <button
            type="button"
            class="mp-btn is-compact"
            :class="{ 'is-primary': updates?.updateAvailable === true }"
            :disabled="checkMutation.isPending.value || updates?.checking === true"
            @click="checkMutation.mutate()"
          >
            <RefreshCw aria-hidden="true" />
            {{ checkMutation.isPending.value ? '检查中' : '立即检查' }}
          </button>
        </div>
      </header>

      <div class="mp-panel-body">
        <div v-if="updatesQuery.isPending.value" class="mp-skeleton" style="height: 64px" />
        <p v-else-if="updatesQuery.isError.value" class="mp-field-error">
          读取失败：{{ updatesQuery.error.value instanceof Error ? updatesQuery.error.value.message : '未知错误' }}
        </p>
        <template v-else-if="updates">
          <div class="sx-stat-grid is-4">
            <div class="sx-stat">
              <span class="sx-stat-label">当前版本</span>
              <span class="sx-stat-value is-mono">{{ updates.currentVersion }}</span>
            </div>
            <div class="sx-stat">
              <span class="sx-stat-label">远端版本</span>
              <span class="sx-stat-value is-mono">{{ updates.latestVersion || '—' }}</span>
            </div>
            <div class="sx-stat">
              <span class="sx-stat-label">上次检查</span>
              <span class="sx-stat-value is-muted">{{ updates.lastAttempt || '—' }}</span>
            </div>
            <div class="sx-stat">
              <span class="sx-stat-label">上次成功</span>
              <span class="sx-stat-value is-muted">{{ updates.lastSuccess || '—' }}</span>
            </div>
          </div>

          <p v-if="updates.publishedAt" class="sx-meta">
            发布时间 {{ updates.publishedAt }}
          </p>

          <div v-if="installState !== 'idle'" class="sx-alert" :class="installState === 'failed' ? 'is-danger' : 'is-ok'">
            <span>
              <strong>{{ installLabel }}</strong>
              <template v-if="updates.installation.version"> · 版本 {{ updates.installation.version }}</template>
              <template v-if="updates.installation.message"> · {{ updates.installation.message }}</template>
              <template v-if="updates.installation.updatedAt"> · {{ updates.installation.updatedAt }}</template>
            </span>
          </div>

          <p v-if="updates.lastError" class="sx-alert is-danger">
            <span>上次失败：{{ updates.lastError }}</span>
          </p>
          <p v-if="updates.message" class="sx-note">
            {{ updates.message }}
          </p>
          <p v-if="!updates.installEnabled" class="sx-note">
            当前部署未启用在线安装执行器（便携包 / systemd / external），只能查看版本与手动检查。
          </p>

          <div class="mp-panel-actions">
            <button
              v-if="updates.installEnabled"
              type="button"
              class="mp-btn is-compact is-primary"
              :disabled="!canInstall || installPending"
              @click="installUpdate"
            >
              <PackageCheck aria-hidden="true" />
              {{ installPending ? '提交中…' : '安装更新' }}
            </button>
            <a
              v-if="updates.releaseUrl"
              :href="updates.releaseUrl"
              target="_blank"
              rel="noreferrer noopener"
              class="mp-btn is-compact"
            >
              查看更新说明
              <ExternalLink aria-hidden="true" />
            </a>
          </div>
        </template>
      </div>

      <footer class="mp-panel-foot">
        <span>
          <Download aria-hidden="true" />
          版本检查可走独立出口；安装与回退由后端更新器执行，页面只负责排队与展示状态。
        </span>
      </footer>
    </section>

    <section class="mp-panel">
      <header class="mp-panel-head">
        <h2 class="mp-panel-title">
          <SlidersHorizontal aria-hidden="true" />
          自动检查与备份策略
        </h2>
        <span class="sx-tabbar-hint">保存后立即生效；保留份数超出上限时后端会回 400</span>
      </header>
      <div class="mp-panel-body">
        <label class="mp-switch-row">
          <span class="mp-switch-text">
            <span class="mp-switch-title">自动检查更新</span>
            <span class="mp-switch-desc">后台定期访问发布源，仅记录结果，不自动安装。</span>
          </span>
          <button
            type="button"
            class="mp-switch"
            role="switch"
            :aria-checked="form.updateCheckEnabled === true"
            @click="form.updateCheckEnabled = !form.updateCheckEnabled"
          />
        </label>

        <div class="sx-grid-2">
          <label class="mp-field">
            <span class="mp-field-label">检查更新使用的代理槽位</span>
            <Select
              :model-value="form.updateCheckProxySlot"
              :options="updateCheckProxySlotOptions"
              trigger-class="w-full"
              @update:model-value="(value) => { form.updateCheckProxySlot = String(value) }"
            />
            <span v-if="slotMissing" class="mp-caption is-danger">
              当前值 {{ form.updateCheckProxySlot }} 已不在槽位列表中，保存前请重新选择。
            </span>
            <span v-else class="mp-caption">只影响版本检查请求；安装包下载沿用同一出口。</span>
          </label>

          <label class="mp-field">
            <span class="mp-field-label">保留备份份数</span>
            <input
              v-model="form.keepBackups"
              class="mp-input"
              :class="{ 'is-invalid': Boolean(errors.keep_backups) }"
              inputmode="numeric"
              :placeholder="String(settings.keepBackups)"
            >
            <span class="mp-caption">范围 0–{{ keepBackupsMax }}；0 表示不留备份，保存后立即清理现有本地备份。</span>
            <span v-if="errors.keep_backups" class="mp-field-error">{{ errors.keep_backups }}</span>
          </label>
        </div>
      </div>
      <div class="mp-save-bar">
        <span class="sx-tabbar-hint">{{ dirty ? '有未保存的修改' : '已与服务器同步' }}</span>
        <div class="mp-panel-actions">
          <button class="mp-btn is-compact" type="button" :disabled="!dirty" @click="reset">
            重置
          </button>
          <button
            class="mp-btn is-compact is-primary"
            type="button"
            :disabled="!dirty || saveMutation.isPending.value"
            @click="submit"
          >
            {{ saveMutation.isPending.value ? '保存中…' : '保存' }}
          </button>
        </div>
      </div>
    </section>

    <section class="mp-panel">
      <header class="mp-panel-head">
        <h2 class="mp-panel-title">
          <ArchiveRestore aria-hidden="true" />
          备份与回退
          <span v-if="backups" class="mp-badge">
            保留 {{ backups.keepBackups }} / {{ backups.keepBackupsMax }}
          </span>
        </h2>
        <div class="mp-panel-actions">
          <span v-if="backups?.currentVersion" class="sx-tabbar-hint">
            当前 {{ backups.currentVersion }} · {{ backups.source || 'local' }}
          </span>
          <button type="button" class="mp-btn is-compact" :disabled="backupsQuery.isFetching.value" @click="backupsQuery.refetch()">
            <RefreshCw aria-hidden="true" />
            刷新
          </button>
        </div>
      </header>

      <div class="mp-panel-body">
        <div v-if="backupsQuery.isPending.value" class="mp-skeleton" style="height: 80px" />
        <p v-else-if="backupsQuery.isError.value" class="mp-field-error">
          读取失败：{{ backupsQuery.error.value instanceof Error ? backupsQuery.error.value.message : '未知错误' }}
        </p>
        <p v-else-if="backups && backups.message" class="sx-note">
          {{ backups.message }}
        </p>
        <div v-if="backups && backups.backups.length === 0" class="sx-empty">
          <p class="sx-empty-title">
            暂无可用备份
          </p>
          <p class="sx-empty-desc">
            {{ backups.rollbackEnabled ? '安装更新前会自动备一份程序目录。' : '当前部署未启用回退执行器。' }}
          </p>
        </div>
        <div v-else-if="backups">
          <DataTable class="sx-table-root">
            <template #head>
              <th>版本</th>
              <th>创建时间</th>
              <th>体积</th>
              <th>文件数</th>
              <th>完整性</th>
              <th class="is-right">
                操作
              </th>
            </template>
            <tr v-for="entry in backups.backups" :key="entry.version">
              <td class="is-mono">
                {{ entry.version }}
              </td>
              <td class="is-muted">
                {{ entry.createdAt || '—' }}
              </td>
              <td class="is-muted">
                {{ entry.sizeMb }} MB
              </td>
              <td class="is-muted">
                {{ entry.files }}
              </td>
              <td>
                <span class="mp-badge" :class="entry.complete ? 'is-ok' : 'is-danger'">
                  {{ entry.complete ? '完整' : `不完整${entry.reason ? `：${entry.reason}` : ''}` }}
                </span>
              </td>
              <td class="is-right">
                <button
                  type="button"
                  class="mp-btn is-compact"
                  :disabled="backupDisabledReason(entry.version, entry.complete) !== '' || rollbackVersion !== ''"
                  :title="backupDisabledReason(entry.version, entry.complete)"
                  @click="rollbackTo(entry.version)"
                >
                  <CheckCircle2 aria-hidden="true" />
                  {{ rollbackVersion === entry.version ? '回退中…' : '回退到此版本' }}
                </button>
              </td>
            </tr>
          </DataTable>
        </div>
      </div>
      <footer class="mp-panel-foot">
        <span>{{ backups && backups.rollbackEnabled ? '回退会覆盖程序文件并重启服务，数据目录不受影响。' : '未配置回退执行器（systemd / local），备份仅供人工处理。' }}</span>
      </footer>
    </section>
  </div>
</template>

<style scoped>
.mp-badge.is-ok {
  border-color: color-mix(in srgb, var(--emerald) 26%, transparent);
  background: color-mix(in srgb, var(--emerald) 10%, transparent);
  color: var(--emerald);
}

.mp-badge.is-warn {
  border-color: color-mix(in srgb, var(--amber) 26%, transparent);
  background: color-mix(in srgb, var(--amber) 10%, transparent);
  color: var(--amber);
}

.mp-badge.is-danger {
  border-color: color-mix(in srgb, var(--red) 26%, transparent);
  background: color-mix(in srgb, var(--red) 10%, transparent);
  color: var(--red);
}

.sx-dot {
  width: 6px;
  height: 6px;
  border-radius: 999px;
  background: var(--dot-ring-active);
}

.sx-dot.is-ok {
  background: var(--emerald);
}

.sx-dot.is-warn {
  background: var(--amber);
}

.sx-dot.is-danger {
  background: var(--red);
}

.mp-btn.is-primary {
  border-color: var(--accent-ink);
  background: var(--accent-ink);
  color: var(--accent-ink-fg);
}

.mp-btn.is-primary:hover:not(:disabled) {
  background: color-mix(in srgb, var(--accent-ink) 88%, var(--bg-surface));
}

.mp-btn.is-ghost {
  border-color: transparent;
  background: transparent;
}

.mp-btn.is-icon {
  width: 24px;
  height: 24px;
  padding: 0;
}

/* ---------------------------------------------------------------- 提示条 */
.sx-alert {
  display: flex;
  align-items: flex-start;
  gap: 6px;
  padding: 7px 9px;
  border: 1px solid color-mix(in srgb, var(--amber) 26%, transparent);
  border-radius: 6px;
  background: color-mix(in srgb, var(--amber) 10%, transparent);
  font-size: 12px;
  line-height: 1.5;
  color: var(--amber);
}

.sx-alert svg {
  flex-shrink: 0;
  width: 13px;
  height: 13px;
  margin-top: 1px;
}

.sx-alert.is-danger {
  border-color: color-mix(in srgb, var(--red) 26%, transparent);
  background: color-mix(in srgb, var(--red) 10%, transparent);
  color: var(--red);
}

.sx-alert.is-ok {
  border-color: color-mix(in srgb, var(--emerald) 26%, transparent);
  background: color-mix(in srgb, var(--emerald) 10%, transparent);
  color: var(--emerald);
}

/* ---------------------------------------------------------------- 统计条 */
.sx-stat-grid {
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
  gap: 8px;
}

.sx-stat-grid.is-4 {
  grid-template-columns: repeat(4, minmax(0, 1fr));
}

.sx-grid-2 {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(240px, 1fr));
  gap: 10px 12px;
}

@media (max-width: 960px) {
  .sx-stat-grid.is-4 {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }
}

.sx-stat {
  display: flex;
  flex-direction: column;
  gap: 3px;
  min-width: 0;
  padding: 9px 11px;
  border: 1px solid var(--border-subtle);
  border-radius: 6px;
  background: var(--bg-subtle);
}

.sx-stat-label {
  font-size: 11px;
  color: var(--text-muted);
}

.sx-stat-value {
  overflow: hidden;
  font-size: 15px;
  font-weight: 600;
  color: var(--text-strong);
  text-overflow: ellipsis;
  white-space: nowrap;
  font-variant-numeric: tabular-nums;
}

.sx-stat-value.is-mono {
  font-family: var(--font-mono);
  font-size: 13px;
}

.sx-stat-value.is-muted {
  font-size: 12px;
  font-weight: 500;
  color: var(--text-muted);
}

/* ---------------------------------------------------------------- 其它 */
.sx-meta {
  font-family: var(--font-mono);
  font-size: 11px;
  color: var(--text-muted);
  font-variant-numeric: tabular-nums;
}

.sx-empty {
  padding: 18px 12px;
  border: 1px dashed var(--border-default);
  border-radius: 6px;
  text-align: center;
}
.sx-empty-desc {
  margin-top: 3px;
  font-size: 11px;
  color: var(--text-muted);
}
.sx-empty-title {
  font-size: 12px;
  font-weight: 500;
  color: var(--text-secondary);
}

.sx-note {
  font-size: 11px;
  line-height: 1.55;
  color: var(--text-muted);
}

.sx-tabbar-hint {
  font-size: 12px;
  color: var(--text-faint);
  white-space: nowrap;
}

.sx-table-root {
  max-height: 320px;
  border: 1px solid var(--border-default);
  border-radius: 6px;
}
</style>
