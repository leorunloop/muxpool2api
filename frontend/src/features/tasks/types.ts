export interface SchedulerStatus {
  enabled: boolean
  running: boolean
  lastRun: number | null
  nextRun: number | null
  taskCount: number
  raw: Record<string, unknown>
}

export interface TaskRow {
  id: string
  label: string
  enabled: boolean
  schedule: string
  lastRun: number | null
  nextRun: number | null
  /** 成长任务附带的字段：调度器任务为空默认值，不影响原有表格。 */
  code: string
  description: string
  /** 上游 accept_status：not_accepted / completed / claimed / … */
  status: string
  claimable: boolean
  current: number
  target: number
  rewardCredit: number
  rewardEnergy: number
  unforgeable: boolean
}

export interface ProxySlot {
  id: string
  name: string
  url: string
  enabled: boolean
  bound: number
  label: string
  connected: boolean | null
}

/** 国内版成长福利汇总（GET /tasks 的 summary）。 */
export interface TaskGrowthSummary {
  energy: number
  streakDays: number
  makeupCards: number
  /** 7d/14d/28d 连签档位状态：locked / claimed / 其它视为可兑换。 */
  tierStatuses: Record<'7d' | '14d' | '28d', string>
  /** idle（在家）/ traveling（旅行中）/ arrived（已归来可领奖）/ unknown */
  travelState: string
  lotteryChances: number
}

export interface TaskAccountOption {
  uid: string
  nickname: string
}

export interface TasksSnapshot {
  tasks: TaskRow[]
  summary: TaskGrowthSummary
  /** 后端本次实际查询的国内版账号 uid（留空请求时会回落到默认国内版账号）。 */
  accountUid: string
  accounts: TaskAccountOption[]
  /** 后端在没有任何国内版任务账号时给的提示。 */
  message: string
}

/** 国际版每日打卡：done（今天已打）/ pending（待补）/ disabled（不参与任务）。 */
export type IntlDailyChatStatus = 'done' | 'pending' | 'disabled'

export interface IntlDailyChatAccount {
  uid: string
  nickname: string
  realm: string
  enabled: boolean
  tasksEnabled: boolean
  /** 最近一次每日活跃的时间（毫秒时间戳）。 */
  lastDailyChat: number | null
  status: IntlDailyChatStatus
}
