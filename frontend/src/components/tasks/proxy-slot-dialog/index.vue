<script setup lang="ts">
import type { ProxySlot } from '@/features/tasks/types'
import { toTypedSchema } from '@vee-validate/zod'
import { useForm } from 'vee-validate'
import { watch } from 'vue'
import Dialog from '@/components/ui/dialog/index.vue'
import { proxySlotSchema } from '@/features/tasks/schema'

const props = defineProps<{
  open: boolean
  target: ProxySlot | null
  pending: boolean
}>()

const emit = defineEmits<{
  'update:open': [value: boolean]
  'submit': [value: { name: string, url: string, enabled: boolean }]
}>()

const { errors, defineField, handleSubmit, resetForm } = useForm({
  validationSchema: toTypedSchema(proxySlotSchema),
  initialValues: { name: '', url: '', enabled: true },
})

const [name, nameAttrs] = defineField('name')
const [url, urlAttrs] = defineField('url')
const [enabled] = defineField('enabled')

watch(() => props.open, (open) => {
  if (!open)
    return
  resetForm({
    values: {
      name: props.target?.name ?? '',
      url: props.target?.url ?? '',
      enabled: props.target?.enabled ?? true,
    },
  })
})

const onSubmit = handleSubmit((values) => {
  emit('submit', {
    name: values.name,
    url: values.url,
    enabled: values.enabled,
  })
})
</script>

<template>
  <Dialog
    :open="open"
    :title="target ? '编辑代理槽位' : '新增代理槽位'"
    description="配置 HTTP(S) 或 SOCKS5 代理地址，留空表示直连。"
    size="md"
    :dismissible="!pending"
    @update:open="emit('update:open', $event)"
  >
    <form class="tx-form" novalidate @submit.prevent="onSubmit">
      <label class="mp-field">
        <span class="mp-field-label">名称</span>
        <input
          v-model="name"
          v-bind="nameAttrs"
          class="mp-input"
          :class="{ 'is-invalid': errors.name }"
          placeholder="例如 香港出口"
          maxlength="40"
        >
        <span v-if="errors.name" class="tx-field-error">{{ errors.name }}</span>
      </label>

      <label class="mp-field">
        <span class="mp-field-label">代理地址</span>
        <input
          v-model="url"
          v-bind="urlAttrs"
          class="mp-input is-mono"
          :class="{ 'is-invalid': errors.url }"
          placeholder="http://user:pass@host:port 或 socks5://host:port"
        >
        <span v-if="errors.url" class="tx-field-error">{{ errors.url }}</span>
      </label>

      <div class="mp-switch-row">
        <span class="mp-switch-title">启用该槽位</span>
        <button
          type="button"
          class="mp-switch"
          :class="{ 'is-on': enabled }"
          role="switch"
          :aria-checked="enabled"
          aria-label="启用该槽位"
          @click="enabled = !enabled"
        />
      </div>

      <div class="tx-form-actions">
        <button type="button" class="mp-btn is-compact" :disabled="pending" @click="emit('update:open', false)">
          取消
        </button>
        <button type="submit" class="mp-btn is-compact is-primary" :disabled="pending">
          {{ pending ? '保存中' : '保存' }}
        </button>
      </div>
    </form>
  </Dialog>
</template>

<style scoped>
/* 槽位表单 */
/* ---------------------------------------------------------------- 弹窗表单 */
.tx-form {
  display: flex;
  flex-direction: column;
  gap: 10px;
  margin-top: 10px;
}

.tx-field-error {
  font-size: 11px;
  color: var(--red);
}

.tx-form-actions {
  display: flex;
  justify-content: flex-end;
  gap: 8px;
  padding-top: 2px;
}
</style>
