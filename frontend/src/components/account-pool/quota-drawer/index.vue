<script setup lang="ts">
import type { ActionSpec } from '@/features/accounts/actions'
import type { ChannelAdapter } from '@/features/accounts/adapters/base'
import type { NormalizedAccount } from '@/features/accounts/types'
import NumberFlow from '@number-flow/vue'
import { useMutation, useQuery, useQueryClient } from '@tanstack/vue-query'
import {
  AlertTriangle,
  Check,
  Copy,
  RefreshCw,
  X,
} from 'lucide-vue-next'
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { toast } from 'vue-sonner'
import { fetchAccountCreditsDetail, fetchAccountsCredits } from '@/api/channels/pool'
import { queryKeys } from '@/api/queryKeys'
import StatusBadge from '@/components/account-pool/status-badge/index.vue'
import Sheet from '@/components/ui/sheet/index.vue'
import {
  accountDisplay,
  cooldownItems,
  credentialExpiry,
  quotaExpiry,
  shortTime,
  shortUid,
  usageMeta,
} from '@/features/accounts/shared/display'
import { formatCredits, formatDateTime, toMillis } from '@/lib/format'

const props = defineProps<{
  open: boolean
  account: NormalizedAccount | null
  adapter: ChannelAdapter | null
  busy?: boolean
}>()

const emit = defineEmits<{
  'update:open': [value: boolean]
  'runAction': [spec: ActionSpec, account: NormalizedAccount]
}>()

const CREDIT_FLOW_FORMAT = { minimumFractionDigits: 2, maximumFractionDigits: 2 } as const

const queryClient = useQueryClient()
const uidCopied = ref(false)
/** 关闭滑出动画期间保留最后一个账号快照，避免父级立刻置空导致内容瞬间消失。 */
const lastAccount = ref<NormalizedAccount | null>(null)
watch(() => props.account, (next) => {
  if (next !== null)
    lastAccount.value = next
}, { immediate: true })
const displayAccount = computed(() => props.account ?? lastAccount.value)

let uidCopyTimer: ReturnType<typeof setTimeout> | null = null

const isWorkbuddy = computed(() =>
  displayAccount.value?.channel === 'workbuddy-cn' || displayAccount.value?.channel === 'workbuddy-intl',
)
const isApiKey = computed(() => displayAccount.value?.extra?.apiKey === true)

const displayMeta = computed(() => (displayAccount.value !== null
  ? accountDisplay(displayAccount.value)
  : null))

const avatarSurfaceClass = computed(() => {
  const status = displayAccount.value?.status
  if (status === 'disabled')
    return 'bg-[var(--bg-sunken)] text-[var(--text-muted)] border-[var(--border-default)]'
  if (status === 'expired' || status === 'error')
    return 'bg-rose-500/10 text-rose-700 border-rose-500/20 dark:text-rose-300'
  if (status === 'cooling' || status === 'exhausted')
    return 'bg-amber-500/10 text-amber-700 border-amber-500/20 dark:text-amber-300'
  return 'bg-[var(--bg-active-pill)] text-[var(--text-strong)] border-[var(--border-default)]'
})

const quotaUnitText = computed(() => (displayAccount.value?.quota.unit === 'points'
  ? '积分'
  : '额度'))
const quotaPercent = computed(() => {
  const quota = displayAccount.value?.quota
  if (quota === undefined || quota.remain === null || quota.limit === null || quota.limit <= 0)
    return null
  return Math.max(0, Math.min(100, Math.round((quota.remain / quota.limit) * 100)))
})
const showQuotaBar = computed(() => {
  const quota = displayAccount.value?.quota
  if (quota === undefined || quotaPercent.value === null)
    return false
  return quota.used !== null || quota.remain !== quota.limit
})
const usedPercent = computed(() => (quotaPercent.value !== null
  ? Math.max(0, 100 - quotaPercent.value)
  : null))
const quotaToneClass = computed(() => {
  if (quotaPercent.value === null)
    return 'bg-[var(--text-faint)]'
  if (quotaPercent.value <= 15)
    return 'bg-[var(--red)]'
  if (quotaPercent.value <= 35)
    return 'bg-[var(--amber)]'
  return 'bg-[var(--emerald)]'
})

const accountUsage = computed(() => (displayAccount.value !== null
  ? usageMeta(displayAccount.value)
  : { requests: null, tokens: null, cachePct: null }))

const expiryInfo = computed(() => (displayAccount.value !== null
  ? quotaExpiry(displayAccount.value)
  : { text: '—', tone: 'muted' as const }))

const expiryToneClass = computed(() => {
  if (expiryInfo.value.tone === 'danger')
    return 'font-medium text-[var(--red)]'
  if (expiryInfo.value.tone === 'warn')
    return 'font-medium text-[var(--amber)]'
  return 'text-[var(--text-primary)]'
})

const credentialText = computed(() => (displayAccount.value !== null
  ? credentialExpiry(displayAccount.value)
  : '—'))

const activeCooldowns = computed(() => (displayAccount.value !== null
  ? cooldownItems(displayAccount.value)
  : []))
const lastErrorText = computed(() => (displayAccount.value?.lastError ?? '').trim())
const diagnosticSignals = computed<string[]>(() => {
  const account = displayAccount.value
  if (account === null)
    return []
  const extra = account.extra ?? {}
  const signals: string[] = []
  const breakerFor = finiteAmount(extra.breakerFor)
  if (breakerFor !== null && breakerFor > 0)
    signals.push(`熔断中 · ${Math.max(1, Math.ceil(breakerFor / 60))} 分钟`)
  const degradeFor = finiteAmount(extra.degradeFor)
  if (degradeFor !== null && degradeFor > 0)
    signals.push(`降级中 · ${Math.max(1, Math.ceil(degradeFor / 60))} 分钟`)
  const errCount = finiteAmount(extra.errCount ?? extra.errorCount)
  if (errCount !== null && errCount > 0)
    signals.push(`连续异常 ${Math.round(errCount)} 次`)
  return signals
})
const hasDiagnostics = computed(() =>
  lastErrorText.value !== ''
  || activeCooldowns.value.length > 0
  || diagnosticSignals.value.length > 0
  || (displayAccount.value?.cooldownSeconds ?? 0) > 0,
)

const creditsDetailQuery = useQuery({
  queryKey: computed(() => queryKeys.accounts.creditsDetail(props.account?.uid ?? '')),
  queryFn: () => fetchAccountCreditsDetail(props.account!.uid, false),
  enabled: computed(() => props.open && isWorkbuddy.value && Boolean(props.account?.uid)),
  staleTime: 30_000,
})

const fetchCreditsMutation = useMutation({
  mutationFn: async (target: { uid: string, channel: NormalizedAccount['channel'] }) => {
    await fetchAccountsCredits({ uid: target.uid })
    return fetchAccountCreditsDetail(target.uid, true)
  },
  onSuccess: async (detail, target) => {
    queryClient.setQueryData(queryKeys.accounts.creditsDetail(target.uid), detail)
    await queryClient.invalidateQueries({
      queryKey: queryKeys.accounts.byChannel(target.channel),
    })
    if (detail.ok) {
      toast.success('已拉取最新积分明细')
    }
    else {
      toast.warning(detail.error !== ''
        ? detail.error
        : '拉取积分明细失败')
    }
  },
  onError: error => toast.error(error instanceof Error
    ? error.message
    : '拉取积分失败'),
})

interface PackageItem {
  name: string
  remain: number | null
  limit: number | null
  expireAt: number | null
}

interface PackageGroup {
  key: string
  name: string
  earliestExpireAt: number | null
  remain: number | null
  limit: number | null
  remainCount: number
  limitCount: number
  count: number
}

type Json = Record<string, unknown>

function finiteAmount(value: unknown): number | null {
  if (typeof value === 'number') {
    return Number.isFinite(value)
      ? value
      : null
  }
  if (typeof value === 'string' && value.trim() !== '') {
    const parsed = Number(value)
    return Number.isFinite(parsed)
      ? parsed
      : null
  }
  return null
}

function truthyFlag(value: unknown): boolean {
  return value === true || value === 1 || value === '1'
    || (typeof value === 'string' && value.trim().toLowerCase() === 'true')
}

function snapshotRawPackages(): PackageItem[] {
  const raw = displayAccount.value?.raw as Json | null | undefined
  const credits = raw?.credits
  if (credits === null || typeof credits !== 'object' || Array.isArray(credits))
    return []
  const list = (credits as Json).packages
  if (!Array.isArray(list))
    return []
  return list.flatMap((item, index): PackageItem[] => {
    if (item === null || typeof item !== 'object' || Array.isArray(item))
      return []
    const row = item as Json
    const name = typeof row.name === 'string' && row.name.trim() !== ''
      ? row.name.trim()
      : typeof row.title === 'string' && row.title.trim() !== ''
        ? row.title.trim()
        : `积分包 #${index + 1}`
    const expireRaw = truthyFlag(row.no_expiry)
      ? null
      : (row.expire_time ?? row.expire_at ?? row.expireAt ?? row.cycle_end_time ?? row.cycleEndTime)
    return [
      {
        name,
        remain: finiteAmount(row.remain ?? row.remaining),
        limit: finiteAmount(row.size ?? row.limit ?? row.total),
        expireAt: toMillis(expireRaw),
      },
    ]
  })
}

function mergePackageFields(primary: PackageItem[], fallback: PackageItem[]): PackageItem[] {
  return primary.map((pack, index) => {
    const raw = fallback[index]
    const samePack = raw !== undefined && raw.name.trim().toLowerCase() === pack.name.trim().toLowerCase()
    return {
      name: pack.name,
      remain: pack.remain ?? (samePack
        ? raw.remain
        : null),
      limit: pack.limit ?? (samePack
        ? raw.limit
        : null),
      expireAt: pack.expireAt ?? (samePack
        ? raw.expireAt
        : null),
    }
  })
}

const displayPackages = computed<PackageItem[]>(() => {
  const rawPackages = snapshotRawPackages()
  const normalizedPackages = (displayAccount.value?.packages ?? []).map(pack => ({
    name: pack.name,
    remain: pack.remain,
    limit: pack.limit,
    expireAt: pack.expireAt === null
      ? null
      : toMillis(pack.expireAt),
  }))
  const detail = creditsDetailQuery.data.value
  if (detail?.ok === true) {
    const fromDetail = detail.packages.map(pack => ({
      name: pack.name,
      remain: pack.remain,
      limit: pack.limit,
      expireAt: pack.expireAt === ''
        ? null
        : toMillis(pack.expireAt),
    }))
    return mergePackageFields(fromDetail, rawPackages.length > 0
      ? rawPackages
      : normalizedPackages)
  }
  if (normalizedPackages.length > 0)
    return mergePackageFields(normalizedPackages, rawPackages)
  return rawPackages
})

/** 按包名汇总构成，避免数十笔同类碎片包刷屏。 */
const packageGroups = computed<PackageGroup[]>(() => {
  const groups: PackageGroup[] = []
  const index = new Map<string, PackageGroup>()
  for (const pack of displayPackages.value) {
    const trimmedName = pack.name.trim()
    const name = trimmedName !== ''
      ? trimmedName
      : '未命名资源包'
    let group = index.get(name)
    if (group === undefined) {
      group = {
        key: name,
        name,
        earliestExpireAt: pack.expireAt,
        remain: null,
        limit: null,
        remainCount: 0,
        limitCount: 0,
        count: 0,
      }
      index.set(name, group)
      groups.push(group)
    }
    else if (pack.expireAt !== null && (group.earliestExpireAt === null || pack.expireAt < group.earliestExpireAt)) {
      group.earliestExpireAt = pack.expireAt
    }
    group.count += 1
    if (pack.remain !== null) {
      group.remain = (group.remain ?? 0) + pack.remain
      group.remainCount += 1
    }
    if (pack.limit !== null) {
      group.limit = (group.limit ?? 0) + pack.limit
      group.limitCount += 1
    }
  }
  return groups
})

function groupPercent(group: PackageGroup): number | null {
  if (group.remain === null || group.limit === null || group.limit <= 0)
    return null
  return Math.max(0, Math.min(100, Math.round((group.remain / group.limit) * 100)))
}

function barTone(percent: number | null): string {
  if (percent === null)
    return 'bg-[var(--text-faint)]'
  if (percent <= 15)
    return 'bg-[var(--red)]'
  if (percent <= 35)
    return 'bg-[var(--amber)]'
  return 'bg-[var(--emerald)]'
}

function formatGroupExpiry(group: PackageGroup): string {
  if (group.earliestExpireAt === null) {
    if (displayAccount.value?.channel === 'quwork' && group.name === '限时积分')
      return '限时额度 · 优先消耗'
    return '长期有效'
  }
  if (group.count > 1)
    return `最早 ${formatDateTime(group.earliestExpireAt, 'MM-DD')} 到期`
  return `${formatDateTime(group.earliestExpireAt, 'YYYY-MM-DD')} 到期`
}

const showCheckinRow = computed(() => {
  const account = displayAccount.value
  if (account === null || isApiKey.value)
    return false
  return account.checkedInToday !== null
})

const checkinStatusText = computed(() => {
  const account = displayAccount.value
  if (account === null)
    return ''
  const extra = account.extra ?? {}
  const streak = finiteAmount(extra.checkinStreak ?? extra.checkinDays)
  const reward = account.checkinCredits ?? finiteAmount(extra.checkinPoints ?? extra.checkinReward)
  if (account.checkedInToday === true) {
    const parts = ['已签到']
    if (reward !== null && reward > 0)
      parts.push(`+${formatCredits(reward)}`)
    if (streak !== null && streak > 0)
      parts.push(`连签 ${Math.round(streak)} 天`)
    return parts.join(' · ')
  }
  return '今日未签'
})

interface RuntimeFact {
  key: string
  label: string
  value: string
  mono?: boolean
}

const runtimeFacts = computed<RuntimeFact[]>(() => {
  const account = displayAccount.value
  if (account === null)
    return []
  const extra = account.extra ?? {}
  const facts: RuntimeFact[] = []

  if (isWorkbuddy.value) {
    const source = typeof extra.source === 'string'
      ? extra.source.trim().toLowerCase()
      : ''
    const loginMode = isApiKey.value
      ? 'API Key'
      : source === 'desktop'
        ? '桌面端导入'
        : source === 'oauth'
          ? 'OAuth 授权'
          : source !== ''
            ? source
            : ''
    if (loginMode !== '')
      facts.push({ key: 'login', label: '登录方式', value: loginMode })
    const dailyUsed = finiteAmount(extra.dailyTokensToday)
    const dailyLimit = finiteAmount(extra.dailyTokenLimit)
    if ((dailyLimit !== null && dailyLimit > 0) || (dailyUsed !== null && dailyUsed > 0)) {
      const usedStr = dailyUsed !== null
        ? Math.round(dailyUsed).toLocaleString('en-US')
        : '0'
      const val = dailyLimit !== null && dailyLimit > 0
        ? `${usedStr} / ${Math.round(dailyLimit).toLocaleString('en-US')}`
        : usedStr
      facts.push({
        key: 'daily-tokens',
        label: '今日 Token',
        value: val,
        mono: true,
      })
    }
  }
  else if (account.channel === 'codearts') {
    const active = finiteAmount(extra.activeConcurrent)
    const max = finiteAmount(extra.maxConcurrent)
    if (active !== null) {
      const val = max !== null && max > 0
        ? `${Math.round(active)} / ${Math.round(max)}`
        : `${Math.round(active)}`
      facts.push({
        key: 'concurrency',
        label: '实时并发',
        value: val,
        mono: true,
      })
    }
    const models = finiteAmount(extra.models)
    if (models !== null && models > 0) {
      facts.push({
        key: 'models',
        label: '可用模型',
        value: `${Math.round(models)} 个`,
        mono: true,
      })
    }
  }
  else if (account.channel === 'quwork') {
    const masked = typeof extra.apiKeyMasked === 'string'
      ? extra.apiKeyMasked.trim()
      : ''
    const hasToken = extra.hasAccessToken === true
    const credParts: string[] = []
    if (masked !== '')
      credParts.push(masked)
    if (extra.hasAccessToken !== undefined)
      credParts.push(hasToken ? '含 Access Token' : '仅 API Key')
    if (credParts.length > 0) {
      facts.push({
        key: 'cred',
        label: '凭证形态',
        value: credParts.join(' · '),
        mono: masked !== '',
      })
    }
    const active = finiteAmount(extra.activeConcurrent)
    const max = finiteAmount(extra.maxConcurrent)
    if (active !== null) {
      const val = max !== null && max > 0
        ? `${Math.round(active)} / ${Math.round(max)}`
        : `${Math.round(active)}`
      facts.push({
        key: 'concurrency',
        label: '实时并发',
        value: val,
        mono: true,
      })
    }
  }
  else if (account.channel === 'doubaowork') {
    const preview = typeof extra.cookiePreview === 'string'
      ? extra.cookiePreview.trim()
      : ''
    if (preview !== '') {
      facts.push({
        key: 'cookie',
        label: 'Cookie 凭证',
        value: preview,
        mono: true,
      })
    }
    else if (extra.hasCookie !== undefined) {
      facts.push({
        key: 'cookie',
        label: 'Cookie 凭证',
        value: extra.hasCookie === true
          ? '已配置'
          : '未配置',
      })
    }
    const deviceId = typeof extra.deviceId === 'string'
      ? extra.deviceId.trim()
      : ''
    if (deviceId !== '') {
      facts.push({
        key: 'device',
        label: '设备标识',
        value: shortUid(deviceId),
        mono: true,
      })
    }
    const active = finiteAmount(extra.activeConcurrent)
    if (active !== null) {
      facts.push({
        key: 'concurrency',
        label: '实时并发',
        value: `${Math.round(active)}`,
        mono: true,
      })
    }
    const quotaAt = finiteAmount(extra.quotaAt)
    if (quotaAt !== null && quotaAt > 0) {
      facts.push({
        key: 'synced',
        label: '额度同步',
        value: shortTime(quotaAt),
        mono: true,
      })
    }
  }
  else if (account.channel === 'trae') {
    const source = typeof extra.source === 'string'
      ? extra.source.trim().toLowerCase()
      : ''
    const sourceLabel = source === 'oauth'
      ? 'OAuth 授权'
      : source === 'local' || source === 'desktop'
        ? '本地导入'
        : source === 'manual' || source === 'token'
          ? '手动 Token'
          : source
    const parts = [
      sourceLabel,
      extra.hasRefreshToken === true
        ? '可自动续期'
        : '',
    ].filter(Boolean)
    if (parts.length > 0) {
      facts.push({
        key: 'source',
        label: '登录来源',
        value: parts.join(' · '),
      })
    }
    const inFlight = finiteAmount(extra.inFlight)
    if (inFlight !== null) {
      facts.push({
        key: 'concurrency',
        label: '实时并发',
        value: `${Math.round(inFlight)}`,
        mono: true,
      })
    }
    const checkedAt = finiteAmount(extra.quotaCheckedAt)
    if (checkedAt !== null && checkedAt > 0) {
      facts.push({
        key: 'synced',
        label: '额度同步',
        value: shortTime(checkedAt),
        mono: true,
      })
    }
  }

  return facts
})

const hasRuntimeSection = computed(() => showCheckinRow.value || runtimeFacts.value.length > 0)

const creditsRefreshAction = computed<ActionSpec | null>(() =>
  (props.adapter?.actions ?? []).find(spec => spec.id === 'credits-refresh') ?? null,
)

const creditsRefreshing = computed(() => (isWorkbuddy.value
  ? fetchCreditsMutation.isPending.value
  : Boolean(props.busy)))

function refreshCredits(): void {
  const account = props.account
  if (account === null || creditsRefreshing.value || props.busy === true)
    return
  if (isWorkbuddy.value) {
    fetchCreditsMutation.mutate({ uid: account.uid, channel: account.channel })
    return
  }
  const spec = creditsRefreshAction.value
  if (spec !== null)
    emit('runAction', spec, account)
}

watch(() => props.account?.uid, () => {
  uidCopied.value = false
}, { immediate: true })

onBeforeUnmount(() => {
  if (uidCopyTimer !== null) {
    clearTimeout(uidCopyTimer)
    uidCopyTimer = null
  }
})

async function copyUid(): Promise<void> {
  const uid = props.account?.uid
  if (uid === undefined || uid === '')
    return
  try {
    await navigator.clipboard.writeText(uid)
    uidCopied.value = true
    toast.success('已复制账号 UID')
    if (uidCopyTimer !== null)
      clearTimeout(uidCopyTimer)
    uidCopyTimer = setTimeout(() => {
      uidCopied.value = false
      uidCopyTimer = null
    }, 1500)
  }
  catch {
    toast.error('复制失败，请手动复制')
  }
}

function onOpenChange(next: boolean): void {
  if (!next)
    emit('update:open', false)
}
</script>

<template>
  <Sheet
    :open="open"
    :title="displayAccount ? `账号概览 · ${displayAccount.label}` : '账号概览'"
    :description="displayAccount ? `${adapter?.label ?? displayAccount.channel} · ${displayAccount.uid}` : ''"
    width-class="max-w-[500px]"
    flush
    @update:open="onOpenChange"
  >
    <div v-if="displayAccount && displayMeta" class="flex min-h-0 flex-1 flex-col bg-[var(--bg-surface)] text-[13px]">
      <!-- 顶部身份栏（纯只读概览检查器，无 Tab 无底栏） -->
      <header class="shrink-0 border-b border-[var(--border-subtle)] px-6 py-5">
        <div class="flex items-start gap-3">
          <div
            class="flex size-9 shrink-0 items-center justify-center rounded-[8px] border text-xs font-semibold tracking-tight"
            :class="avatarSurfaceClass"
            aria-hidden="true"
          >
            {{ displayMeta.avatar }}
          </div>

          <div class="min-w-0 flex-1">
            <div class="flex flex-wrap items-center gap-1.5" data-testid="account-status">
              <h2 class="truncate text-[15px] font-semibold leading-tight tracking-tight text-[var(--text-strong)]" :title="displayMeta.fullTitle">
                {{ displayMeta.title }}
              </h2>
              <span
                v-if="displayAccount.note && !displayMeta.notePromoted"
                class="max-w-[140px] truncate rounded-[4px] bg-[var(--bg-badge)] px-1.5 py-0.5 text-[11px] font-medium text-[var(--text-secondary)]"
                :title="displayAccount.note"
              >
                {{ displayAccount.note }}
              </span>
              <StatusBadge :account="displayAccount" />
            </div>

            <div class="mt-1 flex items-center gap-1.5 text-[11px] text-[var(--text-faint)]">
              <span class="shrink-0 text-[var(--text-muted)]">{{ adapter?.label ?? displayAccount.channel }}</span>
              <span aria-hidden="true">·</span>
              <span class="shrink-0">{{ displayMeta.planText }}</span>
              <span aria-hidden="true">·</span>
              <button
                type="button"
                class="inline-flex min-w-0 items-center gap-1 rounded px-1 py-0.5 font-mono transition-colors hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]"
                title="点击复制完整 UID"
                @click="copyUid"
              >
                <span class="truncate">{{ displayAccount.uid }}</span>
                <Check v-if="uidCopied" class="size-3 shrink-0 text-[var(--emerald)]" aria-hidden="true" />
                <Copy v-else class="size-3 shrink-0 opacity-70" aria-hidden="true" />
              </button>
            </div>
          </div>

          <button
            type="button"
            class="mp-btn is-ghost is-icon -mr-1.5 -mt-0.5 shrink-0"
            aria-label="关闭"
            @click="emit('update:open', false)"
          >
            <X class="size-4" aria-hidden="true" />
          </button>
        </div>
      </header>

      <!-- 纯白单面滚动主体：概览、诊断、资源包、运行摘要 -->
      <div class="mp-scroll min-h-0 flex-1 overflow-y-auto">
        <div class="divide-y divide-[var(--border-subtle)]">
          <!-- 额度主区块 -->
          <section class="px-6 py-5" data-testid="quota-summary">
            <div class="flex items-start justify-between gap-3">
              <div class="min-w-0">
                <div class="text-[11px] font-medium text-[var(--text-muted)]">
                  剩余{{ quotaUnitText }}
                </div>
                <div class="mt-1.5 flex items-baseline gap-1.5 tabular-nums">
                  <span class="text-[28px] font-semibold leading-none tracking-tight text-[var(--text-strong)]">
                    {{ formatCredits(displayAccount.quota.remain) }}
                  </span>
                  <span class="mp-mono text-xs text-[var(--text-faint)]">
                    / {{ displayAccount.quota.limit === null ? '不限' : formatCredits(displayAccount.quota.limit) }}
                  </span>
                </div>
              </div>

              <button
                v-if="isWorkbuddy || creditsRefreshAction"
                type="button"
                class="mp-btn is-sm shrink-0"
                :disabled="creditsRefreshing || busy"
                @click="refreshCredits"
              >
                <RefreshCw class="size-3" :class="{ 'mp-spin': creditsRefreshing }" aria-hidden="true" />
                <span>{{ creditsRefreshing ? '刷新中' : '刷新积分' }}</span>
              </button>
            </div>

            <div v-if="showQuotaBar && quotaPercent !== null" class="mt-3.5 flex items-center gap-2.5">
              <div
                class="h-1.5 min-w-0 flex-1 overflow-hidden rounded-full bg-[var(--bg-sunken)]"
                role="progressbar"
                aria-label="剩余额度占比"
                :aria-valuenow="quotaPercent"
                aria-valuemin="0"
                aria-valuemax="100"
              >
                <div
                  class="h-full rounded-full transition-all duration-300"
                  :class="quotaToneClass"
                  :style="{ width: `${quotaPercent}%` }"
                />
              </div>
              <span class="mp-mono shrink-0 text-[11px] font-medium text-[var(--text-secondary)]">
                {{ quotaPercent }}%
              </span>
            </div>

            <div
              v-if="displayAccount.quota.used !== null || accountUsage.requests !== null || displayAccount.daysRemaining !== null || displayAccount.expiresAt !== null"
              class="mt-3.5 flex flex-wrap items-center gap-x-5 gap-y-1 text-xs text-[var(--text-muted)]"
            >
              <span v-if="displayAccount.quota.used !== null" class="inline-flex items-baseline gap-1">
                <span>已用</span>
                <NumberFlow :value="displayAccount.quota.used" :format="CREDIT_FLOW_FORMAT" class="mp-mono font-medium text-[var(--text-primary)]" />
                <span v-if="usedPercent !== null" class="mp-mono text-[11px] text-[var(--text-faint)]">({{ usedPercent }}%)</span>
              </span>
              <span v-else-if="accountUsage.requests !== null" class="inline-flex items-baseline gap-1">
                <span>今日请求</span>
                <span class="mp-mono font-medium text-[var(--text-primary)]">{{ accountUsage.requests }}</span>
              </span>

              <span v-if="displayAccount.daysRemaining !== null" class="inline-flex items-baseline gap-1">
                <span>有效期</span>
                <span :class="expiryToneClass">{{ expiryInfo.text }}</span>
              </span>

              <span v-if="displayAccount.expiresAt !== null" class="inline-flex items-baseline gap-1">
                <span>凭证</span>
                <span class="text-[var(--text-primary)]">{{ credentialText }}</span>
              </span>
            </div>

            <p
              v-if="isWorkbuddy && creditsDetailQuery.data.value && !creditsDetailQuery.data.value.ok && creditsDetailQuery.data.value.error"
              class="mt-2.5 text-xs text-[var(--red)]"
            >
              {{ creditsDetailQuery.data.value.error }}
            </p>
          </section>

          <!-- 运行诊断（仅异常/冷却/熔断/降级时浮现） -->
          <section
            v-if="hasDiagnostics"
            class="bg-amber-500/[0.06] px-6 py-4"
            data-testid="account-diagnostics"
          >
            <div class="flex items-center justify-between gap-2">
              <span class="inline-flex items-center gap-1.5 text-[11px] font-semibold text-amber-800 dark:text-amber-300">
                <AlertTriangle class="size-3.5 text-amber-600 dark:text-amber-400" aria-hidden="true" />
                <span>运行诊断</span>
              </span>
              <span v-if="activeCooldowns.length > 0" class="mp-mono text-[11px] text-amber-700 dark:text-amber-300">
                {{ activeCooldowns.length }} 个模型冷却中
              </span>
            </div>
            <p v-if="lastErrorText" class="mt-2 break-all font-mono text-[11px] leading-relaxed text-[var(--text-secondary)]">
              {{ lastErrorText }}
            </p>
            <div v-if="diagnosticSignals.length > 0 || activeCooldowns.length > 0" class="mt-2 flex flex-wrap gap-1.5">
              <span
                v-for="signal in diagnosticSignals"
                :key="signal"
                class="inline-flex items-center rounded-[5px] border border-amber-500/25 bg-amber-500/10 px-2 py-0.5 font-mono text-[11px] text-amber-800 dark:text-amber-200"
              >
                {{ signal }}
              </span>
              <span
                v-for="item in activeCooldowns"
                :key="item.model"
                class="inline-flex items-center gap-1 rounded-[5px] border border-amber-500/25 bg-amber-500/10 px-2 py-0.5 font-mono text-[11px] text-amber-800 dark:text-amber-200"
              >
                <span>{{ item.model }}</span>
                <span class="opacity-60">·</span>
                <span>{{ item.text }}</span>
              </span>
            </div>
          </section>

          <!-- 资源包 -->
          <section v-if="packageGroups.length > 0" class="px-6 py-5" data-testid="quota-packages">
            <div class="flex items-baseline justify-between gap-2">
              <h3 class="text-[11px] font-medium text-[var(--text-muted)]">
                资源包
              </h3>
              <span class="mp-mono text-[11px] text-[var(--text-faint)]">
                {{ packageGroups.length }} 类 · {{ displayPackages.length }} 笔
              </span>
            </div>

            <ul class="mt-3.5 space-y-3.5" aria-label="积分资源包">
              <li
                v-for="group in packageGroups"
                :key="group.key"
                class="flex items-center justify-between gap-4"
              >
                <div class="min-w-0 flex-1">
                  <div class="flex items-center gap-1.5">
                    <span class="truncate text-[13px] font-medium text-[var(--text-primary)]" :title="group.name">
                      {{ group.name }}
                    </span>
                    <span
                      v-if="group.count > 1"
                      class="mp-mono shrink-0 rounded bg-[var(--bg-sunken)] px-1.5 py-px text-[10px] font-medium text-[var(--text-muted)]"
                    >
                      {{ group.count }} 笔
                    </span>
                  </div>
                  <div class="mt-0.5 text-[11px] text-[var(--text-faint)]">
                    {{ formatGroupExpiry(group) }}
                  </div>
                </div>

                <div class="flex shrink-0 flex-col items-end gap-1.5">
                  <div class="mp-mono whitespace-nowrap text-xs">
                    <span class="font-medium text-[var(--text-strong)]">
                      <template v-if="group.remainCount > 0">
                        <template v-if="group.remainCount < group.count">≥ </template><NumberFlow :value="group.remain ?? 0" :format="CREDIT_FLOW_FORMAT" />
                      </template>
                      <template v-else>—</template>
                    </span>
                    <span v-if="group.limitCount > 0" class="text-[var(--text-faint)]">
                      / <template v-if="group.limitCount < group.count">≥ </template>{{ formatCredits(group.limit) }}
                    </span>
                  </div>
                  <div
                    v-if="groupPercent(group) !== null"
                    class="h-1 w-20 overflow-hidden rounded-full bg-[var(--bg-sunken)]"
                  >
                    <div
                      class="h-full rounded-full"
                      :class="barTone(groupPercent(group))"
                      :style="{ width: `${groupPercent(group)}%` }"
                    />
                  </div>
                </div>
              </li>
            </ul>
          </section>

          <!-- 运行与凭证摘要（按渠道展示关键状态，零多余卡片） -->
          <section v-if="hasRuntimeSection" class="px-6 py-4" data-testid="account-runtime">
            <dl class="divide-y divide-[var(--border-subtle)]">
              <div v-if="showCheckinRow" class="flex items-center justify-between gap-4 py-2.5 first:pt-0 last:pb-0">
                <dt class="shrink-0 text-xs text-[var(--text-muted)]">
                  今日签到
                </dt>
                <dd
                  class="min-w-0 truncate text-right text-xs font-medium"
                  :class="displayAccount.checkedInToday === true ? 'text-[var(--emerald)]' : 'text-[var(--text-secondary)]'"
                >
                  {{ checkinStatusText }}
                </dd>
              </div>

              <div
                v-for="fact in runtimeFacts"
                :key="fact.key"
                class="flex items-center justify-between gap-4 py-2.5 first:pt-0 last:pb-0"
              >
                <dt class="shrink-0 text-xs text-[var(--text-muted)]">
                  {{ fact.label }}
                </dt>
                <dd
                  class="min-w-0 truncate text-right text-xs text-[var(--text-primary)]"
                  :class="{ 'mp-mono': fact.mono }"
                  :title="fact.value"
                >
                  {{ fact.value }}
                </dd>
              </div>
            </dl>
          </section>
        </div>
      </div>
    </div>
  </Sheet>
</template>
