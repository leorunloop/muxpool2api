<script setup lang="ts">
import type { AccountTestResult } from '@/composables/useAccountTestRunner'
import type { ActionSpec } from '@/features/accounts/actions'
import type { ChannelAdapter } from '@/features/accounts/adapters/base'
import type { AccountDisplayMeta } from '@/features/accounts/shared/display'
import type { NormalizedAccount } from '@/features/accounts/types'
import { Info } from 'lucide-vue-next'
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import RowInspector from '@/components/account-pool/row-inspector/index.vue'
import DataTable from '@/components/common/data-table/index.vue'
import { formatTestLatency, testResultKey } from '@/composables/useAccountTestRunner'
import {
  accountDisplay,
  avatarTone,
  checkinMeta,
  cooldownItems,
  disabledModelCount,
  expirySub,
  identityOf,
  proxyLabel,
  quotaExpiry,
  quotaLimit,
  shortTime,
  statusMeta,
  sublineScheduler,
  usageMeta,
  weightOf,
} from '@/features/accounts/shared/display'
import { formatCredits, formatNumber } from '@/lib/format'
import AccountTableHead from './account-table-head.vue'
import AccountTableOps from './account-table-ops.vue'

const props = defineProps<{
  accounts: NormalizedAccount[]
  adapter: ChannelAdapter
  selected: string[]
  pending: ReadonlySet<string>
  mode: 'list' | 'disabled' | 'logs'
  testResults?: Record<string, AccountTestResult>
}>()

const emit = defineEmits<{
  'update:selected': [value: string[]]
  'runAction': [spec: ActionSpec, account: NormalizedAccount]
  'save': [endpoint: string, body: Record<string, unknown>, label: string]
  'openDrawer': [account: NormalizedAccount]
  'openPolicy': [account: NormalizedAccount]
  'openCheckin': [account: NormalizedAccount]
}>()

type SortKey = 'account' | 'status' | 'quota' | 'usage' | 'expiry'

const sortKey = ref<SortKey>('account')
const sortAsc = ref(true)
const inspectUid = ref<string | null>(null)
const inspectorPos = ref<Record<string, string>>({})
const inspectorAbove = ref(false)
const coolUid = ref<string | null>(null)
const coolPos = ref<Record<string, string>>({})
let coolTimer: ReturnType<typeof setTimeout> | null = null
const testTipUid = ref<string | null>(null)
const testTipPos = ref<Record<string, string>>({})
let testTipTimer: ReturnType<typeof setTimeout> | null = null

/** 长期有效排最后：升序时「快到期」在前，避免 null 混进最紧急位置。 */
function expiryRank(account: NormalizedAccount): number {
  const days = account.daysRemaining
  if (days === null || days === undefined)
    return Number.POSITIVE_INFINITY
  return days
}

const rows = computed<NormalizedAccount[]>(() => {
  const base = props.accounts
  if (props.mode === 'disabled') {
    return base.filter(account => account.status === 'disabled'
      || (account.cooldownSeconds ?? 0) > 0
      || cooldownItems(account).length > 0)
  }
  if (props.mode === 'logs') {
    return base
      .filter(account => account.checkedInToday !== null || Boolean(account.extra.checkinDate) || Boolean(account.extra.lastCheckin))
      .sort((a, b) => String(b.extra.lastCheckin ?? '').localeCompare(String(a.extra.lastCheckin ?? '')))
  }
  const list = [...base]
  const factor = sortAsc.value
    ? 1
    : -1
  list.sort((a, b) => {
    if (sortKey.value === 'quota')
      return ((a.quota.remain ?? 0) - (b.quota.remain ?? 0)) * factor
    if (sortKey.value === 'status')
      return a.status.localeCompare(b.status) * factor
    if (sortKey.value === 'usage')
      return ((usageMeta(a).requests ?? 0) - (usageMeta(b).requests ?? 0)) * factor
    if (sortKey.value === 'expiry')
      return (expiryRank(a) - expiryRank(b)) * factor
    return accountDisplay(a).title.localeCompare(accountDisplay(b).title, 'zh-Hans-CN') * factor
  })
  return list
})

const displayByUid = computed(() => {
  const counts = new Map<string, number>()
  const base = new Map<string, AccountDisplayMeta>()
  for (const row of rows.value) {
    const meta = accountDisplay(row)
    base.set(row.uid, meta)
    counts.set(meta.title, (counts.get(meta.title) ?? 0) + 1)
  }
  const result = new Map<string, AccountDisplayMeta>()
  for (const row of rows.value) {
    const meta = base.get(row.uid)!
    const dup = (counts.get(meta.title) ?? 0) > 1
    result.set(row.uid, dup
      ? accountDisplay(row, { duplicateLabel: true })
      : meta)
  }
  return result
})

function displayOf(account: NormalizedAccount): AccountDisplayMeta {
  return displayByUid.value.get(account.uid) ?? accountDisplay(account)
}

const inspectedEntry = computed(() => {
  if (inspectUid.value === null)
    return null
  const index = rows.value.findIndex(item => item.uid === inspectUid.value)
  if (index < 0)
    return null
  return { account: rows.value[index]!, index }
})

const activeTestTip = computed(() => {
  if (testTipUid.value === null)
    return null
  const account = rows.value.find(item => item.uid === testTipUid.value)
  if (!account)
    return null
  const result = testResultOf(account)
  if (!result || result.ok)
    return null
  return { account, result }
})

function toggleSort(key: SortKey): void {
  if (sortKey.value === key) {
    sortAsc.value = !sortAsc.value
  }
  else {
    sortKey.value = key
    sortAsc.value = true
  }
}

const selectedSet = computed(() => new Set(props.selected))
const allChecked = computed(() => rows.value.length > 0 && rows.value.every(row => selectedSet.value.has(row.uid)))
const someChecked = computed(() => rows.value.some(row => selectedSet.value.has(row.uid)) && !allChecked.value)

function toggleAll(): void {
  if (allChecked.value) {
    emit('update:selected', props.selected.filter(uid => !rows.value.some(row => row.uid === uid)))
    return
  }
  const merged = new Set(props.selected)
  for (const row of rows.value)
    merged.add(row.uid)
  emit('update:selected', [...merged])
}

function toggleRow(uid: string): void {
  if (selectedSet.value.has(uid))
    emit('update:selected', props.selected.filter(item => item !== uid))
  else
    emit('update:selected', [...props.selected, uid])
}

function action(id: string): ActionSpec | undefined {
  return props.adapter.actions.find(spec => spec.id === id)
}

function toggleSpec(account: NormalizedAccount): ActionSpec | undefined {
  return action(account.enabled ? 'disable' : 'enable')
}

const testSpec = computed(() => action('test'))
const refreshSpec = computed(() => action('credits-refresh'))

function busyFor(account: NormalizedAccount): boolean {
  const prefix = `${account.channel}:${account.uid}:`
  for (const key of props.pending) {
    if (key.startsWith(prefix))
      return true
  }
  return false
}

function onRowRun(spec: ActionSpec | undefined, account: NormalizedAccount) {
  run(spec, account)
}

function onRowInspect(account: NormalizedAccount, event: MouseEvent) {
  openInspector(account, event)
}

function refreshLabel(): string {
  return '刷新'
}

function run(spec: ActionSpec | undefined, account: NormalizedAccount): void {
  if (!spec || busyFor(account))
    return
  emit('runAction', spec, account)
}

function editNote(account: NormalizedAccount): void {
  const field = props.adapter.editable?.note
  if (!field || busyFor(account))
    return
  // eslint-disable-next-line no-alert
  const next = window.prompt(`编辑 ${account.label} 的备注`, account.note ?? '')
  if (next === null)
    return
  const trimmed = next.trim()
  if (trimmed === (account.note ?? ''))
    return
  emit('save', field.endpoint, field.buildBody(account, trimmed), '备注')
}

function openInspector(account: NormalizedAccount, event?: MouseEvent): void {
  if (inspectUid.value === account.uid) {
    inspectUid.value = null
    return
  }
  const target = event?.currentTarget as HTMLElement | null
  if (target && typeof target.getBoundingClientRect === 'function') {
    const rect = target.getBoundingClientRect()
    const popW = 192
    const estH = 210
    const left = Math.max(12, Math.min(window.innerWidth - popW - 12, rect.right - popW))
    const fitsBelow = rect.bottom + 6 + estH <= window.innerHeight - 12
    inspectorAbove.value = !fitsBelow
    inspectorPos.value = fitsBelow
      ? { top: `${rect.bottom + 6}px`, left: `${left}px` }
      : { bottom: `${Math.max(12, window.innerHeight - rect.top + 6)}px`, left: `${left}px` }
  }
  else {
    inspectorPos.value = {}
  }
  inspectUid.value = account.uid
}

function closeInspector(): void {
  inspectUid.value = null
}

function showCoolCard(uid: string, event: MouseEvent | FocusEvent): void {
  if (coolTimer) {
    clearTimeout(coolTimer)
    coolTimer = null
  }
  const target = event.currentTarget as HTMLElement | null
  if (target && typeof target.getBoundingClientRect === 'function') {
    const rect = target.getBoundingClientRect()
    const left = Math.max(12, Math.min(window.innerWidth - 280, rect.left - 8))
    const top = Math.min(window.innerHeight - 160, rect.bottom + 6)
    coolPos.value = { top: `${top}px`, left: `${left}px` }
  }
  coolUid.value = uid
}

function keepCoolCard(): void {
  if (coolTimer) {
    clearTimeout(coolTimer)
    coolTimer = null
  }
}

function hideCoolCard(): void {
  coolTimer = setTimeout(() => {
    coolUid.value = null
  }, 120)
}

function showTestCard(uid: string, event: MouseEvent | FocusEvent): void {
  if (testTipTimer) {
    clearTimeout(testTipTimer)
    testTipTimer = null
  }
  const target = event.currentTarget as HTMLElement | null
  if (target && typeof target.getBoundingClientRect === 'function') {
    const rect = target.getBoundingClientRect()
    const cardW = 340
    const estH = 230
    const left = Math.max(12, Math.min(window.innerWidth - cardW - 12, rect.left - 6))
    const fitsBelow = rect.bottom + 6 + estH <= window.innerHeight - 12
    testTipPos.value = fitsBelow
      ? { top: `${rect.bottom + 6}px`, left: `${left}px` }
      : { bottom: `${Math.max(12, window.innerHeight - rect.top + 6)}px`, left: `${left}px` }
  }
  testTipUid.value = uid
}

function keepTestCard(): void {
  if (testTipTimer) {
    clearTimeout(testTipTimer)
    testTipTimer = null
  }
}

function hideTestCard(): void {
  testTipTimer = setTimeout(() => {
    testTipUid.value = null
  }, 160)
}

function onAnyScroll(event: Event): void {
  if (testTipUid.value === null)
    return
  const target = event.target as HTMLElement | null
  if (target?.closest?.('.ap-test-card'))
    return
  testTipUid.value = null
}

watch(() => [props.adapter.id, props.mode], () => {
  inspectUid.value = null
})

onMounted(() => {
  window.addEventListener('scroll', onAnyScroll, true)
})

onBeforeUnmount(() => {
  window.removeEventListener('scroll', onAnyScroll, true)
  if (coolTimer) {
    clearTimeout(coolTimer)
    coolTimer = null
  }
  if (testTipTimer) {
    clearTimeout(testTipTimer)
    testTipTimer = null
  }
})

function onRowClick(event: MouseEvent, account: NormalizedAccount): void {
  const target = event.target as HTMLElement
  if (target.closest('button, a, input, select, label, .ap-cool-card, .ap-test-card, .ap-test-tag-wrap, .ap-inspector, .ap-note-tag'))
    return
  emit('openDrawer', account)
}

function quotaPct(account: NormalizedAccount): number {
  const { remain, limit } = account.quota
  if (!limit || limit <= 0)
    return 0
  return Math.max(0, Math.min(100, ((remain ?? 0) / limit) * 100))
}

function quotaTone(account: NormalizedAccount): string {
  const pct = quotaPct(account)
  if (pct <= 0)
    return 'red'
  if (pct < 25)
    return 'amber'
  return 'green'
}

function testResultOf(account: NormalizedAccount): AccountTestResult | undefined {
  return props.testResults?.[testResultKey(account.channel, account.uid)]
}

function testBadgeText(res: AccountTestResult): string {
  if (res.ok) {
    const lat = formatTestLatency(res.latencyMs)
    return lat
      ? `✓ ${lat}`
      : '✓ 通过'
  }
  return `✗ ${res.shortTag || '失败'}`
}

function testBadgeTitle(res: AccountTestResult): string {
  const parts: string[] = [
    res.ok ? '对话测试通过' : '对话测试失败',
  ]
  if (res.model)
    parts.push(res.model)
  const lat = formatTestLatency(res.latencyMs)
  if (lat)
    parts.push(lat)
  if (res.ok && res.reply)
    parts.push(`回复: ${res.reply}`)
  if (!res.ok && res.summary)
    parts.push(res.summary)
  return parts.join(' · ')
}
</script>

<template>
  <div class="ap-table-wrap">
    <DataTable
      class="ap-table-root"
      :class="`is-${mode}`"
      :min-width="1120"
      :empty="rows.length === 0"
      aria-label="账号列表"
    >
      <template #head>
        <AccountTableHead
          :mode="mode"
          :sort-key="sortKey"
          :sort-asc="sortAsc"
          :all-checked="allChecked"
          :some-checked="someChecked"
          @toggle-sort="toggleSort"
          @toggle-all="toggleAll"
        />
      </template>
      <template #empty>
        <slot name="empty">
          没有匹配的账号
        </slot>
      </template>
      <tr
        v-for="(account, index) in rows"
        :key="`${account.channel}-${account.uid}`"
        :class="{
          'row-selected': selectedSet.has(account.uid),
          'row-cool': (account.cooldownSeconds ?? 0) > 0 || cooldownItems(account).length > 0,
          'row-disabled': account.status === 'disabled',
          'row-expired': account.status === 'expired',
          'is-inspecting': inspectUid === account.uid,
        }"
        @click="onRowClick($event, account)"
      >
        <td class="ap-chk">
          <input
            type="checkbox"
            class="ap-check"
            :checked="selectedSet.has(account.uid)"
            :aria-label="`选择 ${account.label}`"
            @change="toggleRow(account.uid)"
          >
        </td>

        <td class="ap-account">
          <div class="ap-account-cell">
            <span class="ap-avatar" :data-tone="avatarTone(account, index)">{{ displayOf(account).avatar }}</span>
            <div class="ap-account-body">
              <div class="ap-account-main">
                <span class="ap-name" :title="displayOf(account).fullTitle">{{ displayOf(account).title }}</span>
                <button
                  v-if="account.note && !displayOf(account).notePromoted"
                  type="button"
                  class="ap-note-tag"
                  :title="`${account.note}（点击编辑）`"
                  @click.stop="editNote(account)"
                >
                  {{ account.note }}
                </button>
                <span v-if="disabledModelCount(account) > 0" class="ap-deny-tag">禁 {{ disabledModelCount(account) }} 模型</span>
                <span v-if="testResultOf(account)" class="ap-test-tag-wrap">
                  <span
                    v-if="testResultOf(account)!.ok"
                    class="ap-test-tag is-ok mp-mono"
                    :title="testBadgeTitle(testResultOf(account)!)"
                  >
                    {{ testBadgeText(testResultOf(account)!) }}
                  </span>
                  <button
                    v-else
                    type="button"
                    class="ap-test-tag is-fail mp-mono"
                    :aria-label="testBadgeTitle(testResultOf(account)!)"
                    @mouseenter="showTestCard(account.uid, $event)"
                    @focus="showTestCard(account.uid, $event)"
                    @mouseleave="hideTestCard"
                    @blur="hideTestCard"
                    @click.stop="showTestCard(account.uid, $event)"
                  >
                    {{ testBadgeText(testResultOf(account)!) }}
                  </button>
                </span>
              </div>
              <span
                class="ap-account-sub"
                :title="displayOf(account).fullTitle"
              >
                <span>{{ displayOf(account).planText }}</span>
                <span v-if="displayOf(account).identityTag" class="ap-account-id mp-mono">· {{ displayOf(account).identityTag }}</span>
              </span>
            </div>
          </div>
        </td>

        <template v-if="mode === 'list'">
          <td class="ap-status">
            <div class="ap-status-cell">
              <span class="ap-pill" :data-tone="statusMeta(account).tone">
                <i class="ap-pill-dot" />{{ statusMeta(account).label }}
              </span>
              <span v-if="cooldownItems(account).length > 0" class="ap-cool-wrap">
                <button
                  type="button"
                  class="ap-cool-trigger"
                  aria-label="查看模型冷却"
                  @mouseenter="showCoolCard(account.uid, $event)"
                  @focus="showCoolCard(account.uid, $event)"
                  @mouseleave="hideCoolCard"
                  @blur="hideCoolCard"
                >
                  <Info :size="13" />
                </button>
                <div
                  class="ap-cool-card"
                  :class="{ 'is-open': coolUid === account.uid }"
                  :style="coolPos"
                  role="tooltip"
                  @mouseenter="keepCoolCard"
                  @mouseleave="hideCoolCard"
                >
                  <div class="ap-cool-head">
                    <span>模型冷却（{{ cooldownItems(account).length }}）</span>
                    <button
                      v-if="action('clear-cooldown')"
                      type="button"
                      :disabled="busyFor(account)"
                      @click.stop="run(action('clear-cooldown'), account)"
                    >
                      清除冷却
                    </button>
                  </div>
                  <div class="ap-cool-list">
                    <div v-for="item in cooldownItems(account)" :key="item.model" class="ap-cool-item">
                      <span class="ap-cool-model mp-mono">{{ item.model }}</span>
                      <span class="ap-cool-time">{{ item.text }}</span>
                    </div>
                  </div>
                </div>
              </span>
            </div>
            <span v-if="statusMeta(account).sub" class="ap-subline">{{ statusMeta(account).sub }}</span>
          </td>

          <td class="ap-quota">
            <div class="ap-quota-main mp-mono">
              <strong>{{ formatCredits(account.quota.remain ?? 0) }}</strong>
              <span v-if="quotaLimit(account) !== null" class="ap-quota-limit">/ {{ formatCredits(quotaLimit(account)!) }}</span>
            </div>
            <div class="ap-quota-track">
              <i :data-tone="quotaTone(account)" :style="{ width: `${quotaPct(account)}%` }" />
            </div>
          </td>

          <td class="ap-expiry">
            <div class="ap-expiry-main" :data-tone="quotaExpiry(account).tone">
              {{ quotaExpiry(account).text }}
            </div>
            <span v-if="expirySub(account)" class="ap-subline">{{ expirySub(account) }}</span>
          </td>

          <td class="ap-checkin">
            <button type="button" class="ap-checkin-cell" :title="checkinMeta(account).tip" @click="emit('openCheckin', account)">
              <span class="ap-checkin-main">
                <span v-if="checkinMeta(account).main === 'checkin'" class="ap-act-ic">
                  <svg width="13" height="13" viewBox="0 0 16 16" fill="none">
                    <circle cx="8" cy="8" r="6.5" fill="color-mix(in srgb, var(--emerald) 16%, var(--bg-surface))" />
                    <path d="M5.2 8.2 7.1 10.1 10.9 6.1" stroke="var(--emerald)" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round" />
                  </svg>
                </span>
                <span v-else-if="checkinMeta(account).main === 'idle'" class="ap-act-ic">
                  <svg width="12" height="12" viewBox="0 0 16 16" fill="none">
                    <circle cx="8" cy="8" r="5.5" stroke="var(--dot-ring)" stroke-width="1.4" stroke-dasharray="2.4 2" />
                  </svg>
                </span>
                <span v-else class="ap-dash">—</span>
                <span
                  v-if="checkinMeta(account).main !== 'none'"
                  :class="checkinMeta(account).main === 'checkin' ? 'ap-checkin-ok' : 'ap-checkin-idle'"
                >
                  {{ checkinMeta(account).main === 'checkin' ? '已签到' : '未签到' }}
                </span>
              </span>
              <span v-if="checkinMeta(account).sub" class="ap-subline">{{ checkinMeta(account).sub }}</span>
            </button>
          </td>

          <td class="ap-usage">
            <div class="ap-usage-main mp-mono">
              <strong>{{ usageMeta(account).requests !== null ? formatNumber(usageMeta(account).requests ?? 0) : '—' }}</strong>
              <span v-if="usageMeta(account).requests !== null" class="ap-unit">次</span>
            </div>
            <span
              v-if="(usageMeta(account).tokens ?? 0) > 0 || usageMeta(account).cachePct !== null"
              class="ap-subline mp-mono"
            >
              <template v-if="(usageMeta(account).tokens ?? 0) > 0">
                {{ formatNumber(usageMeta(account).tokens ?? 0) }} tok
              </template>
              <template v-if="usageMeta(account).cachePct !== null">
                {{ (usageMeta(account).tokens ?? 0) > 0 ? ' · ' : '' }}{{ usageMeta(account).cachePct }}%
              </template>
            </span>
          </td>

          <td class="ap-sched">
            <div class="ap-sched-main">
              <span>{{ proxyLabel(account) }}</span>
              <span v-if="weightOf(account) > 1" class="ap-weight mp-mono">×{{ weightOf(account) }}</span>
            </div>
            <span class="ap-subline mp-mono">{{ sublineScheduler(account) }}</span>
          </td>
        </template>

        <template v-else-if="mode === 'disabled'">
          <td class="ap-status">
            <span class="ap-pill" :data-tone="statusMeta(account).tone"><i class="ap-pill-dot" />{{ statusMeta(account).label }}</span>
            <span class="ap-subline">{{ cooldownItems(account).length }} 个模型冷却</span>
          </td>
          <td class="ap-quota">
            <div class="ap-quota-main mp-mono">
              <strong>{{ formatCredits(account.quota.remain ?? 0) }}</strong>
              <span v-if="quotaLimit(account) !== null" class="ap-quota-limit">/ {{ formatCredits(quotaLimit(account)!) }}</span>
            </div>
            <div class="ap-quota-track">
              <i :data-tone="quotaTone(account)" :style="{ width: `${quotaPct(account)}%` }" />
            </div>
          </td>
          <td class="ap-expiry">
            <div class="ap-expiry-main" :data-tone="quotaExpiry(account).tone">
              {{ quotaExpiry(account).text }}
            </div>
            <span v-if="expirySub(account)" class="ap-subline">{{ expirySub(account) }}</span>
          </td>
          <td class="ap-sched">
            <div class="ap-sched-main">
              {{ proxyLabel(account) }}
            </div>
            <span class="ap-subline mp-mono">{{ sublineScheduler(account) }}</span>
          </td>
          <td class="ap-updated mp-mono">
            {{ shortTime(account.extra.updatedAt ?? account.extra.checkinDate) }}
          </td>
        </template>

        <template v-else>
          <td class="ap-checkin">
            <span class="ap-checkin-main">
              <span v-if="checkinMeta(account).main === 'checkin'" class="ap-act-ic">
                <svg width="13" height="13" viewBox="0 0 16 16" fill="none">
                  <circle cx="8" cy="8" r="6.5" fill="color-mix(in srgb, var(--emerald) 16%, var(--bg-surface))" />
                  <path d="M5.2 8.2 7.1 10.1 10.9 6.1" stroke="var(--emerald)" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round" />
                </svg>
              </span>
              <span v-else-if="checkinMeta(account).main === 'idle'" class="ap-act-ic">
                <svg width="12" height="12" viewBox="0 0 16 16" fill="none">
                  <circle cx="8" cy="8" r="5.5" stroke="var(--dot-ring)" stroke-width="1.4" stroke-dasharray="2.4 2" />
                </svg>
              </span>
              <span v-else class="ap-dash">—</span>
              <span :class="checkinMeta(account).main === 'checkin' ? 'ap-checkin-ok' : 'ap-checkin-idle'">
                {{ checkinMeta(account).main === 'checkin' ? '已签到' : checkinMeta(account).main === 'idle' ? '未签到' : '不适用' }}
              </span>
            </span>
          </td>
          <td class="ap-quota">
            <div class="ap-quota-main mp-mono">
              <strong>{{ formatCredits(account.checkinCredits ?? 0) }}</strong>
              <span class="ap-quota-limit">今日积分</span>
            </div>
          </td>
          <td class="ap-updated mp-mono">
            {{ shortTime(account.extra.lastCheckin ?? account.extra.checkinDate) }}
          </td>
          <td class="ap-sched mp-mono">
            {{ Number(account.extra.checkinStreak ?? 0) }} 天
          </td>
          <td class="ap-status">
            {{ identityOf(account) }}
          </td>
        </template>

        <td class="ap-ops-cell">
          <AccountTableOps
            :account="account"
            :toggle-spec="toggleSpec(account)"
            :test-spec="testSpec"
            :refresh-spec="refreshSpec"
            :refresh-label="refreshLabel()"
            :busy="busyFor(account)"
            :inspect-open="inspectUid === account.uid"
            :note-enabled="Boolean(adapter.editable?.note)"
            @run="onRowRun($event, account)"
            @edit-note="editNote(account)"
            @open-inspector="onRowInspect(account, $event)"
          />
        </td>
      </tr>
    </DataTable>

    <RowInspector
      :account="inspectedEntry?.account ?? null"
      :open="inspectedEntry !== null"
      :adapter="adapter"
      :actions="adapter.actions"
      :pending="pending"
      :place-above="inspectorAbove"
      :anchor-style="inspectorPos"
      @close="closeInspector"
      @run-action="(spec, target) => emit('runAction', spec, target)"
      @open-policy="emit('openPolicy', $event)"
    />

    <Teleport to="body">
      <div
        v-if="activeTestTip"
        class="ap-test-card"
        :style="testTipPos"
        role="tooltip"
        @mouseenter="keepTestCard"
        @mouseleave="hideTestCard"
      >
        <div class="ap-test-card-head">
          <span>对话测试失败</span>
          <button
            v-if="testSpec"
            type="button"
            :disabled="busyFor(activeTestTip.account)"
            @click.stop="testTipUid = null; run(testSpec, activeTestTip.account)"
          >
            重测
          </button>
        </div>
        <div v-if="activeTestTip.result.model || activeTestTip.result.latencyMs !== null" class="ap-test-card-meta mp-mono">
          <span v-if="activeTestTip.result.model">{{ activeTestTip.result.model }}</span>
          <span v-if="activeTestTip.result.latencyMs !== null">{{ formatTestLatency(activeTestTip.result.latencyMs) }}</span>
        </div>
        <p class="ap-test-card-summary">
          {{ activeTestTip.result.summary }}
        </p>
        <p
          v-if="activeTestTip.result.error && activeTestTip.result.error !== activeTestTip.result.summary"
          class="ap-test-card-raw mp-mono"
        >
          {{ activeTestTip.result.error }}
        </p>
      </div>
    </Teleport>
  </div>
</template>

<style scoped src="./account-table.css"></style>
