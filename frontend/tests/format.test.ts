import { describe, expect, it } from 'vitest'
import {
  formatBytes,
  formatCountdown,
  formatDate,
  formatDateTime,
  formatDuration,
  formatNumber,
  formatRelative,
  toMillis,
} from '@/lib/format'

describe('toMillis', () => {
  it('把秒级时间戳换算为毫秒', () => {
    expect(toMillis(1_700_000_000)).toBe(1_700_000_000_000)
  })

  it('原样保留毫秒级时间戳', () => {
    expect(toMillis(1_700_000_000_123)).toBe(1_700_000_000_123)
  })

  it('解析数字字符串与 ISO 字符串', () => {
    expect(toMillis('1700000000')).toBe(1_700_000_000_000)
    expect(toMillis('2026-01-02T03:04:05Z')).toBe(Date.parse('2026-01-02T03:04:05Z'))
  })

  it('非法输入返回 null', () => {
    expect(toMillis(null)).toBeNull()
    expect(toMillis('')).toBeNull()
    expect(toMillis('not-a-date')).toBeNull()
    expect(toMillis(-1)).toBeNull()
  })
})

describe('formatNumber', () => {
  it('默认 0 位小数', () => {
    expect(formatNumber(12.4)).toBe('12')
  })

  it('percent 按百分数展示并除以 100', () => {
    expect(formatNumber(37.5, { kind: 'percent' })).toBe('37.5%')
  })

  it('非法值回落到 fallback', () => {
    expect(formatNumber('abc', { fallback: 'N/A' })).toBe('N/A')
    expect(formatNumber(Number.NaN)).toBe('—')
  })
})

describe('formatDuration / formatBytes', () => {
  it('毫秒、秒、分、小时、天', () => {
    expect(formatDuration(320)).toBe('320 毫秒')
    expect(formatDuration(1_500)).toBe('1.5 秒')
    expect(formatDuration(200_000)).toBe('3 分 20 秒')
    expect(formatDuration(3_900_000)).toBe('1 小时 5 分')
    expect(formatDuration(90_000_000)).toBe('1 天 1 小时')
  })

  it('字节按 1024 进制', () => {
    expect(formatBytes(512)).toBe('512 B')
    expect(formatBytes(1536)).toBe('1.5 KB')
    expect(formatBytes(5 * 1024 * 1024)).toBe('5.0 MB')
  })
})

describe('时间展示', () => {
  it('formatDateTime 支持自定义模板与兜底', () => {
    const millis = new Date(2026, 0, 2, 3, 4, 5).getTime()
    expect(formatDateTime(millis)).toBe('2026-01-02 03:04')
    expect(formatDateTime(millis, 'HH:mm:ss')).toBe('03:04:05')
    expect(formatDateTime('oops', 'YYYY', '--')).toBe('--')
  })

  it('formatDate 只保留日期', () => {
    expect(formatDate(new Date(2026, 4, 6).getTime())).toBe('2026-05-06')
  })

  it('formatRelative 与 formatCountdown 处理过去/未来', () => {
    const now = Date.now()
    expect(formatRelative(now - 60_000, '')).toContain('分钟')
    expect(formatCountdown(now - 1)).toBe('已过期')
    expect(formatCountdown(now + 65_000)).toBe('1 分 5 秒')
  })
})
