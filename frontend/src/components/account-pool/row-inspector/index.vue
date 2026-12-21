<script setup lang="ts">
import type { ActionSpec } from '@/features/accounts/actions'
import type { ChannelAdapter } from '@/features/accounts/adapters/base'
import type { NormalizedAccount } from '@/features/accounts/types'
import { CheckCircle2, Download, KeyRound, RotateCcw, SlidersHorizontal, Trash2 } from 'lucide-vue-next'
import { computed, onBeforeUnmount, onMounted } from 'vue'
import { toast } from 'vue-sonner'
import { exportAccountsDocument } from '@/api/channels/pool'
import { cooldownItems } from '@/features/accounts/shared/display'
import { downloadJson } from '@/lib/download'
import { dayjs } from '@/lib/format'

const props = defineProps<{
  account: NormalizedAccount | null
  open: boolean
  adapter: ChannelAdapter | null
  actions: ActionSpec[]
  pending: ReadonlySet<string>
  placeAbove?: boolean
  anchorStyle?: Record<string, string>
}>()

const emit = defineEmits<{
  close: []
  runAction: [spec: ActionSpec, account: NormalizedAccount]
  openPolicy: [account: NormalizedAccount]
}>()

const editable = computed(() => props.adapter?.editable ?? {})
const isApiKey = computed(() => props.account?.extra?.apiKey === true)
const isWorkbuddy = computed(() =>
  props.account?.channel === 'workbuddy-cn' || props.account?.channel === 'workbuddy-intl',
)

const busy = computed(() => {
  const account = props.account
  if (!account || !props.pending.size)
    return false
  const prefix = `${account.channel}:${account.uid}:`
  for (const key of props.pending) {
    if (key.startsWith(prefix))
      return true
  }
  return false
})

function findAction(id: string): ActionSpec | undefined {
  return props.actions.find(action => action.id === id)
}

function trigger(spec: ActionSpec | undefined): void {
  if (!spec || !props.account || busy.value)
    return
  emit('runAction', spec, props.account)
  emit('close')
}

const hasPolicySettings = computed(() =>
  Boolean(editable.value.proxy || editable.value.weight || editable.value.product || editable.value.disabledModels),
)
const checkinSpec = computed(() => findAction('checkin'))
const credentialRefreshSpec = computed(() => (isApiKey.value
  ? undefined
  : findAction('refresh')))
const hasCool = computed(() => {
  if (!props.account)
    return false
  return (props.account.cooldownSeconds ?? 0) > 0
    || cooldownItems(props.account).length > 0
    || props.account.status === 'cooling'
})
const clearSpec = computed(() => (hasCool.value
  ? findAction('clear-cooldown')
  : undefined))
const canExportJson = computed(() => isWorkbuddy.value)
const deleteSpec = computed(() => findAction('delete'))
const hasPrimaryItems = computed(() =>
  Boolean(hasPolicySettings.value || checkinSpec.value || credentialRefreshSpec.value || clearSpec.value || canExportJson.value),
)

function openPolicy(): void {
  const account = props.account
  if (!account || busy.value)
    return
  if (document.activeElement instanceof HTMLElement)
    document.activeElement.blur()
  emit('openPolicy', account)
  emit('close')
}

async function exportAccountJson(): Promise<void> {
  const account = props.account
  if (!account || !canExportJson.value || busy.value)
    return
  const realm = account.channel === 'workbuddy-cn'
    ? 'cn'
    : 'intl'
  emit('close')
  try {
    const doc = await exportAccountsDocument({
      realm,
      uids: [account.uid],
    })
    const stamp = dayjs().toISOString().slice(0, 19).replace(/[:T]/g, '-')
    downloadJson(doc, `muxpool2api-account-${account.uid}-${stamp}.json`)
    toast.success('已导出账号 JSON')
  }
  catch (error) {
    toast.error(error instanceof Error
      ? error.message
      : '导出 JSON 失败')
  }
}

function onKeydown(event: KeyboardEvent): void {
  if (event.key === 'Escape' && props.open)
    emit('close')
}

function onDocClick(event: MouseEvent): void {
  if (!props.open)
    return
  const target = event.target as HTMLElement | null
  if (target?.closest('.ap-inspector') || target?.closest('.ap-op-more'))
    return
  emit('close')
}

function onAnyScroll(event: Event): void {
  if (!props.open)
    return
  const target = event.target as HTMLElement | null
  if (target?.closest?.('.ap-inspector'))
    return
  emit('close')
}

function onResize(): void {
  if (props.open)
    emit('close')
}

onMounted(() => {
  document.addEventListener('keydown', onKeydown)
  document.addEventListener('click', onDocClick)
  window.addEventListener('scroll', onAnyScroll, true)
  window.addEventListener('resize', onResize)
})
onBeforeUnmount(() => {
  document.removeEventListener('keydown', onKeydown)
  document.removeEventListener('click', onDocClick)
  window.removeEventListener('scroll', onAnyScroll, true)
  window.removeEventListener('resize', onResize)
})
</script>

<template>
  <Teleport to="body">
    <Transition name="ap-pop">
      <div
        v-if="open && account"
        :key="account.uid"
        class="ap-inspector"
        :class="{ 'is-above': placeAbove }"
        :style="anchorStyle"
        role="menu"
        aria-label="更多操作"
        @click.stop
      >
        <div v-if="hasPrimaryItems" class="ap-menu">
          <button
            v-if="hasPolicySettings"
            class="ap-menu-item"
            type="button"
            role="menuitem"
            :disabled="busy"
            @click="openPolicy"
          >
            <SlidersHorizontal :size="13" />
            <span>调度与策略…</span>
          </button>

          <button
            v-if="checkinSpec"
            class="ap-menu-item"
            type="button"
            role="menuitem"
            :disabled="busy"
            @click="trigger(checkinSpec)"
          >
            <CheckCircle2 :size="13" />
            <span>执行签到</span>
          </button>

          <button
            v-if="credentialRefreshSpec"
            class="ap-menu-item"
            type="button"
            role="menuitem"
            :disabled="busy"
            @click="trigger(credentialRefreshSpec)"
          >
            <KeyRound :size="13" />
            <span>刷新凭证</span>
          </button>

          <button
            v-if="clearSpec"
            class="ap-menu-item is-warn"
            type="button"
            role="menuitem"
            :disabled="busy"
            @click="trigger(clearSpec)"
          >
            <RotateCcw :size="13" />
            <span>清除冷却</span>
          </button>

          <button
            v-if="canExportJson"
            class="ap-menu-item"
            type="button"
            role="menuitem"
            :disabled="busy"
            @click="exportAccountJson"
          >
            <Download :size="13" />
            <span>导出 JSON</span>
          </button>
        </div>

        <div v-if="hasPrimaryItems && deleteSpec" class="ap-menu-sep" role="separator" />

        <div v-if="deleteSpec" class="ap-menu">
          <button
            class="ap-menu-item is-danger"
            type="button"
            role="menuitem"
            :disabled="busy"
            @click="trigger(deleteSpec)"
          >
            <Trash2 :size="13" />
            <span>删除账号</span>
          </button>
        </div>
      </div>
    </Transition>
  </Teleport>
</template>

<style scoped src="./row-inspector.css"></style>
