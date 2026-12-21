<script setup lang="ts">
import type { KeyRecord } from '@/features/keys/types'
import { toTypedSchema } from '@vee-validate/zod'
import { RefreshCw, X } from 'lucide-vue-next'
import { useForm } from 'vee-validate'
import { computed, watch } from 'vue'
import { z } from 'zod'
import Dialog from '@/components/ui/dialog/index.vue'
import Select from '@/components/ui/select/index.vue'
import { keySchema, REALM_OPTIONS } from '@/features/keys/schema'

export interface KeyFormSubmitValue {
  name: string
  key: string
  realm: string
  enabled: boolean
  models: string[]
  accounts: string[]
  concurrencyLimit: number | null
}

const props = withDefaults(defineProps<{
  open: boolean
  record?: KeyRecord | null
  submitting?: boolean
}>(), {
  record: null,
  submitting: false,
})

const emit = defineEmits<{
  'update:open': [value: boolean]
  'submit': [value: KeyFormSubmitValue]
}>()

const isEdit = computed(() => props.record !== null)

/** 编辑态允许空密钥（表示保留原密文），新建态仍要求 ≥4 位。 */
const formSchema = keySchema.extend({
  key: z.string().trim().max(200, '密钥格式不正确').refine(
    value => value === '' || value.length >= 4,
    '密钥至少 4 个字符',
  ),
  realm: z.string().refine(
    value => REALM_OPTIONS.some(option => option.value === value),
    '渠道不合法',
  ),
  modelsText: z.string(),
  accountsText: z.string(),
  concurrencyText: z.preprocess(
    value => (value === null || value === undefined
      ? ''
      : String(value)),
    z.string().trim().refine(
      (value) => {
        if (value === '')
          return true
        const num = Number(value)
        return Number.isInteger(num) && num >= 0 && num <= 1000
      },
      '请输入 0–1000 的整数',
    ),
  ),
})

const { errors, defineField, handleSubmit, resetForm, setErrors } = useForm({
  validationSchema: toTypedSchema(formSchema),
  initialValues: {
    name: '',
    key: '',
    realm: '',
    enabled: true,
    modelsText: '',
    accountsText: '',
    concurrencyText: '',
  },
})

const [name, nameAttrs] = defineField('name')
const [secret, secretAttrs] = defineField('key')
const [realm, realmAttrs] = defineField('realm')
const [modelsText] = defineField('modelsText')
const [accountsText] = defineField('accountsText')
const [concurrencyText, concurrencyAttrs] = defineField('concurrencyText')

function parseTokenList(raw: string): string[] {
  const seen = new Set<string>()
  const out: string[] = []
  for (const part of raw.split(/[\n,，]+/)) {
    const token = part.trim()
    if (token !== '' && !seen.has(token)) {
      seen.add(token)
      out.push(token)
    }
  }
  return out
}

/** 24 字节随机数转 hex：足够高的熵，且不依赖任何第三方库。 */
function randomSecret(): string {
  const bytes = new Uint8Array(24)
  crypto.getRandomValues(bytes)
  const hex = Array.from(bytes, byte => byte.toString(16).padStart(2, '0')).join('')
  return `sk-mux-${hex}`
}

function fillRandom(): void {
  secret.value = randomSecret()
}

watch(() => props.open, (open) => {
  if (!open)
    return
  const record = props.record
  resetForm({
    values: {
      name: record?.name ?? '',
      key: record === null
        ? randomSecret()
        : '',
      realm: record?.realm ?? '',
      enabled: record?.enabled ?? true,
      modelsText: record?.models.join(', ') ?? '',
      accountsText: record?.accounts.join(', ') ?? '',
      concurrencyText: record?.concurrencyLimit !== null && record?.concurrencyLimit !== undefined
        ? String(record.concurrencyLimit)
        : '',
    },
  })
}, { immediate: true })

const submit = handleSubmit((values) => {
  if (!isEdit.value && values.key.trim().length < 4) {
    setErrors({ key: '密钥至少 4 个字符' })
    return
  }
  const parsedLimit = values.concurrencyText.trim() === ''
    ? null
    : Number(values.concurrencyText.trim())
  emit('submit', {
    name: values.name,
    key: values.key,
    realm: values.realm,
    enabled: isEdit.value
      ? (props.record?.enabled ?? true)
      : true,
    models: parseTokenList(values.modelsText),
    accounts: parseTokenList(values.accountsText),
    concurrencyLimit: parsedLimit !== null && parsedLimit > 0
      ? parsedLimit
      : null,
  })
})

function close(): void {
  emit('update:open', false)
}

function onRealmUpdate(value: string | number): void {
  realm.value = String(value)
  realmAttrs.value.onChange()
}
</script>

<template>
  <Dialog
    :open="open"
    :title="isEdit ? '编辑 API Key' : '新建 API Key'"
    :dismissible="!submitting"
    width-class="max-w-[560px]"
    flush
    @update:open="emit('update:open', $event)"
  >
    <form class="kx-form" @submit.prevent="submit">
      <header class="kx-head">
        <div class="kx-head-main">
          <h2 class="kx-title">
            {{ isEdit ? '编辑 API Key' : '新建 API Key' }}
          </h2>
          <code v-if="isEdit && record?.masked" class="kx-masked-pill">{{ record.masked }}</code>
        </div>
        <button
          v-if="!submitting"
          type="button"
          class="mp-icon-btn"
          aria-label="关闭"
          @click="close"
        >
          <X :size="15" aria-hidden="true" />
        </button>
      </header>

      <div class="kx-body">
        <section class="kx-section">
          <div class="kx-row">
            <label class="kx-row-label" for="kx-key-name">
              名称<span class="kx-req" aria-hidden="true">*</span>
            </label>
            <div class="kx-row-control">
              <input
                id="kx-key-name"
                v-model="name"
                v-bind="nameAttrs"
                class="mp-input kx-input-lg"
                :class="{ 'is-invalid': Boolean(errors.name) }"
                maxlength="60"
                placeholder="例如：Cursor 生产、本地 CLI"
              >
              <span v-if="errors.name" class="kx-field-error">{{ errors.name }}</span>
            </div>
          </div>

          <div v-if="!isEdit" class="kx-row">
            <label class="kx-row-label" for="kx-key-secret">
              密钥值<span class="kx-req" aria-hidden="true">*</span>
            </label>
            <div class="kx-row-control">
              <div class="kx-secret-box" :class="{ 'is-invalid': Boolean(errors.key) }">
                <input
                  id="kx-key-secret"
                  v-model="secret"
                  v-bind="secretAttrs"
                  class="kx-secret-input"
                  placeholder="4–200 字符，可自定义或随机生成"
                  autocomplete="off"
                  data-testid="key-secret-input"
                >
                <button
                  type="button"
                  class="kx-secret-action"
                  title="重新生成随机密钥"
                  data-testid="key-random"
                  @click="fillRandom"
                >
                  <RefreshCw :size="12" aria-hidden="true" />
                  <span>随机生成</span>
                </button>
              </div>
              <span v-if="errors.key" class="kx-field-error">{{ errors.key }}</span>
            </div>
          </div>

          <div class="kx-row">
            <span class="kx-row-label">作用出口</span>
            <div class="kx-row-control">
              <Select
                :model-value="realm ?? ''"
                :options="REALM_OPTIONS"
                trigger-class="w-full h-[32px] text-[13px]"
                @update:model-value="onRealmUpdate"
                @blur="realmAttrs.onBlur"
              />
              <span v-if="errors.realm" class="kx-field-error">{{ errors.realm }}</span>
            </div>
          </div>
        </section>

        <section class="kx-section kx-section-divider" data-testid="key-constraints-body">
          <div class="kx-section-head">
            <span class="kx-section-title">访问约束</span>
            <span class="kx-section-note">可选，留空表示不限；多项用逗号分隔</span>
          </div>

          <div class="kx-row">
            <label class="kx-row-label" for="kx-key-models">模型白名单</label>
            <div class="kx-row-control">
              <input
                id="kx-key-models"
                v-model="modelsText"
                class="mp-input kx-input-lg is-mono"
                placeholder="例如：claude-sonnet-4-6, gpt-5.2"
                data-testid="key-models-input"
              >
            </div>
          </div>

          <div class="kx-row">
            <label class="kx-row-label" for="kx-key-accounts">账号绑定</label>
            <div class="kx-row-control">
              <input
                id="kx-key-accounts"
                v-model="accountsText"
                class="mp-input kx-input-lg is-mono"
                placeholder="例如：acc_186, acc_ca_01"
                data-testid="key-accounts-input"
              >
            </div>
          </div>

          <div class="kx-row">
            <label class="kx-row-label" for="kx-key-concurrency">并发上限</label>
            <div class="kx-row-control">
              <input
                id="kx-key-concurrency"
                v-model="concurrencyText"
                v-bind="concurrencyAttrs"
                class="mp-input kx-input-lg"
                :class="{ 'is-invalid': Boolean(errors.concurrencyText) }"
                type="number"
                min="0"
                max="1000"
                step="1"
                placeholder="同时进行的最大请求数，留空不限"
                data-testid="key-concurrency-input"
              >
              <span v-if="errors.concurrencyText" class="kx-field-error">{{ errors.concurrencyText }}</span>
            </div>
          </div>
        </section>
      </div>

      <footer class="kx-foot">
        <div class="kx-foot-left">
          <span v-if="!isEdit" class="kx-live-note">
            <span class="kx-live-dot" aria-hidden="true" />
            创建后立即生效
          </span>
        </div>

        <div class="kx-foot-actions">
          <button type="button" class="mp-btn" @click="close">
            取消
          </button>
          <button type="submit" class="mp-btn is-compact is-primary" :disabled="submitting">
            {{ submitting ? '保存中' : (isEdit ? '保存修改' : '创建密钥') }}
          </button>
        </div>
      </footer>
    </form>
  </Dialog>
</template>

<style scoped>
/* 新建 / 编辑 Key 弹窗：560px 横向表单（左 label / 右 value） */
.kx-form {
  display: flex;
  flex-direction: column;
  min-height: 0;
  max-height: 85vh;
}

.kx-head {
  display: flex;
  flex-shrink: 0;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 14px 16px 14px 20px;
  border-bottom: 1px solid var(--border-subtle);
}

.kx-head-main {
  display: flex;
  align-items: center;
  gap: 10px;
  min-width: 0;
}

.kx-title {
  margin: 0;
  font-size: 15px;
  font-weight: 600;
  letter-spacing: -0.015em;
  color: var(--text-strong);
}

.kx-masked-pill {
  padding: 2px 7px;
  border: 1px solid var(--border-default);
  border-radius: 5px;
  background: var(--bg-subtle);
  font-family: var(--font-mono);
  font-size: 11px;
  color: var(--text-secondary);
}

.kx-body {
  display: flex;
  flex: 1;
  flex-direction: column;
  gap: 16px;
  overflow-y: auto;
  padding: 18px 20px 20px;
}

.kx-section {
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.kx-section-divider {
  padding-top: 16px;
  border-top: 1px solid var(--border-subtle);
}

.kx-section-head {
  display: flex;
  align-items: baseline;
  justify-content: space-between;
  gap: 8px;
  margin-bottom: 2px;
}

.kx-section-title {
  font-size: 12px;
  font-weight: 600;
  color: var(--text-strong);
}

.kx-section-note {
  font-size: 11px;
  color: var(--text-faint);
}

/* 水平 label / value 行 */
.kx-row {
  display: grid;
  grid-template-columns: 76px minmax(0, 1fr);
  align-items: start;
  gap: 12px;
}

.kx-row-label {
  display: inline-flex;
  align-items: center;
  justify-content: flex-end;
  height: 32px;
  font-size: 12px;
  font-weight: 500;
  color: var(--text-secondary);
  white-space: nowrap;
}

.kx-row-control {
  display: flex;
  flex-direction: column;
  gap: 4px;
  min-width: 0;
}

.kx-row-control :deep(button[role='combobox']) {
  height: 32px;
  font-size: 13px;
}

.kx-input-lg {
  height: 32px;
}

.kx-req {
  margin-left: 2px;
  color: var(--red);
}

.kx-field-error {
  font-size: 11px;
  color: var(--red);
}

/* 一体式密钥输入框 */
.kx-secret-box {
  display: flex;
  align-items: stretch;
  height: 32px;
  border: 1px solid var(--border-default);
  border-radius: 6px;
  background: var(--bg-surface);
  overflow: hidden;
  transition:
    border-color 0.12s ease,
    box-shadow 0.12s ease;
}

.kx-secret-box:hover {
  border-color: var(--border-strong);
}

.kx-secret-box:focus-within {
  border-color: var(--accent-ink);
  box-shadow: 0 0 0 3px color-mix(in srgb, var(--accent-ink) 12%, transparent);
}

.kx-secret-box.is-invalid {
  border-color: var(--red);
}

.kx-secret-input {
  flex: 1;
  min-width: 0;
  padding: 0 10px;
  border: 0;
  outline: none;
  background: transparent;
  font-family: var(--font-mono);
  font-size: 12px;
  color: var(--text-primary);
}

.kx-secret-input::placeholder {
  color: var(--text-faint);
}

.kx-secret-action {
  display: inline-flex;
  flex-shrink: 0;
  align-items: center;
  gap: 5px;
  padding: 0 11px;
  border: 0;
  border-left: 1px solid var(--border-subtle);
  background: var(--bg-subtle);
  font-family: inherit;
  font-size: 12px;
  font-weight: 500;
  color: var(--text-secondary);
  white-space: nowrap;
  cursor: pointer;
  transition:
    background-color 0.12s ease,
    color 0.12s ease;
}

.kx-secret-action:hover {
  background: var(--bg-sunken);
  color: var(--text-strong);
}

/* 底部浅灰操作栏 */
.kx-foot {
  display: flex;
  flex-shrink: 0;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 12px 20px;
  border-top: 1px solid var(--border-subtle);
  background: var(--bg-subtle);
}

.kx-foot-left {
  display: flex;
  align-items: center;
}

.kx-live-note {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  font-size: 12px;
  color: var(--text-muted);
}

.kx-live-dot {
  width: 6px;
  height: 6px;
  border-radius: 999px;
  background: var(--emerald);
}

.kx-foot-actions {
  display: flex;
  align-items: center;
  gap: 8px;
}
</style>
