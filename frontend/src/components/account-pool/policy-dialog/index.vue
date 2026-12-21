<script setup lang="ts">
import type { ChannelAdapter } from '@/features/accounts/adapters/base'
import type { NormalizedAccount } from '@/features/accounts/types'
import { useQuery } from '@tanstack/vue-query'
import { X } from 'lucide-vue-next'
import { computed, ref, watch } from 'vue'
import { fetchProxySlots } from '@/api/channels/pool'
import { fetchModels } from '@/api/modules/models'
import { queryKeys } from '@/api/queryKeys'
import Dialog from '@/components/ui/dialog/index.vue'
import Select from '@/components/ui/select/index.vue'
import { accountDisplay, weightOf } from '@/features/accounts/shared/display'

const props = defineProps<{
  open: boolean
  account: NormalizedAccount | null
  adapter: ChannelAdapter | null
  busy?: boolean
}>()

const emit = defineEmits<{
  'update:open': [value: boolean]
  'save': [endpoint: string, body: Record<string, unknown>, label: string]
}>()

const BASE_WEIGHT_OPTIONS = [1, 2, 3, 5] as const
const MODEL_PICKER_SENTINEL = '__pick_disabled_model__'

/** 关闭动效期间保留账号快照，避免内容瞬间闪烁为空。 */
const lastAccount = ref<NormalizedAccount | null>(null)
watch(() => props.account, (next) => {
  if (next !== null)
    lastAccount.value = next
}, { immediate: true })
const displayAccount = computed(() => props.account ?? lastAccount.value)

const editable = computed(() => props.adapter?.editable ?? {})
const proxyField = computed(() => editable.value.proxy ?? null)
const weightField = computed(() => editable.value.weight ?? null)
const disabledModelsField = computed(() => editable.value.disabledModels ?? null)
const productField = computed(() => editable.value.product ?? null)

const isWorkbuddy = computed(() =>
  displayAccount.value?.channel === 'workbuddy-cn' || displayAccount.value?.channel === 'workbuddy-intl',
)

const displayMeta = computed(() => (displayAccount.value !== null
  ? accountDisplay(displayAccount.value)
  : null))

const currentProxy = computed(() => String(displayAccount.value?.extra.proxySlot ?? ''))
const currentWeight = computed(() => (displayAccount.value !== null
  ? weightOf(displayAccount.value)
  : 1))
const weightOptions = computed<number[]>(() => {
  const list: number[] = [...BASE_WEIGHT_OPTIONS]
  if (currentWeight.value > 0 && !list.includes(currentWeight.value))
    list.push(currentWeight.value)
  return list.sort((a, b) => a - b)
})
const currentProduct = computed(() => String(displayAccount.value?.extra.product ?? 'workbuddy'))

const disabledModels = computed<string[]>(() => {
  const list = displayAccount.value?.extra?.disabledModels
  if (!Array.isArray(list))
    return []
  return list
    .map(item => String(item ?? '').trim().toLowerCase())
    .filter(Boolean)
})

const slotsQuery = useQuery({
  queryKey: queryKeys.proxySlots,
  queryFn: fetchProxySlots,
  enabled: computed(() => props.open && Boolean(proxyField.value)),
  staleTime: 60_000,
})

const slotOptions = computed(() => [
  { value: '', label: '直连' },
  ...(slotsQuery.data.value ?? []).map(slot => ({
    value: slot.id,
    label: `${slot.label}（已绑 ${slot.bound}）`,
  })),
])

const productOptions = computed(() => (productField.value?.options ?? []).map(option => ({
  value: option.value,
  label: option.value === 'workbuddy'
    ? 'WorkBuddy'
    : option.label,
})))

const modelsQuery = useQuery({
  queryKey: computed(() => queryKeys.models.byChannel(props.account?.channel ?? 'workbuddy-cn')),
  queryFn: () => fetchModels(props.account?.channel),
  enabled: computed(() => props.open && Boolean(props.account?.channel) && Boolean(disabledModelsField.value)),
  staleTime: 60_000,
})

const selectableModelOptions = computed(() => {
  const payload = modelsQuery.data.value as { data?: Array<{ id?: unknown }> } | null | undefined
  const rawList = Array.isArray(payload?.data)
    ? payload.data
    : []
  const disabledSet = new Set(disabledModels.value)
  const seen = new Set<string>()
  const options: Array<{ value: string, label: string }> = []
  for (const entry of rawList) {
    const id = String(entry?.id ?? '').trim().toLowerCase()
    if (id !== '' && !disabledSet.has(id) && !seen.has(id)) {
      seen.add(id)
      options.push({ value: id, label: id })
    }
  }
  return options
})

function onProxyChange(value: string | number): void {
  const account = props.account
  const field = proxyField.value
  if (account === null || field === null || props.busy === true)
    return
  const next = String(value)
  if (next === currentProxy.value)
    return
  emit('save', field.endpoint, field.buildBody(account, next), '出口线路')
}

function onWeightChange(value: number): void {
  const account = props.account
  const field = weightField.value
  if (account === null || field === null || props.busy === true || value === currentWeight.value)
    return
  emit('save', field.endpoint, field.buildBody(account, value), '调度权重')
}

function onProductChange(value: string | number): void {
  const account = props.account
  const field = productField.value
  if (account === null || field === null || props.busy === true)
    return
  const next = String(value)
  if (next === currentProduct.value)
    return
  emit('save', field.endpoint, { uid: account.uid, product: next }, '出站身份')
}

function saveDisabledModels(next: string[]): void {
  const account = props.account
  const field = disabledModelsField.value
  if (account === null || field === null || props.busy === true)
    return
  emit('save', field.endpoint, field.buildBody(account, next), '禁用模型')
}

function addDisabledModel(value: string | number): void {
  const normalized = String(value).trim().toLowerCase()
  if (props.busy === true || normalized === '' || normalized === MODEL_PICKER_SENTINEL || disabledModels.value.includes(normalized))
    return
  saveDisabledModels([...disabledModels.value, normalized])
}

function removeDisabledModel(model: string): void {
  if (props.busy === true)
    return
  saveDisabledModels(disabledModels.value.filter(item => item !== model))
}

function onOpenChange(next: boolean): void {
  if (!next)
    emit('update:open', false)
}
</script>

<template>
  <Dialog
    :open="open"
    :title="displayAccount ? `调度与策略 · ${displayAccount.label}` : '调度与策略'"
    :description="displayAccount ? `${adapter?.label ?? displayAccount.channel} · ${displayAccount.uid}` : ''"
    width-class="max-w-[480px]"
    flush
    @update:open="onOpenChange"
  >
    <div v-if="displayAccount && displayMeta" class="flex min-h-0 flex-1 flex-col bg-[var(--bg-surface)] text-[13px]" data-testid="policy-dialog">
      <header class="flex shrink-0 items-start justify-between gap-3 border-b border-[var(--border-subtle)] px-6 py-4">
        <div class="min-w-0">
          <h2 class="text-[15px] font-semibold leading-tight tracking-tight text-[var(--text-strong)]">
            调度与策略
          </h2>
          <p class="mt-1 truncate text-[11px] text-[var(--text-muted)]">
            {{ displayMeta.title }} · {{ adapter?.label ?? displayAccount.channel }}
          </p>
        </div>

        <button
          type="button"
          class="mp-btn is-ghost is-icon -mr-1.5 -mt-0.5 shrink-0"
          aria-label="关闭"
          @click="emit('update:open', false)"
        >
          <X class="size-4" aria-hidden="true" />
        </button>
      </header>

      <div class="mp-scroll min-h-0 flex-1 divide-y divide-[var(--border-subtle)] overflow-y-auto px-6">
        <div v-if="proxyField" class="flex items-center justify-between gap-6 py-3.5">
          <div class="min-w-0">
            <div class="text-[13px] font-medium text-[var(--text-primary)]">
              出口线路
            </div>
            <div class="mt-0.5 text-[11px] text-[var(--text-faint)]">
              请求出站所用的代理通道
            </div>
          </div>
          <div class="w-[196px] shrink-0">
            <Select
              :model-value="currentProxy"
              :options="slotOptions"
              :disabled="busy"
              trigger-class="w-full"
              @update:model-value="onProxyChange"
            />
          </div>
        </div>

        <div v-if="isWorkbuddy && productField" class="flex items-center justify-between gap-6 py-3.5">
          <div class="min-w-0">
            <div class="text-[13px] font-medium text-[var(--text-primary)]">
              出站身份
            </div>
            <div class="mt-0.5 text-[11px] text-[var(--text-faint)]">
              向上游声明的客户端类型
            </div>
          </div>
          <div class="w-[196px] shrink-0">
            <Select
              :model-value="currentProduct"
              :options="productOptions"
              :disabled="busy"
              trigger-class="w-full"
              @update:model-value="onProductChange"
            />
          </div>
        </div>

        <div v-if="weightField" class="flex items-center justify-between gap-6 py-3.5">
          <div class="min-w-0">
            <div class="text-[13px] font-medium text-[var(--text-primary)]">
              调度权重
            </div>
            <div class="mt-0.5 text-[11px] text-[var(--text-faint)]">
              仅在同一临期梯队内按比例分流，不会优先于更早到期的账号
            </div>
          </div>
          <div class="mp-seg w-[196px] shrink-0">
            <button
              v-for="w in weightOptions"
              :key="w"
              type="button"
              class="mp-seg-btn mp-mono flex-1"
              :class="{ 'is-active': currentWeight === w }"
              :disabled="busy"
              @click="onWeightChange(w)"
            >
              ×{{ w }}
            </button>
          </div>
        </div>

        <div v-if="disabledModelsField" class="py-3.5" data-testid="disabled-models-row">
          <div class="flex items-center justify-between gap-6">
            <div class="min-w-0">
              <div class="flex items-center gap-1.5 text-[13px] font-medium text-[var(--text-primary)]">
                <span>禁用模型</span>
                <span
                  v-if="disabledModels.length > 0"
                  class="mp-mono rounded bg-amber-500/12 px-1.5 py-px text-[10px] font-semibold text-[var(--amber)]"
                >
                  {{ disabledModels.length }}
                </span>
              </div>
              <div class="mt-0.5 text-[11px] text-[var(--text-faint)]">
                {{ disabledModels.length > 0 ? '已按账号屏蔽以下模型' : '当前允许调度全部模型' }}
              </div>
            </div>
            <div class="w-[196px] shrink-0">
              <Select
                :model-value="MODEL_PICKER_SENTINEL"
                :options="selectableModelOptions"
                :placeholder="selectableModelOptions.length > 0 ? '选择要禁用的模型…' : '暂无可选模型'"
                :disabled="busy || selectableModelOptions.length === 0"
                aria-label="选择要禁用的模型"
                trigger-class="w-full"
                @update:model-value="addDisabledModel"
              />
            </div>
          </div>

          <div v-if="disabledModels.length > 0" class="mt-2.5 flex flex-wrap gap-1.5" data-testid="disabled-model-tags">
            <button
              v-for="modelId in disabledModels"
              :key="modelId"
              type="button"
              :disabled="busy"
              class="inline-flex h-6 items-center gap-1 rounded-[5px] border border-amber-500/30 bg-amber-500/10 px-2 font-mono text-[11px] font-medium text-amber-800 transition-colors hover:bg-amber-500/18 disabled:opacity-50 dark:text-amber-300"
              :title="`点击解除禁用 ${modelId}`"
              @click="removeDisabledModel(modelId)"
            >
              <span>{{ modelId }}</span>
              <X class="size-3" aria-hidden="true" />
            </button>
          </div>
        </div>
      </div>

      <footer class="flex shrink-0 items-center justify-between gap-3 border-t border-[var(--border-subtle)] bg-[var(--bg-subtle)] px-6 py-3">
        <span class="text-[11px] text-[var(--text-faint)]">修改即时生效</span>
        <button
          type="button"
          class="mp-btn"
          @click="emit('update:open', false)"
        >
          完成
        </button>
      </footer>
    </div>
  </Dialog>
</template>
