<script setup lang="ts">
import type { AutoPoolFormState, AutoPoolRealm } from '@/features/settings/autoPool'
import type { PrivateDataMode, RoutingSettings } from '@/features/settings/types'
import { useMutation, useQuery, useQueryClient } from '@tanstack/vue-query'
import { Activity, Layers, Plug, Route } from 'lucide-vue-next'
import { computed, reactive, ref, watch } from 'vue'
import { toast } from 'vue-sonner'
import { fetchSettingsDetail, resetRestrictionHold, runQuotaScan, saveSettingsPatch } from '@/api/modules/settings'
import { queryKeys } from '@/api/queryKeys'
import DataTable from '@/components/common/data-table/index.vue'
import {
  AUTO_POOL_DEFAULTS,
  AUTO_POOL_MAX_FAILOVERS_MAX,
  AUTO_POOL_MAX_FAILOVERS_MIN,
  AUTO_POOL_REALM_LABELS,
  AUTO_POOL_REALMS,
  AUTO_POOL_STICKY_TTL_MAX,
  AUTO_POOL_STICKY_TTL_MIN,
  autoPoolErrors,
  autoPoolFormFrom,
  autoPoolSignature,
  buildAutoPoolPatch,
  normalizeAutoPoolSettings,
} from '@/features/settings/autoPool'
import { normalizeAutomationSettings, normalizeProtocolSettings, normalizeRoutingSettings } from '@/features/settings/normalize'
import {
  DAILY_CHAT_MODEL_PATTERN,
  MAX_QUOTA_SCAN_MODELS,
  parseQuotaScanModels,
  splitLines,
  uniqueLines,
} from '@/features/settings/payload'

const props = withDefaults(defineProps<{ hideSaveBar?: boolean }>(), {
  hideSaveBar: false,
})
const emit = defineEmits<{ 'update:dirty': [dirty: boolean] }>()
const queryClient = useQueryClient()

interface LiveGatewayForm {
  globalExpiringFirst: boolean
  windowProbe: boolean
  quotaScanModelsText: string
  dailyChatModelsText: string
  enableAnthropicMessages: boolean
  localWebTools: boolean
  privateData: PrivateDataMode
}

const PRIVATE_MODES: { value: PrivateDataMode, label: string }[] = [
  { value: 'auto', label: '自动' },
  { value: 'true', label: '始终发送用户标识' },
  { value: 'false', label: '始终脱敏' },
]

const query = useQuery({
  queryKey: queryKeys.settings.detail,
  queryFn: fetchSettingsDetail,
})

const form = reactive<LiveGatewayForm>({
  globalExpiringFirst: false,
  windowProbe: true,
  quotaScanModelsText: '',
  dailyChatModelsText: '',
  enableAnthropicMessages: true,
  localWebTools: false,
  privateData: 'auto',
})
const baseline = ref<LiveGatewayForm | null>(null)

function cloneForm(source: LiveGatewayForm): LiveGatewayForm {
  return { ...source }
}

function liveGatewaySignature(source: LiveGatewayForm): string {
  return JSON.stringify(source)
}

const autoPoolForm = reactive<AutoPoolFormState>({
  enabled: AUTO_POOL_DEFAULTS.enabled,
  stickyTtlSeconds: String(AUTO_POOL_DEFAULTS.stickyTtlSeconds),
  maxFailovers: String(AUTO_POOL_DEFAULTS.maxFailovers),
  excludeRealms: [],
})
const autoPoolBaseline = ref<AutoPoolFormState | null>(null)

function cloneAutoPool(source: AutoPoolFormState): AutoPoolFormState {
  return {
    enabled: source.enabled,
    stickyTtlSeconds: source.stickyTtlSeconds,
    maxFailovers: source.maxFailovers,
    excludeRealms: [...source.excludeRealms],
  }
}

const settings = computed<RoutingSettings>(() => normalizeRoutingSettings(query.data.value))
const automation = computed(() => normalizeAutomationSettings(query.data.value))
const scans = computed(() => settings.value.quotaScans)
const quotaModels = computed(() => parseQuotaScanModels(form.quotaScanModelsText))
const dailyChatModels = computed(() => splitLines(form.dailyChatModelsText))
const privateDataLabel = computed(() => {
  if (form.privateData === 'auto') {
    return '自动'
  }
  return form.privateData === 'true'
    ? '发送标识'
    : '脱敏'
})

const routingDirty = computed(() => baseline.value !== null
  && liveGatewaySignature(form) !== liveGatewaySignature(baseline.value))
const autoPoolDirty = computed(() => autoPoolBaseline.value !== null
  && autoPoolSignature(autoPoolForm) !== autoPoolSignature(autoPoolBaseline.value))
const dirty = computed(() => routingDirty.value || autoPoolDirty.value)

const errors = computed<Record<string, string>>(() => {
  const next: Record<string, string> = {}
  const rawQuotaItems = form.quotaScanModelsText
    .split(/[\n,]/)
    .map(item => item.trim())
    .filter(Boolean)
  if (rawQuotaItems.length > MAX_QUOTA_SCAN_MODELS) {
    next.quota_scan_models = `最多只能巡检 ${MAX_QUOTA_SCAN_MODELS} 个模型`
  }
  const maxDailyModels = automation.value.dailyChatModelsMax
  if (dailyChatModels.value.length > maxDailyModels) {
    next.daily_chat_models = `最多 ${maxDailyModels} 个候选模型`
  }
  else {
    const bad = dailyChatModels.value.filter(item => item.length > 64 || !DAILY_CHAT_MODEL_PATTERN.test(item))
    if (bad.length > 0) {
      next.daily_chat_models = `模型 id 只支持字母数字与 ._:-（≤64 字符）：${bad.slice(0, 3).join('、')}`
    }
  }
  return next
})
const autoPoolFieldErrors = computed(() => autoPoolErrors(autoPoolForm))

watch(dirty, value => emit('update:dirty', value), { immediate: true })

watch(() => query.data.value, (raw) => {
  if (!raw || dirty.value) {
    return
  }
  const routing = normalizeRoutingSettings(raw)
  const auto = normalizeAutomationSettings(raw)
  const protocol = normalizeProtocolSettings(raw)
  const next: LiveGatewayForm = {
    globalExpiringFirst: routing.switches.globalExpiringFirst,
    windowProbe: routing.switches.windowProbe,
    quotaScanModelsText: routing.quotaScanModels.join('\n'),
    dailyChatModelsText: auto.dailyChatModels.join('\n'),
    enableAnthropicMessages: protocol.switches.enableAnthropicMessages,
    localWebTools: protocol.switches.localWebTools,
    privateData: protocol.privateData,
  }
  baseline.value = cloneForm(next)
  Object.assign(form, cloneForm(next))
  const nextPool = autoPoolFormFrom(normalizeAutoPoolSettings((raw as { auto_pool?: unknown })?.auto_pool))
  autoPoolBaseline.value = cloneAutoPool(nextPool)
  Object.assign(autoPoolForm, cloneAutoPool(nextPool))
}, { immediate: true })

const saveMutation = useMutation({
  mutationFn: () => saveSettingsPatch({
    global_expiring_first: form.globalExpiringFirst,
    window_probe: form.windowProbe,
    quota_scan_models: parseQuotaScanModels(form.quotaScanModelsText),
    daily_chat_models: uniqueLines(splitLines(form.dailyChatModelsText)),
    auto_pool: buildAutoPoolPatch(autoPoolForm),
    enable_anthropic_messages: form.enableAnthropicMessages,
    local_web_tools: form.localWebTools,
    identity: { private_data: form.privateData },
  }),
  onSuccess: async () => {
    baseline.value = cloneForm(form)
    autoPoolBaseline.value = cloneAutoPool(autoPoolForm)
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: queryKeys.settings.detail }),
      queryClient.invalidateQueries({ queryKey: queryKeys.settings.overview }),
    ])
    toast.success('网关与协议设置已保存')
  },
  onError: (error: unknown) => {
    toast.error(error instanceof Error
      ? error.message
      : '保存失败')
  },
})

const scanMutation = useMutation({
  mutationFn: runQuotaScan,
  onSuccess: async (result) => {
    const payload = result as { msg?: string } | null
    toast.success(payload?.msg ?? '已触发额度巡检')
    await queryClient.invalidateQueries({ queryKey: queryKeys.settings.detail })
  },
  onError: (error: unknown) => {
    toast.error(error instanceof Error
      ? error.message
      : '额度巡检失败')
  },
})

const restrictionResetMutation = useMutation({
  mutationFn: resetRestrictionHold,
  onSuccess: async (reply) => {
    toast.success(reply.message)
    await queryClient.invalidateQueries({ queryKey: queryKeys.settings.detail })
  },
  onError: (error: unknown) => {
    toast.error(error instanceof Error
      ? error.message
      : '解除风控暂停失败')
  },
})

function reset() {
  if (baseline.value) {
    Object.assign(form, cloneForm(baseline.value))
  }
  if (autoPoolBaseline.value) {
    Object.assign(autoPoolForm, cloneAutoPool(autoPoolBaseline.value))
  }
}

function toggleExcludeRealm(realm: AutoPoolRealm, checked: boolean) {
  const set = new Set(autoPoolForm.excludeRealms)
  if (checked) {
    set.add(realm)
  }
  else {
    set.delete(realm)
  }
  autoPoolForm.excludeRealms = AUTO_POOL_REALMS.filter(item => set.has(item))
}

function submit() {
  if (Object.keys(errors.value).length > 0 || Object.keys(autoPoolFieldErrors.value).length > 0) {
    toast.error('请先修正表单中的错误')
    return
  }
  saveMutation.mutate()
}

function formatDue(seconds: number): string {
  if (seconds <= 0) {
    return '现在'
  }
  const minutes = Math.round(seconds / 60)
  return minutes >= 1
    ? `${minutes} 分钟后`
    : `${seconds} 秒后`
}

const saving = computed(() => saveMutation.isPending.value)

defineExpose({
  dirty,
  saving,
  reset,
  submit,
})
</script>

<template>
  <div class="mp-stack">
    <section class="mp-panel">
      <header class="mp-panel-head">
        <h2 class="mp-panel-title">
          <Route aria-hidden="true" />
          调度与风控
        </h2>
        <div class="mp-panel-actions">
          <button
            class="mp-btn is-compact is-ghost"
            type="button"
            :disabled="restrictionResetMutation.isPending.value"
            @click="restrictionResetMutation.mutate()"
          >
            {{ restrictionResetMutation.isPending.value ? '解除中…' : '解除风控暂停' }}
          </button>
        </div>
      </header>
      <div class="mp-panel-body">
        <label class="mp-switch-row">
          <span class="mp-switch-text">
            <span class="mp-switch-title">全局到期优先</span>
            <span class="mp-switch-desc">按账号额度到期时间排序，临近到期的优先消耗。</span>
          </span>
          <button
            type="button"
            class="mp-switch"
            role="switch"
            :aria-checked="form.globalExpiringFirst === true"
            @click="form.globalExpiringFirst = !form.globalExpiringFirst"
          />
        </label>
        <label class="mp-switch-row">
          <span class="mp-switch-text">
            <span class="mp-switch-title">额度窗口探针</span>
            <span class="mp-switch-desc">主动探测账号额度窗口，提前发现 429 限流。</span>
          </span>
          <button
            type="button"
            class="mp-switch"
            role="switch"
            :aria-checked="form.windowProbe === true"
            @click="form.windowProbe = !form.windowProbe"
          />
        </label>
        <div v-if="Object.keys(settings.restrictionHolds).length > 0" class="sx-note">
          暂停中的账号：
          <span v-for="(until, uid) in settings.restrictionHolds" :key="uid" class="sx-kv-inline">{{ uid.slice(0, 8) }}（{{ until }}s）</span>
        </div>
      </div>
    </section>

    <section class="mp-panel" data-section="auto-pool">
      <header class="mp-panel-head">
        <h2 class="mp-panel-title">
          <Layers aria-hidden="true" />
          全局自动池
        </h2>
        <div class="mp-panel-actions">
          <span class="sx-tabbar-hint">虚拟出口 auto · 跨通道临期优先调度，保存后立即生效</span>
        </div>
      </header>
      <div class="mp-panel-body sx-auto-pool-body">
        <label class="mp-switch-row">
          <span class="mp-switch-text">
            <span class="mp-switch-title">启用全局自动池</span>
            <span class="mp-switch-desc">在出口选择器里提供「全局自动（临期优先）」虚拟出口；关闭后 auto 出口不可选，已绑定的密钥会回落到默认出口。</span>
          </span>
          <input
            v-model="autoPoolForm.enabled"
            class="mp-switch"
            type="checkbox"
            aria-label="启用全局自动池"
          >
        </label>

        <div class="sx-field-block">
          <span class="mp-field-label">排除通道</span>
          <div class="flex flex-wrap gap-x-4 gap-y-1.5">
            <label
              v-for="realm in AUTO_POOL_REALMS"
              :key="realm"
              class="inline-flex cursor-pointer items-center gap-1.5 text-[12px] text-[var(--text-secondary)]"
            >
              <input
                type="checkbox"
                :checked="autoPoolForm.excludeRealms.includes(realm)"
                :aria-label="`从自动池排除 ${AUTO_POOL_REALM_LABELS[realm]}`"
                @change="toggleExcludeRealm(realm, ($event.target as HTMLInputElement).checked)"
              >
              {{ AUTO_POOL_REALM_LABELS[realm] }}
            </label>
          </div>
          <span class="mp-caption">勾选的通道不参与自动调度，例如把付费主力号留在自动池之外；其余通道按积分到期时间临期优先。</span>
        </div>

        <div class="sx-grid-2">
          <label class="mp-field">
            <span class="mp-field-label">会话粘性时长（秒）</span>
            <input
              v-model="autoPoolForm.stickyTtlSeconds"
              class="mp-input"
              inputmode="numeric"
              aria-label="会话粘性时长（秒）"
            >
            <span class="mp-caption">{{ AUTO_POOL_STICKY_TTL_MIN }}–{{ AUTO_POOL_STICKY_TTL_MAX }} 秒，默认 {{ AUTO_POOL_DEFAULTS.stickyTtlSeconds }}（15 分钟）。同一会话在此时长内固定走同一账号。</span>
            <span v-if="autoPoolFieldErrors.sticky_ttl_seconds" class="mp-field-error">{{ autoPoolFieldErrors.sticky_ttl_seconds }}</span>
          </label>
          <label class="mp-field">
            <span class="mp-field-label">最大跨通道切换次数</span>
            <input
              v-model="autoPoolForm.maxFailovers"
              class="mp-input"
              inputmode="numeric"
              aria-label="最大跨通道切换次数"
            >
            <span class="mp-caption">{{ AUTO_POOL_MAX_FAILOVERS_MIN }}–{{ AUTO_POOL_MAX_FAILOVERS_MAX }} 次，默认 {{ AUTO_POOL_DEFAULTS.maxFailovers }}。单次请求在失败后可跨通道尝试的最大次数。</span>
            <span v-if="autoPoolFieldErrors.max_failovers" class="mp-field-error">{{ autoPoolFieldErrors.max_failovers }}</span>
          </label>
        </div>
      </div>
    </section>

    <section class="mp-panel">
      <header class="mp-panel-head">
        <h2 class="mp-panel-title">
          <Activity aria-hidden="true" />
          额度巡检与打卡模型
        </h2>
        <div class="mp-panel-actions">
          <span class="sx-tabbar-hint">每 {{ settings.quotaScanIntervalHours }} 小时 · 已勾选 {{ quotaModels.length }} 个巡检模型</span>
          <button class="mp-btn is-compact is-ghost" type="button" :disabled="scanMutation.isPending.value" @click="scanMutation.mutate()">
            {{ scanMutation.isPending.value ? '巡检中…' : '立即巡检' }}
          </button>
        </div>
      </header>
      <div class="mp-panel-body">
        <div class="sx-grid-2">
          <label class="mp-field">
            <span class="mp-field-label">额度巡检模型</span>
            <textarea v-model="form.quotaScanModelsText" class="sx-textarea" rows="4" spellcheck="false" placeholder="每行一个模型 id，也可用逗号分隔" />
            <span class="mp-caption">最多 200 个；留空则不巡检任何模型。</span>
            <span v-if="errors.quota_scan_models" class="mp-field-error">{{ errors.quota_scan_models }}</span>
          </label>
          <label class="mp-field">
            <span class="mp-field-label">每日活跃打卡候选模型（按优先级）</span>
            <textarea v-model="form.dailyChatModelsText" class="sx-textarea" rows="4" spellcheck="false" placeholder="每行一个模型 id，留空自动选择" />
            <span class="mp-caption" :class="{ 'is-danger': dailyChatModels.length > automation.dailyChatModelsMax }">
              {{ dailyChatModels.length }} / {{ automation.dailyChatModelsMax }} 个；仅字母数字与 ._:-。
            </span>
            <span v-if="errors.daily_chat_models" class="mp-field-error">{{ errors.daily_chat_models }}</span>
          </label>
        </div>
        <div v-if="scans.length === 0" class="sx-empty">
          <span class="sx-empty-title">暂无巡检记录</span>
          <span class="sx-empty-desc">填写巡检模型并保存后，调度器会按间隔记录每次探测结果。</span>
        </div>
        <div v-else>
          <DataTable class="sx-table-root">
            <template #head>
              <th>账号</th>
              <th>模型</th>
              <th>状态</th>
              <th>上次结果</th>
              <th>下次</th>
            </template>
            <tr v-for="row in scans" :key="`${row.uid}-${row.model}`">
              <td class="is-mono">
                {{ row.uid8 }}
              </td>
              <td class="is-mono">
                {{ row.model }}
              </td>
              <td>
                <span class="mp-badge" :class="row.watched ? 'is-ok' : ''">{{ row.watched ? '巡检中' : '观察' }}</span>
                <span v-if="row.pending" class="mp-badge is-warn">窗口待定</span>
              </td>
              <td>{{ row.lastResult || '—' }}</td>
              <td>{{ formatDue(row.dueIn) }}</td>
            </tr>
          </DataTable>
        </div>
      </div>
    </section>

    <section class="mp-panel">
      <header class="mp-panel-head">
        <h2 class="mp-panel-title">
          <Plug aria-hidden="true" />
          协议兼容与工具
        </h2>
      </header>
      <div class="mp-panel-body">
        <label class="mp-switch-row">
          <span class="mp-switch-text">
            <span class="mp-switch-title">Anthropic Messages 兼容</span>
            <span class="mp-switch-desc">开放 /v1/messages，把 Anthropic 请求桥接到 Chat。</span>
          </span>
          <button
            type="button"
            class="mp-switch"
            role="switch"
            :aria-checked="form.enableAnthropicMessages === true"
            @click="form.enableAnthropicMessages = !form.enableAnthropicMessages"
          />
        </label>
        <label class="mp-switch-row">
          <span class="mp-switch-text">
            <span class="mp-switch-title">本地 Web 工具</span>
            <span class="mp-switch-desc">允许上游调用本地 web_search / web_fetch。</span>
          </span>
          <button
            type="button"
            class="mp-switch"
            role="switch"
            :aria-checked="form.localWebTools === true"
            @click="form.localWebTools = !form.localWebTools"
          />
        </label>
        <div class="mp-field">
          <span class="mp-field-label">上游用户数据标识</span>
          <div class="mp-tabs" role="group" aria-label="用户数据模式">
            <button
              v-for="mode in PRIVATE_MODES"
              :key="mode.value"
              type="button"
              class="mp-tab"
              :class="{ 'is-active': form.privateData === mode.value }"
              @click="form.privateData = mode.value"
            >
              {{ mode.label }}
            </button>
          </div>
          <span class="mp-caption">当前：{{ privateDataLabel }}。控制出站请求头是否携带私域标识。</span>
        </div>
      </div>
    </section>

    <div v-if="!props.hideSaveBar" class="mp-save-bar">
      <span class="sx-tabbar-hint">{{ dirty ? '有未保存的修改' : '已与服务器同步' }}</span>
      <div class="mp-panel-actions">
        <button class="mp-btn is-compact" type="button" :disabled="!dirty" @click="reset">
          重置
        </button>
        <button class="mp-btn is-compact is-primary" type="button" :disabled="!dirty || saveMutation.isPending.value" @click="submit">
          {{ saveMutation.isPending.value ? '保存中…' : '保存网关与协议设置' }}
        </button>
      </div>
    </div>
  </div>
</template>

<style scoped>
.sx-tabbar-hint {
  font-size: 12px;
  color: var(--text-faint);
  white-space: nowrap;
}

.sx-note {
  font-size: 11px;
  line-height: 1.55;
  color: var(--text-muted);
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

.mp-input.is-mono {
  font-family: var(--font-mono);
  font-variant-numeric: tabular-nums;
}

.sx-grid-2 {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(220px, 1fr));
  gap: 10px 12px;
}

.sx-field-block {
  display: grid;
  gap: 6px;
}

.mp-panel-body.sx-auto-pool-body {
  display: grid;
  gap: 12px;
  align-content: start;
}

.mp-caption.is-danger {
  color: var(--red);
}

.sx-kv-inline {
  margin-right: 8px;
  font-family: var(--font-mono);
  font-size: 11px;
  color: var(--text-secondary);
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

.sx-textarea {
  width: 100%;
  min-height: 84px;
  padding: 7px 9px;
  border: 1px solid var(--border-default);
  border-radius: 6px;
  background: var(--bg-surface);
  font-family: var(--font-mono);
  font-size: 12px;
  line-height: 1.55;
  color: var(--text-primary);
  resize: vertical;
  outline: none;
}

.sx-table-root {
  max-height: 320px;
  border: 1px solid var(--border-default);
  border-radius: 6px;
}
</style>
