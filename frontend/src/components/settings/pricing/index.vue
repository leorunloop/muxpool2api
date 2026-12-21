<script setup lang="ts">
import { useMutation, useQuery, useQueryClient } from '@tanstack/vue-query'
import { toTypedSchema } from '@vee-validate/zod'
import { ChevronDown, Link2, RefreshCw, ScrollText, Search, Table2, Trash2, Zap } from 'lucide-vue-next'
import { useForm } from 'vee-validate'
import { computed, ref, watch } from 'vue'
import { toast } from 'vue-sonner'
import { fetchPricing, fetchSettingsOverview, refreshPricing, savePricingMapping, savePricingSettings } from '@/api/modules/settings'
import { queryKeys } from '@/api/queryKeys'
import DataTable from '@/components/common/data-table/index.vue'
import { pricingSchema, pricingSignature } from '@/features/settings/schema'

const emit = defineEmits<{
  'update:dirty': [value: boolean]
}>()

const queryClient = useQueryClient()
const overviewQuery = useQuery({
  queryKey: queryKeys.settings.overview,
  queryFn: fetchSettingsOverview,
})
const pricingQuery = useQuery({
  queryKey: queryKeys.settings.pricing,
  queryFn: fetchPricing,
})

const { errors, defineField, handleSubmit, resetForm, values } = useForm({
  validationSchema: toTypedSchema(pricingSchema),
  initialValues: { masterEnabled: false, refreshMinutes: 0, variantInherit: false },
})
const [masterEnabled] = defineField('masterEnabled')
const [refreshMinutes, refreshAttrs] = defineField('refreshMinutes')
const [variantInherit] = defineField('variantInherit')

function baselineValues() {
  const overview = overviewQuery.data.value
  return {
    masterEnabled: overview?.pricingEnabled ?? false,
    refreshMinutes: overview?.pricingRefreshMinutes ?? 0,
    variantInherit: overview?.pricingVariantInherit ?? false,
  }
}

const baseline = computed(() => {
  const overview = overviewQuery.data.value
  return overview === undefined
    ? ''
    : pricingSignature(baselineValues())
})

const dirty = computed(() => baseline.value !== '' && pricingSignature(values) !== baseline.value)
watch(dirty, value => emit('update:dirty', value), { immediate: true })

watch(() => overviewQuery.data.value, (overview) => {
  if (overview === undefined) {
    return
  }
  resetForm({
    values: baselineValues(),
  })
}, { immediate: true })

/** 显式回填当前基线，避免无参 resetForm() 依赖 vee-validate 的内部快照。 */
function resetToBaseline(): void {
  resetForm({
    values: baselineValues(),
  })
}

const saveMutation = useMutation({
  mutationFn: (input: { masterEnabled: boolean, refreshMinutes: number, variantInherit: boolean }) =>
    savePricingSettings({
      pricingEnabled: input.masterEnabled,
      pricingRefreshMinutes: input.refreshMinutes,
      pricingVariantInherit: input.variantInherit,
    }),
  onSuccess: async () => {
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: queryKeys.settings.overview }),
      queryClient.invalidateQueries({ queryKey: queryKeys.settings.pricing }),
    ])
    toast.success('定价配置已保存')
  },
  onError: error => toast.error(error instanceof Error
    ? error.message
    : '保存失败'),
})

const submit = handleSubmit((input) => {
  saveMutation.mutate(input)
})

const pricing = computed(() => pricingQuery.data.value ?? null)

// ------------------------------------------------------------------ 策略筛选
const keyword = ref('')
const policies = computed(() => {
  const rows = pricing.value?.current ?? []
  const needle = keyword.value.trim().toLowerCase()
  if (needle === '') {
    return rows
  }
  return rows.filter(row =>
    row.model.toLowerCase().includes(needle)
    || row.label.toLowerCase().includes(needle)
    || row.id.toLowerCase().includes(needle),
  )
})

function sourceLabel(via: string, inheritedFrom: string): string {
  return via === 'inherited' && inheritedFrom !== ''
    ? `继承自 ${inheritedFrom}`
    : via
}

// ------------------------------------------------------------------ 手动取价与映射覆盖
const mappingModel = ref('')
const mappingOrId = ref('')

const refreshPricingMutation = useMutation({
  mutationFn: () => refreshPricing(),
  onSuccess: async (reply) => {
    if (reply.ok) {
      toast.success(reply.msg)
    }
    else {
      toast.warning(reply.msg)
    }
    await queryClient.invalidateQueries({ queryKey: queryKeys.settings.pricing })
  },
  onError: error => toast.error(error instanceof Error
    ? error.message
    : '触发取价失败'),
})

const mappingMutation = useMutation({
  mutationFn: (input: { model: string, orId: string }) => savePricingMapping(input.model, input.orId),
  onSuccess: async (reply, input) => {
    if (reply.ok) {
      toast.success(reply.msg)
      if (input.model === mappingModel.value.trim()) {
        mappingModel.value = ''
        mappingOrId.value = ''
      }
    }
    else {
      toast.warning(reply.msg)
    }
    await queryClient.invalidateQueries({ queryKey: queryKeys.settings.pricing })
  },
  onError: error => toast.error(error instanceof Error
    ? error.message
    : '保存映射失败'),
})

function submitMapping(): void {
  const model = mappingModel.value.trim()
  if (model === '') {
    toast.error('请填写模型名称')
    return
  }
  mappingMutation.mutate({
    model,
    orId: mappingOrId.value.trim(),
  })
}

function applyGapCandidate(model: string, orId: string): void {
  mappingModel.value = model
  mappingOrId.value = orId
  mappingMutation.mutate({ model, orId })
}

function clearMapping(): void {
  const model = mappingModel.value.trim()
  if (model === '') {
    toast.error('请先填写要清除映射的模型名称')
    return
  }
  mappingMutation.mutate({ model, orId: '' })
}
</script>

<template>
  <div class="mp-stack">
    <section class="mp-panel">
      <header class="mp-panel-head">
        <h2 class="mp-panel-title">
          <ScrollText aria-hidden="true" />
          取价开关
        </h2>
        <span v-if="pricing" class="mp-badge" :class="pricing.enabled ? 'is-ok' : ''">
          <span class="sx-dot" :class="pricing.enabled ? 'is-ok' : ''" />
          {{ pricing.enabled ? '运行中' : '未启用' }}
        </span>
      </header>
      <div class="mp-panel-body">
        <div class="mp-switch-row">
          <span class="mp-switch-text">
            <span class="mp-switch-title">启用定价总开关</span>
            <span class="mp-switch-desc">关闭后无论刷新间隔如何都不再取价。</span>
          </span>
          <button
            type="button"
            class="mp-switch"
            role="switch"
            :aria-checked="masterEnabled === true"
            :disabled="saveMutation.isPending.value"
            @click="masterEnabled = !masterEnabled"
          />
        </div>

        <div class="mp-field" style="max-width: 260px">
          <span class="mp-field-label">刷新间隔（分钟）</span>
          <input
            v-model="refreshMinutes"
            v-bind="refreshAttrs"
            type="number"
            min="0"
            max="10080"
            class="mp-input is-mono"
          >
          <span class="mp-caption">0 表示不自动刷新</span>
          <span v-if="errors.refreshMinutes" class="mp-field-error">{{ errors.refreshMinutes }}</span>
        </div>

        <div class="mp-switch-row">
          <span class="mp-switch-text">
            <span class="mp-switch-title">变体模型继承主模型定价</span>
            <span class="mp-switch-desc">开启后 `gpt-4o-2024-08-06` 这类变体会复用主模型策略。</span>
          </span>
          <button
            type="button"
            class="mp-switch"
            role="switch"
            :aria-checked="variantInherit === true"
            :disabled="saveMutation.isPending.value"
            @click="variantInherit = !variantInherit"
          />
        </div>
      </div>
      <footer class="mp-panel-foot">
        <span>{{ dirty ? '有未保存的定价修改' : '未做改动' }}</span>
        <div class="mp-panel-actions">
          <button type="button" class="mp-btn is-compact" :disabled="!dirty" @click="resetToBaseline">
            重置
          </button>
          <button
            type="button"
            class="mp-btn is-compact is-primary"
            :disabled="!dirty || saveMutation.isPending.value"
            @click="submit"
          >
            {{ saveMutation.isPending.value ? '保存中' : '保存定价配置' }}
          </button>
        </div>
      </footer>
    </section>

    <section class="mp-panel">
      <header class="mp-panel-head">
        <h2 class="mp-panel-title">
          <Table2 aria-hidden="true" />
          当前生效策略
        </h2>
        <div class="mp-panel-actions">
          <div v-if="(pricing?.current.length ?? 0) > 0" class="sx-search">
            <Search aria-hidden="true" />
            <input
              v-model="keyword"
              type="search"
              class="mp-input is-search"
              placeholder="按模型或策略筛选"
              aria-label="筛选策略"
            >
          </div>
          <button
            type="button"
            class="mp-btn is-compact is-primary"
            :disabled="refreshPricingMutation.isPending.value"
            @click="refreshPricingMutation.mutate()"
          >
            <Zap aria-hidden="true" />
            {{ refreshPricingMutation.isPending.value ? '取价中' : '立即取价' }}
          </button>
          <button
            type="button"
            class="mp-btn is-compact"
            :disabled="pricingQuery.isFetching.value"
            @click="pricingQuery.refetch()"
          >
            <RefreshCw aria-hidden="true" />
            刷新
          </button>
        </div>
      </header>

      <div class="mp-panel-body">
        <div v-if="pricingQuery.isPending.value" class="mp-skeleton" style="height: 120px" />
        <p v-else-if="pricingQuery.isError.value" class="mp-field-error">
          读取失败：{{ pricingQuery.error.value instanceof Error ? pricingQuery.error.value.message : '未知错误' }}
        </p>
        <template v-else-if="pricing">
          <div class="sx-stat-grid is-4">
            <div class="sx-stat">
              <span class="sx-stat-label">策略数</span>
              <span class="sx-stat-value">{{ pricing.policyCount }}</span>
            </div>
            <div class="sx-stat">
              <span class="sx-stat-label">模型数</span>
              <span class="sx-stat-value">{{ pricing.modelCount }}</span>
            </div>
            <div class="sx-stat">
              <span class="sx-stat-label">缺价</span>
              <span class="sx-stat-value">{{ pricing.gaps.total }}</span>
            </div>
            <div class="sx-stat">
              <span class="sx-stat-label">OR 缺失</span>
              <span class="sx-stat-value">{{ pricing.gaps.orMissing }}</span>
            </div>
          </div>

          <p v-if="pricing.lastRunLabel || pricing.nextRunLabel" class="sx-meta">
            上次取价 {{ pricing.lastRunLabel || '—' }} · 下次取价 {{ pricing.nextRunLabel || '—' }}
          </p>

          <p v-if="pricing.lastError" class="sx-alert is-danger">
            <span>最近一次取价失败：{{ pricing.lastError }}</span>
          </p>
          <p v-if="pricing.message" class="sx-note">
            {{ pricing.message }}
          </p>

          <div v-if="pricing.current.length === 0" class="sx-empty">
            <p class="sx-empty-title">
              还没有生效策略
            </p>
            <p class="sx-empty-desc">
              取价任务跑过一次后，这里会列出模型与命中的策略。
            </p>
          </div>
          <div v-else-if="policies.length === 0" class="sx-empty">
            <p class="sx-empty-title">
              没有匹配的策略
            </p>
            <p class="sx-empty-desc">
              换个关键词试试，或清空筛选。
            </p>
          </div>
          <div v-else>
            <DataTable class="sx-table-root">
              <template #head>
                <th>模型</th>
                <th>策略</th>
                <th>来源</th>
              </template>
              <tr v-for="row in policies" :key="row.model">
                <td class="is-mono">
                  {{ row.model }}
                </td>
                <td>{{ row.label || row.id }}</td>
                <td class="is-muted">
                  {{ sourceLabel(row.via, row.inheritedFrom) }}
                </td>
              </tr>
            </DataTable>
          </div>
        </template>
      </div>

      <footer class="mp-panel-foot">
        <span>未在策略表里的模型在用量页显示「未定价」，不会按 0 元计费。</span>
      </footer>
    </section>

    <details class="mp-panel sx-disclosure" :open="(pricing?.gapItems.length ?? 0) > 0 || undefined">
      <summary class="mp-panel-head sx-disclosure-head">
        <h2 class="mp-panel-title">
          <Link2 aria-hidden="true" />
          手动映射覆盖
        </h2>
        <span class="sx-disclosure-meta">
          <span v-if="pricing && pricing.gapItems.length > 0" class="mp-badge is-warn">
            待映射 {{ pricing.gapItems.length }}
          </span>
          <span v-else class="sx-note">
            无缺价模型，按需展开
          </span>
          <ChevronDown class="sx-disclosure-chevron" aria-hidden="true" />
        </span>
      </summary>
      <div class="mp-panel-body">
        <div class="flex flex-wrap items-end gap-2">
          <div class="mp-field" style="min-width: 200px; flex: 1">
            <span class="mp-field-label">模型名称</span>
            <input
              v-model="mappingModel"
              type="text"
              class="mp-input is-mono"
              placeholder="例如 claude-sonnet-4-5"
            >
          </div>
          <div class="mp-field" style="min-width: 240px; flex: 1">
            <span class="mp-field-label">OpenRouter ID（留空则清除覆盖）</span>
            <input
              v-model="mappingOrId"
              type="text"
              class="mp-input is-mono"
              placeholder="例如 anthropic/claude-sonnet-4.5"
            >
          </div>
          <button
            type="button"
            class="mp-btn is-compact is-primary"
            :disabled="mappingMutation.isPending.value || mappingModel.trim() === ''"
            @click="submitMapping"
          >
            {{ mappingMutation.isPending.value ? '保存中' : '保存映射' }}
          </button>
          <button
            type="button"
            class="mp-btn is-compact"
            :disabled="mappingMutation.isPending.value || mappingModel.trim() === ''"
            @click="clearMapping"
          >
            <Trash2 aria-hidden="true" />
            清除
          </button>
        </div>

        <div v-if="pricing && pricing.gapItems.length > 0">
          <DataTable class="sx-table-root">
            <template #head>
              <th>缺价模型</th>
              <th>原因</th>
              <th>推荐 OpenRouter 候选（点击一键应用）</th>
            </template>
            <tr v-for="gap in pricing.gapItems" :key="gap.model">
              <td class="is-mono">
                <button
                  type="button"
                  class="text-left underline decoration-dotted underline-offset-2"
                  @click="mappingModel = gap.model"
                >
                  {{ gap.model }}
                </button>
              </td>
              <td class="is-muted">
                {{ gap.reason === 'variant_unmatched' ? '变体未命中' : 'OR 无条目' }}
              </td>
              <td>
                <div v-if="gap.candidates.length > 0" class="flex flex-wrap gap-1.5">
                  <button
                    v-for="cand in gap.candidates.slice(0, 4)"
                    :key="cand"
                    type="button"
                    class="mp-btn is-compact"
                    :disabled="mappingMutation.isPending.value"
                    @click="applyGapCandidate(gap.model, cand)"
                  >
                    {{ cand }}
                  </button>
                </div>
                <span v-else class="is-muted">无自动候选，可上方手动填入</span>
              </td>
            </tr>
          </DataTable>
        </div>
      </div>
      <footer class="mp-panel-foot">
        <span>手填映射写入运行期 overrides，不会随升级丢失，保存后立即触发一次重新取价。</span>
      </footer>
    </details>
  </div>
</template>

<style scoped>
.sx-note {
  font-size: 11px;
  line-height: 1.55;
  color: var(--text-muted);
}

.sx-note svg {
  display: inline;
  width: 11px;
  height: 11px;
  margin-right: 3px;
  vertical-align: -1px;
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

.mp-input.is-mono {
  font-family: var(--font-mono);
  font-variant-numeric: tabular-nums;
}

.mp-input.is-search {
  padding-left: 26px;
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

/* ---------------------------------------------------------------- 表格 */

.sx-table-root .is-mono {
  font-family: var(--font-mono);
  color: var(--text-primary);
}

.sx-table-root .is-muted {
  color: var(--text-muted);
}

.sx-table-root .is-right {
  text-align: right;
}

/* ---------------------------------------------------------------- 空态 */
.sx-empty {
  padding: 18px 12px;
  border: 1px dashed var(--border-default);
  border-radius: 6px;
  text-align: center;
}

.sx-empty-title {
  font-size: 12px;
  font-weight: 500;
  color: var(--text-secondary);
}

.sx-empty-desc {
  margin-top: 3px;
  font-size: 11px;
  color: var(--text-muted);
}

/* ---------------------------------------------------------------- 其它 */
.sx-meta {
  font-family: var(--font-mono);
  font-size: 11px;
  color: var(--text-muted);
  font-variant-numeric: tabular-nums;
}

.sx-search {
  position: relative;
  width: 200px;
}

.sx-search svg {
  position: absolute;
  top: 50%;
  left: 8px;
  width: 12px;
  height: 12px;
  color: var(--text-faint);
  transform: translateY(-50%);
  pointer-events: none;
}

.mp-input.is-invalid {
  border-color: var(--red);
}

.mp-caption.is-danger {
  color: var(--red);
}

.sx-table-root {
  max-height: 320px;
  border: 1px solid var(--border-default);
  border-radius: 6px;
}

.sx-disclosure-head {
  cursor: pointer;
  list-style: none;
  user-select: none;
}

.sx-disclosure-head::-webkit-details-marker {
  display: none;
}

.sx-disclosure:not([open]) > .sx-disclosure-head {
  border-bottom: none;
}

.sx-disclosure-meta {
  display: inline-flex;
  align-items: center;
  gap: 8px;
}

.sx-disclosure-chevron {
  width: 14px;
  height: 14px;
  color: var(--text-faint);
  transition: transform 0.15s ease;
}

.sx-disclosure[open] .sx-disclosure-chevron {
  transform: rotate(180deg);
}
</style>
