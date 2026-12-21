<script setup lang="ts">
import type { ChannelsFormState } from '@/features/settings/payload'
import type { ChannelId, ChannelTestResult } from '@/features/settings/types'
import { useMutation, useQuery, useQueryClient } from '@tanstack/vue-query'
import { Globe } from 'lucide-vue-next'
import { computed, reactive, ref, watch } from 'vue'
import { toast } from 'vue-sonner'
import { fetchSettingsDetail, saveSettingsPatch, testChannel } from '@/api/modules/settings'
import { queryKeys } from '@/api/queryKeys'
import { normalizeChannelsSettings } from '@/features/settings/normalize'
import {
  buildChannelsPatch,
  channelsFormFrom,
  channelsSignature,
  validateChannelsSettings,
} from '@/features/settings/payload'

const props = withDefaults(defineProps<{ hideSaveBar?: boolean }>(), {
  hideSaveBar: false,
})
const emit = defineEmits<{ 'update:dirty': [dirty: boolean] }>()
const queryClient = useQueryClient()

const CHANNELS = [
  { id: 'codearts', label: 'CodeArts', hint: '华为 CodeArts 出口' },
  { id: 'quwork', label: 'QuWork', hint: 'QuWork 出口' },
  { id: 'doubaowork', label: '豆包工作', hint: '豆包工作（doubao.com）网页对话出口，Cookie 账号池' },
  { id: 'trae', label: 'Trae 国内版', hint: 'Trae CN 出口' },
] as const satisfies readonly { id: ChannelId, label: string, hint: string }[]

const query = useQuery({
  queryKey: queryKeys.settings.detail,
  queryFn: fetchSettingsDetail,
})

const form = reactive<ChannelsFormState>(channelsFormFrom(normalizeChannelsSettings({})))
const baseline = ref<ChannelsFormState | null>(null)

function cloneForm(source: ChannelsFormState): ChannelsFormState {
  return JSON.parse(JSON.stringify(source)) as ChannelsFormState
}

const settings = computed(() => normalizeChannelsSettings(query.data.value))
const dirty = computed(() => baseline.value !== null && channelsSignature(form) !== channelsSignature(baseline.value))
const errors = computed(() => validateChannelsSettings(form))

watch(dirty, value => emit('update:dirty', value), { immediate: true })

watch(() => query.data.value, (raw) => {
  if (!raw || dirty.value) {
    return
  }
  const next = channelsFormFrom(normalizeChannelsSettings(raw))
  baseline.value = cloneForm(next)
  Object.assign(form, cloneForm(next))
}, { immediate: true })

function channelError(id: ChannelId, field: string): string {
  return errors.value[`${id}.${field}`] ?? ''
}

function hasChannelErrors(id: ChannelId): boolean {
  const prefix = `${id}.`
  return Object.keys(errors.value).some(key => key.startsWith(prefix))
}

function savedChannel(id: ChannelId) {
  return settings.value[id]
}

function savedSummary(id: ChannelId): string {
  if (id === 'trae') {
    const stats = settings.value.trae.stats
    return `就绪 ${stats.ready} / 启用 ${stats.enabled} / 共 ${stats.total}`
  }
  if (id === 'quwork') {
    return `账号 ${settings.value.quwork.accounts} · 健康 ${settings.value.quwork.healthy}`
  }
  if (id === 'doubaowork') {
    return `账号 ${settings.value.doubaowork.accounts} · 健康 ${settings.value.doubaowork.healthy}`
  }
  return `账号 ${settings.value.codearts.accounts} · 健康 ${settings.value.codearts.healthy}`
}

function savedEndpoint(id: ChannelId): string {
  if (id === 'trae') {
    return settings.value.trae.coreUrl
  }
  if (id === 'quwork') {
    return settings.value.quwork.baseUrl
  }
  return id === 'doubaowork'
    ? settings.value.doubaowork.baseUrl
    : ''
}

// ------------------------------------------------------------------ 连通性测试
const testing = reactive<Record<ChannelId, boolean>>({
  codearts: false,
  quwork: false,
  doubaowork: false,
  trae: false,
})
const results = reactive<Record<ChannelId, ChannelTestResult | null>>({
  codearts: null,
  quwork: null,
  doubaowork: null,
  trae: null,
})

async function runTest(id: ChannelId): Promise<void> {
  if (!savedChannel(id).enabled || testing[id]) {
    return
  }
  testing[id] = true
  try {
    const result = await testChannel(id)
    results[id] = result
    if (result.ok) {
      toast.success(`${CHANNELS.find(item => item.id === id)?.label ?? id} 连通性正常`)
    }
    else {
      toast.warning(`${CHANNELS.find(item => item.id === id)?.label ?? id} 测试未通过`)
    }
  }
  catch (error) {
    results[id] = {
      ok: false,
      status: 0,
      health: '',
      models: 0,
      stats: null,
      ready: 0,
      total: 0,
      enabledCount: 0,
      message: error instanceof Error
        ? error.message
        : '测试失败',
      coreUrl: '',
    }
    toast.error(error instanceof Error
      ? error.message
      : '测试失败')
  }
  finally {
    testing[id] = false
  }
}

function resultText(id: ChannelId): string {
  const result = results[id]
  if (!result) {
    return ''
  }
  if (!result.ok) {
    const parts = [result.message || '测试未通过']
    if (result.health !== '' && !parts.includes(result.health)) {
      parts.push(result.health)
    }
    if (result.ready === 0 && result.total > 0) {
      parts.push(`就绪 0 / 共 ${result.total}`)
    }
    return parts.join(' · ')
  }
  const parts: string[] = []
  if (result.health !== '') {
    parts.push(`健康：${result.health}`)
  }
  if (result.models > 0) {
    parts.push(`可用模型 ${result.models} 个`)
  }
  if (result.ready > 0 || result.total > 0) {
    parts.push(`就绪 ${result.ready} / 共 ${result.total}`)
  }
  return parts.length > 0
    ? parts.join(' · ')
    : '连接正常'
}

// ------------------------------------------------------------------ 保存
const saveMutation = useMutation({
  mutationFn: (patch: Record<string, unknown>) => saveSettingsPatch(patch),
  onSuccess: async (reply) => {
    baseline.value = cloneForm(form)
    const warning = (reply as { warning?: unknown } | null)?.warning
    if (typeof warning === 'string' && warning.trim() !== '') {
      toast.warning(warning)
    }
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: queryKeys.settings.detail }),
      queryClient.invalidateQueries({ queryKey: queryKeys.settings.overview }),
      queryClient.invalidateQueries({ queryKey: queryKeys.realm }),
      queryClient.invalidateQueries({ queryKey: queryKeys.health }),
      queryClient.invalidateQueries({ queryKey: queryKeys.overview.all }),
    ])
    toast.success('扩展渠道已保存')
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
  const patch = buildChannelsPatch(form, baseline.value ?? form)
  if (Object.keys(patch).length === 0) {
    baseline.value = cloneForm(form)
    return
  }
  saveMutation.mutate(patch)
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
    <section v-for="channel in CHANNELS" :key="channel.id" class="mp-panel">
      <header class="mp-panel-head">
        <div class="sx-channel-title">
          <h2 class="mp-panel-title">
            <Globe aria-hidden="true" />
            {{ channel.label }}
          </h2>
          <span class="mp-badge" :class="savedChannel(channel.id).enabled ? 'is-ok' : ''">
            {{ savedChannel(channel.id).enabled ? '已启用' : '未启用' }}
          </span>
          <span class="mp-badge" :class="savedChannel(channel.id).configured ? 'is-ok' : 'is-warn'">
            {{ savedChannel(channel.id).configured ? '已配置' : '未配置' }}
          </span>
          <span class="sx-tabbar-hint">{{ savedSummary(channel.id) }}</span>
        </div>
        <div class="mp-panel-actions">
          <span v-if="savedChannel(channel.id).enabled && testing[channel.id]" class="mp-caption">测试中…</span>
          <button
            type="button"
            class="mp-btn is-compact"
            :disabled="!savedChannel(channel.id).enabled || testing[channel.id]"
            :title="savedChannel(channel.id).enabled ? '基于已保存配置测试' : '请先启用并保存后再测试'"
            @click="runTest(channel.id)"
          >
            测试连接
          </button>
        </div>
      </header>

      <div class="mp-panel-body">
        <p v-if="savedEndpoint(channel.id) !== ''" class="mp-caption">
          服务端地址：<code class="sx-kv">{{ savedEndpoint(channel.id) }}</code>
        </p>
        <label class="mp-switch-row">
          <span class="mp-switch-text">
            <span class="mp-switch-title">启用 {{ channel.label }} 渠道</span>
            <span class="mp-switch-desc">{{ channel.hint }}；账号凭据在「账号池」页面维护。</span>
          </span>
          <button
            type="button"
            class="mp-switch"
            role="switch"
            :aria-checked="form[channel.id].enabled === true"
            @click="form[channel.id].enabled = !form[channel.id].enabled"
          />
        </label>

        <template v-if="channel.id === 'codearts'">
          <label class="mp-switch-row">
            <span class="mp-switch-text">
              <span class="mp-switch-title">自动领取限时福利模型</span>
              <span class="mp-switch-desc">检测到限时福利时自动领取，失败不影响主流程。</span>
            </span>
            <button
              type="button"
              class="mp-switch"
              role="switch"
              :aria-checked="form.codearts.benefitAutoClaim === true"
              @click="form.codearts.benefitAutoClaim = !form.codearts.benefitAutoClaim"
            />
          </label>
          <label class="mp-switch-row">
            <span class="mp-switch-text">
              <span class="mp-switch-title">惰性触发每日签到领积分</span>
              <span class="mp-switch-desc">有请求经过该渠道时顺带检查签到，不额外定时。</span>
            </span>
            <button
              type="button"
              class="mp-switch"
              role="switch"
              :aria-checked="form.codearts.creditsAutoClaim === true"
              @click="form.codearts.creditsAutoClaim = !form.codearts.creditsAutoClaim"
            />
          </label>
        </template>

        <label v-if="channel.id !== 'codearts'" class="mp-switch-row">
          <span class="mp-switch-text">
            <span class="mp-switch-title">每日自动签到</span>
            <span class="mp-switch-desc">
              {{ channel.id === 'quwork'
                ? '有请求经过该渠道时惰性检查每日签到；关闭后只保留手动签到。'
                : '由后台任务调度器每日自动触发；关闭后只保留手动签到。' }}
            </span>
          </span>
          <button
            type="button"
            class="mp-switch"
            role="switch"
            :aria-checked="form[channel.id].autoCheckin === true"
            @click="form[channel.id].autoCheckin = !form[channel.id].autoCheckin"
          />
        </label>

        <label v-if="channel.id === 'doubaowork'" class="mp-field" style="max-width: 280px">
          <span class="mp-field-label">默认模型</span>
          <input v-model="form.doubaowork.defaultModel" class="mp-input is-mono" spellcheck="false" placeholder="doubao-2.1-pro">
        </label>

        <details class="sx-advanced" :open="hasChannelErrors(channel.id) || undefined">
          <summary class="sx-advanced-summary">
            高级参数（超时 / 并发 / 缓存）
          </summary>
          <div class="sx-advanced-body">
            <div class="sx-grid-3">
              <label class="mp-field">
                <span class="mp-field-label">请求超时（秒）</span>
                <input v-model="form[channel.id].timeoutSeconds" class="mp-input" :class="{ 'is-invalid': Boolean(channelError(channel.id, 'timeout_seconds')) }" inputmode="decimal">
                <span v-if="channelError(channel.id, 'timeout_seconds')" class="mp-field-error">{{ channelError(channel.id, 'timeout_seconds') }}</span>
              </label>
              <label class="mp-field">
                <span class="mp-field-label">流式超时（秒）</span>
                <input v-model="form[channel.id].streamTimeoutSeconds" class="mp-input" :class="{ 'is-invalid': Boolean(channelError(channel.id, 'stream_timeout_seconds')) }" inputmode="decimal">
                <span v-if="channelError(channel.id, 'stream_timeout_seconds')" class="mp-field-error">{{ channelError(channel.id, 'stream_timeout_seconds') }}</span>
              </label>
              <label v-if="channel.id !== 'doubaowork'" class="mp-field">
                <span class="mp-field-label">模型列表缓存（秒）</span>
                <input v-model="form[channel.id].modelsTtlSeconds" class="mp-input" :class="{ 'is-invalid': Boolean(channelError(channel.id, 'models_ttl_seconds')) }" inputmode="decimal">
                <span v-if="channelError(channel.id, 'models_ttl_seconds')" class="mp-field-error">{{ channelError(channel.id, 'models_ttl_seconds') }}</span>
              </label>
            </div>
            <div class="sx-grid-3">
              <label class="mp-field">
                <span class="mp-field-label">最大并发数</span>
                <input v-model="form[channel.id].maxConcurrent" class="mp-input" :class="{ 'is-invalid': Boolean(channelError(channel.id, 'max_concurrent')) }" inputmode="numeric">
                <span v-if="channelError(channel.id, 'max_concurrent')" class="mp-field-error">{{ channelError(channel.id, 'max_concurrent') }}</span>
              </label>
              <label v-if="channel.id !== 'codearts' && channel.id !== 'doubaowork'" class="mp-field">
                <span class="mp-field-label">余额缓存 TTL（秒）</span>
                <input v-model="form[channel.id].balanceTtlSeconds" class="mp-input" :class="{ 'is-invalid': Boolean(channelError(channel.id, 'balance_ttl_seconds')) }" inputmode="decimal">
                <span v-if="channelError(channel.id, 'balance_ttl_seconds')" class="mp-field-error">{{ channelError(channel.id, 'balance_ttl_seconds') }}</span>
              </label>
            </div>
          </div>
        </details>

        <div
          v-if="results[channel.id]"
          class="sx-test-result"
          :class="results[channel.id]?.ok ? 'is-ok' : 'is-danger'"
          role="status"
        >
          <span class="mp-badge" :class="results[channel.id]?.ok ? 'is-ok' : 'is-danger'">
            {{ results[channel.id]?.ok ? '连接正常' : '测试未通过' }}
          </span>
          <span>{{ resultText(channel.id) }}</span>
          <span v-if="results[channel.id]?.coreUrl" class="sx-kv">{{ results[channel.id]?.coreUrl }}</span>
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
          {{ saveMutation.isPending.value ? '保存中…' : '保存' }}
        </button>
      </div>
    </div>
  </div>
</template>

<style scoped>
/* ---------------------------------------------------------------- 顶部 Tab 栏 */
.sx-tabbar {
  display: flex;
  flex-shrink: 0;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px 12px;
  padding: 6px 10px;
  border: 1px solid var(--border-default);
  border-radius: 8px;
  background: var(--bg-surface);
  box-shadow: var(--shadow-xs);
}

.sx-tabbar-hint {
  font-size: 12px;
  color: var(--text-faint);
  white-space: nowrap;
}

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

.mp-caption.is-danger {
  color: var(--red);
}

.sx-kv {
  font-family: var(--font-mono);
  font-size: 11px;
  color: var(--text-faint);
}

.sx-channel-title {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
  min-width: 0;
}

.sx-grid-3 {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(180px, 1fr));
  gap: 10px;
}

.sx-test-result {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
  font-size: 11px;
  color: var(--text-muted);
  word-break: break-word;
}

.sx-test-result.is-ok {
  color: var(--accent-ink);
}

.sx-test-result.is-danger {
  color: var(--red);
}

.sx-advanced {
  border: 1px solid var(--border-subtle);
  border-radius: 6px;
  background: var(--bg-subtle);
}

.sx-advanced-summary {
  padding: 7px 10px;
  font-size: 12px;
  color: var(--text-muted);
  cursor: pointer;
  user-select: none;
}

.sx-advanced-summary:hover {
  color: var(--text-primary);
}

.sx-advanced-body {
  display: flex;
  flex-direction: column;
  gap: 10px;
  padding: 8px 10px 10px;
  border-top: 1px solid var(--border-subtle);
}
</style>
