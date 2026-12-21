import type { Component } from 'vue'
import {
  Bot,
  Boxes,
  ChartColumn,
  Clapperboard,
  Clock,
  KeyRound,
  LayoutDashboard,
  Settings,
  Users,
} from 'lucide-vue-next'

export type NavCount = 'accounts' | 'keys'

export interface NavEntry {
  to: string
  label: string
  icon: Component
  count?: NavCount
}

/** 侧栏与顶栏共用的唯一导航清单：标题与图标不允许两处各写一份。 */
export const NAV_ENTRIES: NavEntry[] = [
  { to: '/overview', label: '总览', icon: LayoutDashboard },
  {
    to: '/accounts',
    label: '账号池',
    icon: Users,
    count: 'accounts',
  },
  { to: '/models', label: '模型层', icon: Boxes },
  {
    to: '/keys',
    label: 'API Key',
    icon: KeyRound,
    count: 'keys',
  },
  { to: '/usage', label: '用量统计', icon: ChartColumn },
  { to: '/tasks', label: '后台任务', icon: Clock },
  { to: '/media', label: '媒体生成', icon: Clapperboard },
  { to: '/agents', label: '智能体配置', icon: Bot },
  { to: '/settings', label: '系统设置', icon: Settings },
]

export function navEntryFor(path: string): NavEntry | undefined {
  return NAV_ENTRIES.find(entry => entry.to === path)
    ?? NAV_ENTRIES.find(entry => path.startsWith(`${entry.to}/`))
}
