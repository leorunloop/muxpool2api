import type {
  IntlDailyChatAccount,
  IntlDailyChatStatus,
  ProxySlot,
  SchedulerStatus,
  TaskAccountOption,
  TaskGrowthSummary,
  TaskRow,
  TasksSnapshot,
} from './types'
import { asBoolOr as asBool, asRecord, asRows, asLooseText as asText } from '@/lib/coerce'

/** 后端时间可能是秒/毫秒时间戳，也可能是 ISO 字符串；统一成毫秒。 */
export function toTimestamp(value: unknown): number | null {
  if (typeof value === 'number' && Number.isFinite(value)) {
    // 0 表示“尚未执行”，不能当成 1970-01-01 渲染
    if (value <= 0) {
      return null
    }
    return value > 10_000_000_000
      ? value
      : value * 1000
  }
  if (typeof value === 'string' && value !== '') {
    const parsed = Date.parse(value)
    if (Number.isFinite(parsed)) {
      return parsed
    }
    const numeric = Number(value)
    if (Number.isFinite(numeric) && numeric > 0) {
      return numeric > 10_000_000_000
        ? numeric
        : numeric * 1000
    }
  }
  return null
}

export function normalizeScheduler(raw: unknown): SchedulerStatus {
  const record = asRecord(raw)
  const status = asRecord(record.status)
  const source = Object.keys(status).length > 0
    ? status
    : record
  return {
    enabled: asBool(source.enabled ?? source.scheduler_enabled),
    running: asBool(source.running ?? source.is_running),
    lastRun: toTimestamp(source.last_run_time ?? source.last_run),
    nextRun: toTimestamp(source.next_run_time ?? source.next_run),
    taskCount: asRows(source.tasks ?? source.task_list).length,
    raw: source,
  }
}

const TASK_LABELS: Record<string, string> = {
  checkin: '自动签到',
  refresh: 'Token 刷新',
  claim: '积分领取',
}

/** 可领奖判定：上游已完成（completed）且未领过；进度已达标但状态没刷新时同样可领。 */
function isClaimable(status: string, current: number, target: number): boolean {
  if (status === 'claimed' || status === 'not_accepted')
    return false
  if (status === 'completed' || status === 'claimable')
    return true
  return target > 0 && current >= target
}

export function normalizeTaskRow(input: unknown, index = 0): TaskRow {
  const row = asRecord(input)
  const id = asText(row.id ?? row.key ?? row.task ?? row.task_code, `task-${index}`)
  const status = asText(row.status, '')
  const current = Number(row.current ?? 0) || 0
  const target = Number(row.target ?? 0) || 0
  return {
    id,
    label: asText(row.label ?? row.name, TASK_LABELS[id] ?? id),
    enabled: asBool(row.enabled, true),
    schedule: asText(row.schedule ?? row.cron ?? row.interval, '—'),
    lastRun: toTimestamp(row.last_run_time ?? row.last_run),
    nextRun: toTimestamp(row.next_run_time ?? row.next_run),
    code: asText(row.task_code ?? row.code, id),
    description: asText(row.description),
    status,
    claimable: isClaimable(status, current, target),
    current,
    target,
    rewardCredit: Number(row.reward_credit ?? 0) || 0,
    rewardEnergy: Number(row.reward_energy ?? 0) || 0,
    unforgeable: asBool(row.unforgeable, false),
  }
}

export function normalizeTasks(raw: unknown): TaskRow[] {
  return normalizeTasksSnapshot(raw).tasks
}

function normalizeTierStatuses(value: unknown, redemption?: unknown): Record<'7d' | '14d' | '28d', string> {
  const record = asRecord(value)
  const fallback = asRecord(redemption)
  return {
    '7d': asText(record['7d'] ?? fallback.tier_7d_status, 'locked'),
    '14d': asText(record['14d'] ?? fallback.tier_14d_status, 'locked'),
    '28d': asText(record['28d'] ?? fallback.tier_28d_status, 'locked'),
  }
}

export function normalizeGrowthSummary(raw: unknown): TaskGrowthSummary {
  const record = asRecord(raw)
  const travel = asRecord(record.travel)
  return {
    energy: Number(record.energy ?? 0) || 0,
    streakDays: Number(record.streak_days ?? 0) || 0,
    makeupCards: Number(record.makeup_cards ?? 0) || 0,
    tierStatuses: normalizeTierStatuses(record.tier_statuses, record.redemption_status),
    travelState: asText(travel.state, 'unknown'),
    lotteryChances: Number(record.lottery_chances ?? 0) || 0,
  }
}

export function normalizeTaskAccounts(raw: unknown): TaskAccountOption[] {
  return asRows(raw)
    .map((item) => {
      const row = asRecord(item)
      const uid = asText(row.uid)
      if (uid === '')
        return null
      return {
        uid,
        nickname: asText(row.nickname, uid.slice(0, 8)),
      }
    })
    .filter((item): item is TaskAccountOption => item !== null)
}

/** GET /tasks 整体快照：任务清单 + 成长汇总 + 可切换账号 + 空池提示。 */
export function normalizeTasksSnapshot(raw: unknown): TasksSnapshot {
  const record = asRecord(raw)
  const rows = asRows(record.tasks ?? record.items ?? raw)
  const accounts = normalizeTaskAccounts(record.accounts)
  const account = asRecord(record.account)
  return {
    tasks: rows.map((item, index) => normalizeTaskRow(item, index)),
    summary: normalizeGrowthSummary(record.summary),
    accountUid: asText(account.uid) !== ''
      ? asText(account.uid)
      : accounts[0]?.uid ?? '',
    accounts,
    message: asText(record.msg),
  }
}

/** 是否属于「今天」（本地时区），每日活跃是按本地零点翻页的。 */
function isSameLocalDay(timestamp: number | null, now: number): boolean {
  if (timestamp === null)
    return false
  const a = new Date(timestamp)
  const b = new Date(now)
  return a.getFullYear() === b.getFullYear()
    && a.getMonth() === b.getMonth()
    && a.getDate() === b.getDate()
}

function dailyStatusOf(
  explicit: unknown,
  enabled: boolean,
  tasksEnabled: boolean,
  lastDailyChat: number | null,
  now: number,
): IntlDailyChatStatus {
  const raw = asText(explicit).toLowerCase()
  if (raw === 'done' || raw === 'completed' || raw === 'checked' || raw === 'finished')
    return 'done'
  if (raw === 'disabled' || raw === 'off' || raw === 'skipped')
    return 'disabled'
  if (!enabled || !tasksEnabled)
    return 'disabled'
  if (raw === 'pending' || raw === 'not_started')
    return 'pending'
  return isSameLocalDay(lastDailyChat, now)
    ? 'done'
    : 'pending'
}

/**
 * 国际版每日打卡账号：GET /accounts?realm=intl 的账号视图归一。
 * 今天的判断按本地日期比较 lastDailyChat；后端若直接给 dailyChatStatus 则以它为准。
 */
export function normalizeIntlDailyChatAccounts(raw: unknown, now = Date.now()): IntlDailyChatAccount[] {
  const record = asRecord(raw)
  const rows = asRows(record.accounts ?? record.data ?? raw)
  return rows
    .map((item) => {
      const row = asRecord(item)
      const uid = asText(row.uid)
      if (uid === '' || asText(row.realm, 'intl') !== 'intl')
        return null
      const enabled = asBool(row.enabled, true)
      const tasksEnabled = asBool(row.tasksEnabled ?? row.tasks_enabled, true)
      const lastDailyChat = toTimestamp(row.lastDailyChat ?? row.last_daily_chat)
      return {
        uid,
        nickname: asText(row.nickname, uid.slice(0, 8)),
        realm: 'intl',
        enabled,
        tasksEnabled,
        lastDailyChat,
        status: dailyStatusOf(
          row.dailyChatStatus ?? row.daily_chat_status,
          enabled,
          tasksEnabled,
          lastDailyChat,
          now,
        ),
      }
    })
    .filter((item): item is IntlDailyChatAccount => item !== null)
}

/** 今天还没打卡、且任务开关打开的账号 uid（批量补卡的精确名单）。 */
export function pendingDailyChatUids(accounts: IntlDailyChatAccount[]): string[] {
  return accounts.filter(account => account.status === 'pending').map(account => account.uid)
}

export function normalizeProxySlots(raw: unknown): ProxySlot[] {
  const record = asRecord(raw)
  return asRows(record.slots ?? raw).map((item, index) => {
    const row = asRecord(item)
    return {
      id: asText(row.id ?? row.slot_id, `slot-${index}`),
      name: asText(row.name ?? row.label, `槽位 ${index + 1}`),
      url: asText(row.url),
      enabled: asBool(row.enabled, true),
      bound: Number(row.bound ?? row.bound_accounts ?? 0) || 0,
      label: asText(row.label),
      connected: typeof row.connected === 'boolean'
        ? row.connected
        : null,
    }
  })
}
