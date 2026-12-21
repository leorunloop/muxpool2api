<script setup lang="ts">
import type { RecentRow } from '@/features/overview/types'
import { Search } from 'lucide-vue-next'
import { computed, ref } from 'vue'
import DataTable from '@/components/common/data-table/index.vue'
import HoverTip from '@/components/common/hover-tip/index.vue'
import Select from '@/components/ui/select/index.vue'
import { RECENT_LIMITS } from '@/features/overview/useOverview'
import { formatDateTime } from '@/lib/format'

const props = defineProps<{
  rows: RecentRow[]
  total: number
  page: number
  totalPages: number
  limit: number
  realmLabel: string
  source: string
  accountNames?: Record<string, string>
  loading?: boolean
}>()

const emit = defineEmits<{
  'update:page': [value: number]
  'update:limit': [value: number]
}>()

const keyword = ref('')
const outcome = ref('')

function errorSummary(row: RecentRow): string {
  const parts: string[] = []
  if (row.status && row.status >= 400)
    parts.push(`HTTP ${row.status}`)
  if (row.message)
    parts.push(row.message)
  return parts.join(' · ')
}

const OUTCOMES = [
  { value: '', label: '全部结果' },
  { value: 'completed', label: '完成' },
  { value: 'failed', label: '失败' },
  { value: 'client_aborted', label: '客户端取消' },
  { value: 'upstream_aborted', label: '上游中断' },
] as const

const limitOptions = computed(() => RECENT_LIMITS.map(size => ({
  value: size,
  label: `${size} 条 / 页`,
})))

function text(value: unknown): string {
  return value === null || value === undefined || value === ''
    ? '—'
    : String(value)
}

const filteredRows = computed(() => {
  const key = keyword.value.trim().toLowerCase()
  const target = outcome.value.trim()
  return props.rows.filter((row) => {
    if (target && row.outcome !== target) {
      return false
    }
    if (!key) {
      return true
    }
    const account = row.account
      ? (props.accountNames?.[row.account] ?? row.account)
      : ''
    return [
      row.model,
      account,
      row.key_name,
      row.iso,
      row.message,
    ].some(value => (value ?? '').toString().toLowerCase().includes(key))
  })
})

const keyedRows = computed(() => {
  const seen = new Map<string, number>()
  return filteredRows.value.map((row) => {
    const base = `${row.at ?? row.iso ?? ''}|${row.model ?? ''}|${row.account ?? ''}|${row.total_tokens ?? ''}|${row.elapsed_ms ?? ''}`
    const seq = seen.get(base) ?? 0
    seen.set(base, seq + 1)
    return { row, key: `${base}#${seq}` }
  })
})

const hasFilters = computed(() => keyword.value.trim() !== '' || outcome.value !== '')

/** 本页汇总：翻 56 页看总量不现实，把判读需要的关键数字放在当页。 */
const pageStats = computed(() => {
  const list = filteredRows.value
  const latencies = list
    .map(row => finiteNum(row.elapsed_ms))
    .filter((value): value is number => value !== null)
  return {
    total: list.length,
    failed: list.filter(row => row.outcome === 'failed').length,
    avgLatency: latencies.length
      ? latencies.reduce((sum, value) => sum + value, 0) / latencies.length
      : null,
    credit: list.reduce((sum, row) => sum + (finiteNum(row.credit) ?? 0), 0),
  }
})

const pageItems = computed<Array<number | 'gap'>>(() => {
  const last = Math.max(1, props.totalPages)
  const current = Math.max(1, Math.min(props.page, last))
  const numbers = new Set([
    1,
    2,
    current - 1,
    current,
    current + 1,
    current + 2,
    last - 1,
    last,
  ])
  const ordered = [...numbers].filter(value => value >= 1 && value <= last).sort((a, b) => a - b)
  const items: Array<number | 'gap'> = []
  let previous = 0
  for (const number of ordered) {
    if (previous && number - previous > 1) {
      items.push('gap')
    }
    items.push(number)
    previous = number
  }
  return items
})
const pageSafe = computed(() => Math.max(1, Math.min(props.page, props.totalPages)))

function finiteNum(value: unknown): number | null {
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

function fmtCount(value: unknown, digits = 0): string {
  const parsed = finiteNum(value)
  if (parsed === null) {
    return ''
  }
  return parsed.toLocaleString('zh-CN', { minimumFractionDigits: digits, maximumFractionDigits: digits })
}

function fmtMs(value: unknown): string {
  const parsed = finiteNum(value)
  return parsed !== null && parsed >= 0
    ? `${(parsed / 1000).toFixed(parsed >= 10_000
      ? 0
      : 1).replace(/\.0$/, '')}s`
    : ''
}

/** 积分精度随量级变化：小额（<0.01）给 4 位，避免 0.0043 / 0.0035 被抹平。 */
function creditText(value: unknown): string {
  const parsed = finiteNum(value)
  if (parsed === null) {
    return ''
  }
  const digits = parsed > 0 && parsed < 0.01
    ? 4
    : 3
  return fmtCount(parsed, digits)
}

function shortTime(iso?: string): string {
  if (!iso) {
    return '—'
  }
  const formatted = formatDateTime(iso, 'MM-DD HH:mm:ss', '')
  return formatted || iso.replace('T', ' ').slice(5, 19)
}

function cacheToneClass(value: unknown): string {
  const pct = finiteNum(value)
  if (pct === null)
    return 'text-[var(--text-faint)]'
  if (pct >= 80)
    return 'text-[var(--text-secondary)]'
  if (pct >= 50)
    return 'text-[var(--text-muted)]'
  // 命中率低才是异常，只有这一档用告警色
  return 'text-[var(--amber)]'
}

function outcomeMeta(row: RecentRow): { label: string, dot: string, text: string } {
  switch (row.outcome) {
    case 'completed':
      return { label: '完成', dot: 'var(--emerald)', text: 'var(--text-secondary)' }
    case 'failed':
      return { label: '失败', dot: 'var(--red)', text: 'var(--text-secondary)' }
    case 'client_aborted':
      return { label: '客户端取消', dot: 'var(--text-faint)', text: 'var(--text-faint)' }
    case 'upstream_aborted':
      return { label: '上游中断', dot: 'var(--amber)', text: 'var(--text-secondary)' }
    default:
      return {
        label: text(row.outcome),
        dot: 'var(--text-faint)',
        text: 'var(--text-faint)',
      }
  }
}

function accountLabel(row: RecentRow): string {
  if (!row.account) {
    return '—'
  }
  return props.accountNames?.[row.account] ?? row.account.slice(0, 8)
}

function go(page: number): void {
  emit('update:page', Math.min(props.totalPages, Math.max(1, page)))
}

function changeLimit(value: string | number): void {
  const next = Number(value)
  if (Number.isFinite(next)) {
    emit('update:limit', next)
  }
}
</script>

<template>
  <section class="flex min-h-0 w-full min-w-0 flex-1 flex-col overflow-hidden rounded-[8px] border border-[var(--border-default)] bg-[var(--bg-surface)] shadow-[var(--shadow-xs)]">
    <header class="flex shrink-0 flex-wrap items-center justify-between gap-2 border-b border-[var(--border-subtle)] px-4 py-2.5">
      <div class="flex min-w-0 items-center gap-2">
        <h2 class="truncate text-[14px] font-medium tracking-[-0.01em] text-[var(--text-primary)]">
          最近请求<span class="text-[var(--text-faint)]">（{{ realmLabel }}）</span>
        </h2>
        <p
          v-if="pageStats.total"
          class="mp-mono shrink-0 text-[11px] leading-none text-[var(--text-faint)]"
          :title="`本页 ${pageStats.total} 条 · 失败 ${pageStats.failed} 条 · 平均耗时 ${fmtMs(pageStats.avgLatency) || '—'} · 本页积分合计 ${fmtCount(pageStats.credit, 3)}`"
        >
          本页 {{ pageStats.total }} 条<template v-if="pageStats.failed">
            ·
            <span class="text-[var(--red)]">失败 {{ pageStats.failed }}</span>
          </template> ·
          均耗时 {{ fmtMs(pageStats.avgLatency) || '—' }} ·
          积分 {{ fmtCount(pageStats.credit, 3) }}
        </p>
      </div>

      <div class="flex items-center gap-1.5">
        <label class="relative block">
          <Search :size="13" :stroke-width="1.8" class="pointer-events-none absolute left-2.5 top-1/2 -translate-y-1/2 text-[var(--text-faint)]" />
          <input
            v-model="keyword"
            type="search"
            placeholder="搜索模型、账号或 API Key"
            class="h-[28px] w-[224px] rounded-[6px] border border-[var(--border-default)] bg-[var(--bg-surface)] pl-7 pr-2 text-[12px] text-[var(--text-primary)] outline-none placeholder:text-[var(--text-faint)] focus:border-[var(--border-strong)] max-[860px]:w-[150px]"
          >
        </label>
        <Select
          :model-value="outcome"
          :options="OUTCOMES"
          aria-label="结果筛选"
          @update:model-value="(value) => { outcome = String(value) }"
        />
      </div>
    </header>

    <DataTable
      :empty="keyedRows.length === 0"
      :min-width="1240"
      density="compact"
      aria-label="最近请求"
      class="transition-opacity duration-200"
      :class="{ 'opacity-70': loading }"
    >
      <template #colgroup>
        <col style="width: 124px">
        <col style="width: 150px">
        <col style="width: 158px">
        <col style="width: 112px">
        <col style="width: 44px">
        <!-- 结果列固定 122px：成功行没有摘要，留白不应吃掉整行 -->
        <col style="width: 122px">
        <col style="width: 52px">
        <col style="width: 52px">
        <col style="width: 54px">
        <col style="width: 64px">
        <col style="width: 56px">
        <col style="width: 48px">
        <col style="width: 60px">
        <col style="width: 74px">
        <col style="width: 62px">
      </template>
      <template #empty>
        <p class="text-[12px] text-[var(--text-muted)]">
          {{ hasFilters ? '没有符合条件的请求记录' : '暂无请求记录' }}
        </p>
        <p v-if="!hasFilters" class="text-[11px] text-[var(--text-faint)]">
          该渠道收到第一条真实请求后会出现在这里
        </p>
      </template>
      <template #head>
        <th class="!pl-4 !pr-2.5 !py-2">
          时间
        </th>
        <th class="!px-2.5 !py-2">
          模型
        </th>
        <th class="!px-2.5 !py-2">
          账号
        </th>
        <th class="!px-2.5 !py-2">
          API KEY
        </th>
        <th class="!px-2.5 !py-2">
          模式
        </th>
        <th class="!px-2.5 !py-2">
          结果
        </th>
        <th class="is-num !px-2.5 !py-2">
          耗时
        </th>
        <th class="is-num !px-2.5 !py-2">
          首字
        </th>
        <th class="is-num !px-2.5 !py-2" title="生成速度（tokens/s）">
          速度
        </th>
        <th class="is-num !px-2.5 !py-2">
          输入
        </th>
        <th class="is-num !px-2.5 !py-2">
          输出
        </th>
        <th class="is-num !px-2.5 !py-2">
          思考
        </th>
        <th class="is-num !px-2.5 !py-2" title="Prompt 缓存命中率">
          缓存
        </th>
        <th class="is-num !px-2.5 !py-2 font-semibold">
          总 TOKEN
        </th>
        <th class="is-num !pl-2.5 !pr-4 !py-2">
          积分
        </th>
      </template>
      <template #default>
        <template v-for="{ row, key } in keyedRows" :key="key">
          <tr
            class="border-b border-[var(--border-subtle)] transition-colors last:border-0 hover:bg-[var(--bg-row-hover)]"
            :class="row.outcome === 'failed' ? 'is-failed bg-[var(--red-row)] hover:bg-[var(--red-row-hover)]' : ''"
          >
            <td class="mp-mono overflow-hidden whitespace-nowrap !py-[8px] !pl-4 !pr-2.5 text-[var(--text-secondary)]" :title="row.iso">
              {{ shortTime(row.iso) }}
            </td>
            <td class="overflow-hidden !px-2.5 !py-[8px] text-[var(--text-primary)]" :title="row.reasoning_effort ? `${text(row.model)} (${row.reasoning_effort})` : text(row.model)">
              <div class="flex min-w-0 items-center gap-1.5">
                <span class="truncate font-medium">{{ text(row.model) }}</span>
                <span
                  v-if="row.reasoning_effort"
                  class="shrink-0 rounded-[4px] bg-[var(--bg-effort)] px-1.5 py-[1px] font-mono text-[10px] leading-tight text-[var(--text-secondary)]"
                >{{ row.reasoning_effort }}</span>
              </div>
            </td>
            <td class="overflow-hidden !px-2.5 !py-[8px] text-[var(--text-secondary)]">
              <span class="block truncate" :title="row.account ?? ''">{{ accountLabel(row) }}</span>
            </td>
            <td class="overflow-hidden truncate whitespace-nowrap !px-2.5 !py-[8px] text-[var(--text-muted)]" :title="row.key_name ?? ''">
              {{ text(row.key_name) }}
            </td>
            <td class="overflow-hidden whitespace-nowrap !px-2.5 !py-[8px] text-[var(--text-muted)]">
              {{ row.stream ? '流式' : '非流式' }}
            </td>
            <td class="overflow-hidden !px-2.5 !py-[8px]">
              <div class="flex min-w-0 items-center gap-1.5">
                <span
                  class="h-[5.5px] w-[5.5px] shrink-0 rounded-full"
                  :style="{ background: outcomeMeta(row).dot }"
                />
                <span class="shrink-0 whitespace-nowrap" :style="{ color: outcomeMeta(row).text }">{{ outcomeMeta(row).label }}</span>
                <span
                  v-if="row.status && row.status >= 400"
                  class="mp-mono shrink-0 text-[11px]"
                  :style="{ color: outcomeMeta(row).text }"
                >{{ row.status }}</span>
                <HoverTip v-if="row.message" :text="errorSummary(row)" class="shrink-0">
                  <span
                    tabindex="0"
                    class="grid h-[13px] w-[13px] cursor-help place-items-center rounded-full border border-[var(--border-strong)] font-mono text-[9px] leading-none text-[var(--text-faint)] transition-colors hover:border-[var(--text-faint)] hover:text-[var(--text-secondary)] focus-visible:border-[var(--text-secondary)] focus-visible:text-[var(--text-primary)] focus-visible:outline-none"
                    :aria-label="`完整错误信息：${row.message}`"
                  >i</span>
                </HoverTip>
              </div>
            </td>
            <td class="mp-mono overflow-hidden whitespace-nowrap !px-2.5 !py-[8px] text-right text-[var(--text-secondary)]">
              {{ fmtMs(row.elapsed_ms) }}
            </td>
            <td class="mp-mono overflow-hidden whitespace-nowrap !px-2.5 !py-[8px] text-right text-[var(--text-secondary)]">
              {{ fmtMs(row.ttft_ms) }}
            </td>
            <td class="mp-mono overflow-hidden whitespace-nowrap !px-2.5 !py-[8px] text-right text-[var(--text-secondary)]">
              {{ fmtCount(row.tokens_per_sec, 1) }}
            </td>
            <td class="mp-mono overflow-hidden whitespace-nowrap !px-2.5 !py-[8px] text-right text-[var(--text-muted)]">
              {{ fmtCount(row.prompt_tokens) }}
            </td>
            <td class="mp-mono overflow-hidden whitespace-nowrap !px-2.5 !py-[8px] text-right text-[var(--text-muted)]">
              {{ fmtCount(row.completion_tokens) }}
            </td>
            <td
              class="mp-mono overflow-hidden whitespace-nowrap !px-2.5 !py-[8px] text-right"
              :class="(finiteNum(row.reasoning_tokens) ?? 0) > 0 ? 'text-[var(--text-secondary)]' : 'text-[var(--text-faint)]'"
            >
              {{ fmtCount(row.reasoning_tokens) }}
            </td>
            <td
              data-col="cache"
              class="mp-mono overflow-hidden whitespace-nowrap !px-2.5 !py-[8px] text-right"
              :class="cacheToneClass(row.cache_hit_pct)"
            >
              {{ finiteNum(row.cache_hit_pct) !== null ? `${fmtCount(row.cache_hit_pct, 1)}%` : '' }}
            </td>
            <td class="mp-mono overflow-hidden whitespace-nowrap !px-2.5 !py-[8px] text-right font-semibold text-[var(--text-primary)]">
              {{ fmtCount(row.total_tokens) }}
            </td>
            <td
              data-col="credit"
              class="mp-mono overflow-hidden whitespace-nowrap !py-[8px] !pl-2.5 !pr-4 text-right"
              :class="finiteNum(row.credit) !== null ? 'text-[var(--text-primary)]' : 'text-[var(--text-faint)]'"
              :title="row.credit_source === 'estimated' ? '上游未返回积分，按 Token 与渠道换算率估算，可能与平台实扣存在偏差' : undefined"
            >
              <span v-if="row.credit_source === 'estimated' && (finiteNum(row.credit) ?? 0) > 0" class="mr-[1px] text-[var(--text-faint)]" aria-hidden="true">~</span>{{ creditText(row.credit) }}
            </td>
          </tr>
        </template>
      </template>
    </DataTable>

    <footer class="flex shrink-0 flex-wrap items-center justify-between gap-2 border-t border-[var(--border-subtle)] bg-[var(--bg-subtle)] px-4 py-[9px]">
      <p class="mp-mono min-w-0 truncate text-[11px] font-normal text-[var(--text-faint)]" :title="source">
        数据来源：<span class="not-italic">{{ source || '—' }}</span>
      </p>

      <div class="flex items-center gap-1.5 text-[11px] leading-none text-[var(--text-muted)]">
        <span class="mp-mono whitespace-nowrap text-[var(--text-secondary)]">
          <template v-if="hasFilters">当前页命中 {{ filteredRows.length }} / {{ rows.length }} 条 · </template>第 {{ pageSafe }} / {{ totalPages }} 页 · 共 {{ fmtCount(total) }} 条
        </span>
        <Select
          :model-value="limit"
          :options="limitOptions"
          size="sm"
          aria-label="每页条数"
          trigger-class="w-[90px]"
          @update:model-value="changeLimit"
        />
        <button
          type="button"
          class="inline-flex h-[24px] items-center rounded-[4px] border border-[var(--border-default)] bg-[var(--bg-surface)] px-2 text-[12px] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] disabled:cursor-default disabled:opacity-45"
          :disabled="pageSafe <= 1"
          @click="go(pageSafe - 1)"
        >
          上一页
        </button>
        <template v-for="item in pageItems" :key="String(item)">
          <span v-if="item === 'gap'" class="inline-flex h-[24px] items-center px-1 text-[var(--text-faint)]">…</span>
          <button
            v-else
            type="button"
            class="inline-flex h-[24px] min-w-[24px] items-center justify-center rounded-[4px] border px-[7px] font-mono text-[12px] tabular-nums"
            :class="item === pageSafe
              ? 'border-[var(--accent-ink)] bg-[var(--accent-ink)] font-semibold text-[var(--accent-ink-fg)]'
              : 'border-[var(--border-default)] bg-[var(--bg-surface)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]'"
            @click="go(Number(item))"
          >
            {{ item }}
          </button>
        </template>
        <button
          type="button"
          class="inline-flex h-[24px] items-center rounded-[4px] border border-[var(--border-default)] bg-[var(--bg-surface)] px-2 text-[12px] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] disabled:cursor-default disabled:opacity-45"
          :disabled="pageSafe >= totalPages"
          @click="go(pageSafe + 1)"
        >
          下一页
        </button>
      </div>
    </footer>
  </section>
</template>
