<script setup lang="ts">
import type { IdentityVersionKey, ProtocolSettings } from '@/features/settings/types'
import { useMutation, useQuery, useQueryClient } from '@tanstack/vue-query'
import { Fingerprint } from 'lucide-vue-next'
import { computed, reactive, ref, watch } from 'vue'
import { toast } from 'vue-sonner'
import { fetchSettingsDetail, saveSettingsPatch } from '@/api/modules/settings'
import { queryKeys } from '@/api/queryKeys'
import Dialog from '@/components/ui/dialog/index.vue'
import { IDENTITY_VERSION_KEYS, normalizeProtocolSettings } from '@/features/settings/normalize'
import {
  buildIdentityVersionsPatch,
  identityVersionErrors,
  isIdentityVersionValid,
} from '@/features/settings/payload'

const emit = defineEmits<{ 'update:dirty': [dirty: boolean] }>()
const queryClient = useQueryClient()

const IDENTITY_LABELS: Record<IdentityVersionKey, string> = {
  desktop_intl: '桌面客户端（国际版）',
  desktop_cn: '桌面客户端（国内版）',
  desktop_cli: '桌面 CLI',
  vscode_product: 'VS Code 产品',
  vscode_ide: 'VS Code IDE',
  cli: 'CLI',
  sdk: 'SDK',
  node: 'Node',
}

const query = useQuery({
  queryKey: queryKeys.settings.detail,
  queryFn: fetchSettingsDetail,
})

const versions = reactive<Record<IdentityVersionKey, string>>(
  Object.fromEntries(IDENTITY_VERSION_KEYS.map(key => [key, ''])) as Record<IdentityVersionKey, string>,
)
const versionsBaseline = ref<Record<IdentityVersionKey, string> | null>(null)
const passwordDialogOpen = ref(false)
const panelPassword = ref('')

const settings = computed<ProtocolSettings>(() => normalizeProtocolSettings(query.data.value))
const versionErrors = computed(() => identityVersionErrors(versions))
const versionDirty = computed(() => {
  if (versionsBaseline.value === null) {
    return false
  }
  return IDENTITY_VERSION_KEYS.some(key => (versions[key] ?? '') !== versionsBaseline.value?.[key])
})

watch(versionDirty, value => emit('update:dirty', value), { immediate: true })

watch(() => query.data.value, (raw) => {
  if (!raw || versionDirty.value) {
    return
  }
  const normalized = normalizeProtocolSettings(raw)
  const nextVersions = Object.fromEntries(
    IDENTITY_VERSION_KEYS.map(key => [key, normalized.identityVersions[key] ?? '']),
  ) as Record<IdentityVersionKey, string>
  versionsBaseline.value = { ...nextVersions }
  Object.assign(versions, nextVersions)
}, { immediate: true })

const versionMutation = useMutation({
  mutationFn: () => saveSettingsPatch(buildIdentityVersionsPatch(versions, panelPassword.value)),
  onSuccess: async () => {
    versionsBaseline.value = Object.fromEntries(
      IDENTITY_VERSION_KEYS.map(key => [key, versions[key] ?? '']),
    ) as Record<IdentityVersionKey, string>
    passwordDialogOpen.value = false
    panelPassword.value = ''
    await queryClient.invalidateQueries({ queryKey: queryKeys.settings.detail })
    toast.success('身份版本已保存')
  },
  onError: (error: unknown) => {
    toast.error(error instanceof Error
      ? error.message
      : '身份版本保存失败')
  },
})

function resetVersions() {
  if (versionsBaseline.value) {
    Object.assign(versions, { ...versionsBaseline.value })
  }
}

function openPasswordDialog() {
  if (Object.keys(versionErrors.value).length > 0) {
    toast.error('请先修正版本号格式')
    return
  }
  passwordDialogOpen.value = true
}

function submitVersions() {
  if (panelPassword.value.trim() === '') {
    toast.error('请输入当前面板密码')
    return
  }
  if (!versionDirty.value) {
    toast.info('身份版本没有变化')
    return
  }
  versionMutation.mutate()
}
</script>

<template>
  <div class="mp-stack">
    <section class="mp-panel">
      <header class="mp-panel-head">
        <h2 class="mp-panel-title">
          <Fingerprint :size="14" />
          身份版本伪装
        </h2>
        <span class="sx-tabbar-hint">应急覆盖上游版本号 · 保存需验证面板密码</span>
      </header>
      <div class="mp-panel-body">
        <div class="sx-version-grid">
          <label v-for="key in IDENTITY_VERSION_KEYS" :key="key" class="mp-field">
            <span class="mp-field-label">{{ IDENTITY_LABELS[key] }}</span>
            <input
              v-model="versions[key]"
              class="mp-input is-mono"
              :placeholder="settings.identityVersionDefaults[key]"
              :class="{ 'is-invalid': !isIdentityVersionValid(versions[key] ?? '') }"
              spellcheck="false"
            >
            <span v-if="versionErrors[key]" class="mp-field-error">{{ versionErrors[key] }}</span>
            <span v-else class="mp-caption">默认 {{ settings.identityVersionDefaults[key] || '未设置' }}</span>
          </label>
        </div>
        <p class="mp-caption">
          版本号只影响出站请求头伪装，不改变实际协议；留空使用内置默认值。
        </p>
      </div>
      <footer class="mp-panel-foot">
        <span class="sx-note">保存时需验证当前面板密码。</span>
        <div class="mp-panel-actions">
          <button class="mp-btn is-compact" type="button" :disabled="!versionDirty" @click="resetVersions">
            重置
          </button>
          <button class="mp-btn is-compact is-primary" type="button" :disabled="!versionDirty" @click="openPasswordDialog">
            {{ versionDirty ? '保存身份版本…' : '身份版本未修改' }}
          </button>
        </div>
      </footer>
    </section>

    <Dialog v-model:open="passwordDialogOpen" title="确认面板密码" description="保存身份版本需要验证当前面板密码。" size="sm">
      <form class="mp-stack" @submit.prevent="submitVersions">
        <label class="mp-field">
          <span class="mp-field-label">当前面板密码</span>
          <input v-model="panelPassword" type="password" class="mp-input" autocomplete="current-password">
        </label>
        <div class="mp-panel-actions">
          <button class="mp-btn is-compact" type="button" @click="passwordDialogOpen = false">
            取消
          </button>
          <button class="mp-btn is-compact is-primary" type="submit" :disabled="versionMutation.isPending.value">
            {{ versionMutation.isPending.value ? '保存中…' : '验证并保存' }}
          </button>
        </div>
      </form>
    </Dialog>
  </div>
</template>

<style scoped>
.sx-tabbar-hint {
  font-size: 12px;
  color: var(--text-faint);
  white-space: nowrap;
}

.mp-btn.is-primary {
  border-color: var(--accent-ink);
  background: var(--accent-ink);
  color: var(--accent-ink-fg);
}

.mp-btn.is-primary:hover:not(:disabled) {
  background: color-mix(in srgb, var(--accent-ink) 88%, var(--bg-surface));
}

.mp-input.is-mono {
  font-family: var(--font-mono);
  font-variant-numeric: tabular-nums;
}

.mp-input.is-invalid {
  border-color: var(--red);
}

.sx-note {
  font-size: 11px;
  line-height: 1.55;
  color: var(--text-muted);
}

.sx-version-grid {
  display: grid;
  grid-template-columns: repeat(4, minmax(0, 1fr));
  gap: 10px;
}

@media (max-width: 960px) {
  .sx-version-grid {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }
}

@media (max-width: 560px) {
  .sx-version-grid {
    grid-template-columns: 1fr;
  }
}
</style>
