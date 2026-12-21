<script setup lang="ts">
import { useQueryClient } from '@tanstack/vue-query'
import { computed, onBeforeUnmount, reactive, ref, watch } from 'vue'
import { onBeforeRouteLeave } from 'vue-router'
import { queryKeys } from '@/api/queryKeys'
import { confirm } from '@/components/common/confirm-dialog/useConfirm'
import ErrorBoundary from '@/components/common/error-boundary/index.vue'
import ChannelsSection from '@/components/settings/channels/index.vue'
import DiagnosticsSection from '@/components/settings/diagnostics/index.vue'
import PanelSecuritySection from '@/components/settings/panel-security/index.vue'
import PricingSection from '@/components/settings/pricing/index.vue'
import ProtocolSection from '@/components/settings/protocol/index.vue'
import RoutingSection from '@/components/settings/routing/index.vue'
import UpdatesSection from '@/components/settings/updates/index.vue'
import { useTopbarStore } from '@/stores/topbar'

const SECTIONS = [
  {
    id: 'panel',
    label: '安全与鉴权',
    hint: 'API 鉴权、面板密码与身份版本伪装',
  },
  {
    id: 'gateway',
    label: '网关与协议',
    hint: '调度开关、自动池、额度巡检与协议兼容',
  },
  {
    id: 'pricing',
    label: '定价配置',
    hint: '取价开关与生效策略',
  },
  {
    id: 'channels',
    label: '扩展渠道',
    hint: 'CodeArts、QuWork、DoubaoWork 与 Trae 国内版',
  },
  {
    id: 'updates',
    label: '更新检查',
    hint: '版本与发布说明',
  },
  {
    id: 'diagnostics',
    label: '日志与诊断',
    hint: '最近日志、筛选与脱敏导出',
  },
] as const

type SectionId = typeof SECTIONS[number]['id']

interface TabFormHandle {
  dirty: boolean
  saving: boolean
  reset: () => void
  submit: () => void
}

const topbar = useTopbarStore()
const queryClient = useQueryClient()

const active = ref<SectionId>('panel')
const panelSecurityDirty = ref(false)
const panelIdentityDirty = ref(false)
const gatewayRef = ref<TabFormHandle | null>(null)
const channelsRef = ref<TabFormHandle | null>(null)
const dirty = reactive<Record<SectionId, boolean>>({
  panel: false,
  gateway: false,
  pricing: false,
  channels: false,
  updates: false,
  diagnostics: false,
})

watch([panelSecurityDirty, panelIdentityDirty], ([securityDirty, identityDirty]) => {
  dirty.panel = securityDirty || identityDirty
})

const showTabSaveActions = computed(() => active.value === 'gateway' || active.value === 'channels')
const activeFormRef = computed<TabFormHandle | null>(() => {
  if (active.value === 'gateway') {
    return gatewayRef.value
  }
  return active.value === 'channels'
    ? channelsRef.value
    : null
})
const activeFormDirty = computed(() => dirty[active.value] === true)
const activeFormSaving = computed(() => activeFormRef.value?.saving === true)

const dirtySections = computed(() => SECTIONS.filter(section => dirty[section.id]))
const hasDirty = computed(() => dirtySections.value.length > 0)
const currentSection = computed(() => SECTIONS.find(section => section.id === active.value) ?? SECTIONS[0])

const statusText = computed(() =>
  hasDirty.value
    ? '有未保存的修改'
    : `设置 · ${currentSection.value.label}`,
)

// ------------------------------------------------------------------ 刷新
const refreshing = ref(false)

async function refreshCurrent(): Promise<void> {
  refreshing.value = true
  try {
    const refetch = (queryKey: readonly unknown[]): Promise<unknown> =>
      queryClient.refetchQueries({ queryKey })
    if (active.value === 'panel') {
      await Promise.all([
        refetch(queryKeys.panelStatus),
        refetch(queryKeys.settings.overview),
        refetch(queryKeys.settings.detail),
      ])
    }
    else if (active.value === 'pricing') {
      await Promise.all([
        refetch(queryKeys.settings.overview),
        refetch(queryKeys.settings.pricing),
      ])
    }
    else if (active.value === 'gateway' || active.value === 'channels') {
      await refetch(queryKeys.settings.detail)
    }
    else if (active.value === 'updates') {
      await Promise.all([
        refetch(queryKeys.settings.updates),
        refetch(queryKeys.settings.updatesBackups),
        refetch(queryKeys.settings.detail),
      ])
    }
    else {
      await refetch(['settings', 'logs'])
    }
  }
  finally {
    refreshing.value = false
  }
}

// 只在状态文案变化时重注册，避免把 busy 写进依赖导致 manualBusy 被反复重置
watch([statusText, hasDirty], () => {
  topbar.setActions({
    statusText: statusText.value,
    statusTone: hasDirty.value ? 'fallback' : 'muted',
    refresh: refreshCurrent,
    busy: refreshing,
  })
}, { immediate: true })

onBeforeUnmount(() => {
  topbar.clearActions()
})

// ------------------------------------------------------------------ 分区切换
function leaveHint(): string {
  return `以下分区有未保存的修改：${dirtySections.value.map(section => section.label).join('、')}。确定要放弃吗？`
}

async function selectSection(id: SectionId): Promise<void> {
  if (id === active.value) {
    return
  }
  if (hasDirty.value && !await confirm({
    title: '放弃未保存的修改？',
    description: leaveHint(),
    danger: true,
  })) {
    return
  }
  dirtySections.value.forEach((section) => {
    dirty[section.id] = false
  })
  panelSecurityDirty.value = false
  panelIdentityDirty.value = false
  active.value = id
}

onBeforeRouteLeave(() => {
  if (!hasDirty.value && dirty[active.value] !== true) {
    return true
  }
  return confirm({
    title: '离开设置页？',
    description: leaveHint(),
    danger: true,
  })
})
</script>

<template>
  <div class="sx-page">
    <nav class="sx-tabbar" aria-label="设置分区">
      <div class="mp-tabs" role="tablist">
        <button
          v-for="section in SECTIONS"
          :key="section.id"
          type="button"
          class="mp-tab"
          :class="{ 'is-active': active === section.id }"
          role="tab"
          :aria-selected="active === section.id"
          :aria-current="active === section.id ? 'page' : undefined"
          @click="selectSection(section.id)"
        >
          {{ section.label }}
        </button>
      </div>
      <div v-if="showTabSaveActions" class="sx-tabbar-actions">
        <span v-if="activeFormDirty" class="sx-dirty-pill">
          有未保存的修改
        </span>
        <span v-else class="sx-tabbar-hint">
          已与服务器同步
        </span>
        <button
          class="mp-btn is-compact"
          type="button"
          :disabled="!activeFormDirty || activeFormSaving"
          @click="activeFormRef?.reset()"
        >
          重置
        </button>
        <button
          class="mp-btn is-compact is-primary"
          type="button"
          :disabled="!activeFormDirty || activeFormSaving"
          @click="activeFormRef?.submit()"
        >
          {{ activeFormSaving ? '保存中…' : '保存' }}
        </button>
      </div>
      <span v-else-if="hasDirty" class="sx-dirty-pill">
        有未保存的改动：{{ dirtySections.map(section => section.label).join('、') }}
      </span>
      <span v-else class="sx-tabbar-hint">
        {{ currentSection.hint }}
      </span>
    </nav>

    <div class="sx-main">
      <ErrorBoundary>
        <div v-if="active === 'panel'" class="mp-stack">
          <PanelSecuritySection @update:dirty="panelSecurityDirty = $event" />
          <ProtocolSection @update:dirty="panelIdentityDirty = $event" />
        </div>
        <RoutingSection v-else-if="active === 'gateway'" ref="gatewayRef" hide-save-bar @update:dirty="dirty.gateway = $event" />
        <PricingSection v-else-if="active === 'pricing'" @update:dirty="dirty.pricing = $event" />
        <ChannelsSection v-else-if="active === 'channels'" ref="channelsRef" hide-save-bar @update:dirty="dirty.channels = $event" />
        <UpdatesSection v-else-if="active === 'updates'" @update:dirty="dirty.updates = $event" />
        <DiagnosticsSection v-else />
      </ErrorBoundary>
    </div>
  </div>
</template>

<style scoped src="./settings.css"></style>
