<script setup lang="ts">
import { useMutation, useQuery, useQueryClient } from '@tanstack/vue-query'
import { toTypedSchema } from '@vee-validate/zod'
import { ArrowRight, KeyRound, ShieldAlert, ShieldOff } from 'lucide-vue-next'
import { useForm } from 'vee-validate'
import { computed, watch } from 'vue'
import { toast } from 'vue-sonner'
import { changePanelPassword, fetchPanelStatus } from '@/api/auth'
import { fetchSettingsOverview, saveSettingsPatch } from '@/api/modules/settings'
import { queryKeys } from '@/api/queryKeys'
import { setPanelToken } from '@/api/session'
import { confirm as confirmDialog } from '@/components/common/confirm-dialog/useConfirm'
import { passwordChangeSchema } from '@/features/settings/schema'

const emit = defineEmits<{
  'update:dirty': [value: boolean]
}>()

const queryClient = useQueryClient()
const statusQuery = useQuery({
  queryKey: queryKeys.panelStatus,
  queryFn: fetchPanelStatus,
})
const overviewQuery = useQuery({
  queryKey: queryKeys.settings.overview,
  queryFn: fetchSettingsOverview,
})

const { errors, defineField, resetForm, validate, values } = useForm({
  validationSchema: toTypedSchema(passwordChangeSchema),
  initialValues: { current: '', next: '', confirm: '' },
})
const [current, currentAttrs] = defineField('current')
const [next, nextAttrs] = defineField('next')
const [confirm, confirmAttrs] = defineField('confirm')

const dirty = computed(() => current.value !== '' || next.value !== '' || confirm.value !== '')
watch(dirty, value => emit('update:dirty', value), { immediate: true })

const changeMutation = useMutation({
  mutationFn: (input: { current: string, next: string }) => changePanelPassword(input.current, input.next),
  onSuccess: async (result) => {
    // 后端换密会吊销其它浏览器会话并下发新 token，这里必须立刻接管
    setPanelToken(result.token)
    resetForm()
    await queryClient.invalidateQueries({ queryKey: queryKeys.panelStatus })
    toast.success('面板密码已更新')
  },
  onError: error => toast.error(error instanceof Error
    ? error.message
    : '修改失败'),
})

async function onClick(): Promise<void> {
  const result = await validate()
  if (!result.valid) {
    return
  }
  changeMutation.mutate({ current: values.current ?? '', next: values.next ?? '' })
}

const authDisabledMutation = useMutation({
  mutationFn: (disabled: boolean) => saveSettingsPatch({ auth_disabled: disabled }),
  onSuccess: async (_reply, disabled) => {
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: queryKeys.settings.overview }),
      queryClient.invalidateQueries({ queryKey: queryKeys.settings.detail }),
    ])
    toast.success(disabled
      ? '已关闭 API Key 校验（免 Key 访问）'
      : '已重新启用 API Key 校验')
  },
  onError: error => toast.error(error instanceof Error
    ? error.message
    : '切换 API 鉴权失败'),
})

async function toggleAuthDisabled(): Promise<void> {
  if (authDisabledMutation.isPending.value) {
    return
  }
  const nextDisabled = !(overviewQuery.data.value?.authDisabled === true)
  if (nextDisabled) {
    const ok = await confirmDialog({
      title: '关闭 API Key 校验？',
      description: '开启免 Key 访问后，所有能连上本机/局域网代理端口的客户端都将无需 API Key 直接调用模型。',
      danger: true,
      confirmText: '确认关闭校验',
    })
    if (!ok) {
      return
    }
  }
  authDisabledMutation.mutate(nextDisabled)
}

const status = computed(() => statusQuery.data.value ?? null)
const overview = computed(() => overviewQuery.data.value ?? null)
const authDisabled = computed(() => overview.value?.authDisabled === true)
</script>

<template>
  <div class="mp-stack">
    <section class="mp-panel">
      <header class="mp-panel-head">
        <h2 class="mp-panel-title">
          <ShieldOff aria-hidden="true" />
          API 访问鉴权
        </h2>
        <div class="mp-panel-actions">
          <span class="mp-badge" :class="authDisabled ? 'is-warn' : 'is-ok'">
            <span class="sx-dot" :class="authDisabled ? 'is-warn' : 'is-ok'" />
            {{ authDisabled ? '免 Key 访问' : '校验已启用' }}
          </span>
          <RouterLink to="/keys" class="mp-btn is-compact">
            管理密钥
            <ArrowRight aria-hidden="true" />
          </RouterLink>
        </div>
      </header>
      <div class="mp-panel-body">
        <div class="mp-switch-row">
          <span class="mp-switch-text">
            <span class="mp-switch-title">关闭 API Key 校验（免 Key 访问）</span>
            <span class="mp-switch-desc">仅建议在纯本机自用环境开启；开启后 `/v1/*` 接口不再校验 Bearer Key。</span>
          </span>
          <button
            type="button"
            class="mp-switch"
            role="switch"
            :aria-checked="authDisabled"
            :disabled="overviewQuery.isPending.value || authDisabledMutation.isPending.value"
            @click="toggleAuthDisabled"
          />
        </div>
        <p v-if="authDisabled" class="sx-alert">
          <ShieldAlert aria-hidden="true" />
          当前处于免 Key 模式，请勿将代理端口暴露到公网。
        </p>
      </div>
    </section>

    <section class="mp-panel">
      <header class="mp-panel-head">
        <h2 class="mp-panel-title">
          <KeyRound aria-hidden="true" />
          修改面板密码
        </h2>
      </header>
      <form class="mp-panel-body" @submit.prevent="onClick">
        <p v-if="status?.panel_password_is_default" class="sx-alert">
          <ShieldAlert aria-hidden="true" />
          仍在使用默认密码，建议立即在下方修改。
        </p>
        <p v-if="status?.crypto_ok === false" class="sx-alert is-danger">
          <ShieldAlert aria-hidden="true" />
          密码学后端不可用：{{ status.crypto_error || '未知原因' }}
        </p>
        <p class="sx-note">
          密码只发往后端做散列校验，前端不回显、不落任何存储。修改成功后其它浏览器会话会失效。
        </p>
        <div class="sx-grid-3">
          <label class="mp-field">
            <span class="mp-field-label">当前密码</span>
            <input
              v-model="current"
              v-bind="currentAttrs"
              type="password"
              autocomplete="current-password"
              class="mp-input"
            >
            <span v-if="errors.current" class="mp-field-error">{{ errors.current }}</span>
          </label>
          <label class="mp-field">
            <span class="mp-field-label">新密码</span>
            <input
              v-model="next"
              v-bind="nextAttrs"
              type="password"
              autocomplete="new-password"
              class="mp-input"
            >
            <span v-if="errors.next" class="mp-field-error">{{ errors.next }}</span>
          </label>
          <label class="mp-field">
            <span class="mp-field-label">确认新密码</span>
            <input
              v-model="confirm"
              v-bind="confirmAttrs"
              type="password"
              autocomplete="new-password"
              class="mp-input"
            >
            <span v-if="errors.confirm" class="mp-field-error">{{ errors.confirm }}</span>
          </label>
        </div>
      </form>
      <footer class="mp-panel-foot">
        <span>{{ dirty ? '有未保存的密码修改' : '未做改动' }}</span>
        <div class="mp-panel-actions">
          <button type="button" class="mp-btn is-compact" :disabled="!dirty" @click="resetForm()">
            重置
          </button>
          <button
            type="button"
            class="mp-btn is-compact is-primary"
            :disabled="!dirty || changeMutation.isPending.value"
            @click="onClick"
          >
            {{ changeMutation.isPending.value ? '保存中' : '更新密码' }}
          </button>
        </div>
      </footer>
    </section>
  </div>
</template>

<style scoped>
.sx-note {
  font-size: 11px;
  line-height: 1.55;
  color: var(--text-muted);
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

.mp-btn.is-primary {
  border-color: var(--accent-ink);
  background: var(--accent-ink);
  color: var(--accent-ink-fg);
}

.mp-btn.is-primary:hover:not(:disabled) {
  background: color-mix(in srgb, var(--accent-ink) 88%, var(--bg-surface));
}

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

.sx-grid-3 {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(180px, 1fr));
  gap: 10px;
}
</style>
