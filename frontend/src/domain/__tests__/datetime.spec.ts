import { afterEach, describe, it, expect, vi } from 'vitest'
import { formatDurationSince, formatServerTimeLocal, formatShortAxisTime, hasTimezoneSuffix, normalizeTs, parseServerTime, toISOWithTZ, withTimezone } from '@/domain/datetime'

afterEach(() => vi.useRealTimers())

describe('query time serialization', () => {
  it.each([
    ['2026-07-01T12:00:00Z', '2026-01-15T10:00:00Z'],
    ['2026-01-01T12:00:00Z', '2026-07-15T10:00:00Z'],
    ['2026-07-01T12:00:00Z', '2026-10-25T01:30:00Z'],
  ])('preserves the selected instant across seasons (now %s, query %s)', (now, selected) => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date(now))
    const date = new Date(selected)
    expect(new Date(toISOWithTZ(date)).getTime()).toBe(date.getTime())
  })

  it.each(['2026-01-15T10:00:00', '2026-07-15T10:00:00'])('uses the selected date offset for local input %s', value => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-10-01T12:00:00Z'))
    expect(Date.parse(withTimezone(value))).toBe(Date.parse(value))
  })

  it.each(['2026-01-15T10:00:00Z', '2026-07-15T10:00:00+08:00', '2026-10-25T02:30:00+01:00'])('preserves an explicit offset: %s', value => {
    expect(withTimezone(value)).toBe(value)
  })
})

describe('hasTimezoneSuffix', () => {
  it('detects Z suffix', () => {
    expect(hasTimezoneSuffix('2026-05-03T09:00:00Z')).toBe(true)
  })
  it('detects +08:00 suffix', () => {
    expect(hasTimezoneSuffix('2026-05-03T09:00:00+08:00')).toBe(true)
  })
  it('false when no tz', () => {
    expect(hasTimezoneSuffix('2026-05-03 09:00:00')).toBe(false)
  })
})

describe('normalizeTs', () => {
  it('converts ISO with Z (Z retained, matches original behavior)', () => {
    expect(normalizeTs('2026-05-03T09:00:00Z')).toBe('2026-05-03 09:00:00Z')
  })
  it('strips timezone offset', () => {
    expect(normalizeTs('2026-05-03T09:00:00+08:00')).toBe('2026-05-03 09:00:00')
  })
  it('strips milliseconds and offset', () => {
    expect(normalizeTs('2026-05-03T09:00:00.500+08:00')).toBe('2026-05-03 09:00:00')
  })
  it('passes through non-ISO', () => {
    expect(normalizeTs('2026-05-03 09:00:00')).toBe('2026-05-03 09:00:00')
  })
  it('empty for null', () => {
    expect(normalizeTs(null)).toBe('')
  })
})

describe('parseServerTime', () => {
  it('treats bare backend time as Asia/Shanghai', () => {
    expect(parseServerTime('2026-09-11 13:00:00')?.toISOString()).toBe('2026-09-11T05:00:00.000Z')
  })

  it('parses explicit +08:00 offset natively', () => {
    expect(parseServerTime('2026-09-11T13:00:00+08:00')?.toISOString()).toBe('2026-09-11T05:00:00.000Z')
  })

  it('parses explicit Z offset natively', () => {
    expect(parseServerTime('2026-09-11T05:00:00Z')?.toISOString()).toBe('2026-09-11T05:00:00.000Z')
  })

  it('treats legacy monitoring history time as Asia/Shanghai', () => {
    expect(parseServerTime('09-11-2026, 13:04:04')?.toISOString()).toBe('2026-09-11T05:04:04.000Z')
  })

  it('returns null for empty and invalid values', () => {
    expect(parseServerTime('')).toBeNull()
    expect(parseServerTime(null)).toBeNull()
    expect(parseServerTime('not-a-time')).toBeNull()
  })
})

describe('job_start_time 双 scope 格式（task1 契约：admin=UTC RFC3339，用户路径=裸上海挂钟串）', () => {
  // 同一 JSON 字段 job_start_time 按请求 scope 呈现两种格式（vizapi jobs.go: admin 行取
  // 调度器真实开始时间输出 UTC RFC3339；普通用户行沿用 toShanghaiTime 裸字符串）。
  // 前端展示链路（formatServerTimeLocal/formatDurationSince → parseServerTime）必须两种都吃。
  const adminFormatted = '2026-09-16T23:07:40Z' // admin scope 真实样例（task1 fixture）
  const userFormatted = '2026-09-17 07:07:40' // 同一时刻的用户路径样例（+08:00 挂钟串）

  it('admin UTC RFC3339 与用户裸上海串解析为同一时刻', () => {
    expect(parseServerTime(adminFormatted)?.toISOString()).toBe('2026-09-16T23:07:40.000Z')
    expect(parseServerTime(userFormatted)?.toISOString()).toBe('2026-09-16T23:07:40.000Z')
  })

  it('时长计算对两种 scope 一致（formatDurationSince 消费 job_start_time）', () => {
    const now = new Date('2026-09-16T23:08:10.000Z')
    expect(formatDurationSince(adminFormatted, now)).toBe('30s')
    expect(formatDurationSince(userFormatted, now)).toBe('30s')
  })

  it('缺失开始时间（后端输出空串）显示占位符而非伪造时间', () => {
    expect(formatServerTimeLocal('')).toBe('-')
    expect(formatDurationSince('', now())).toBe('—')
  })

  function now(): Date {
    return new Date('2026-09-16T23:08:10.000Z')
  }
})

describe('formatServerTimeLocal', () => {
  it('returns placeholder for empty values and preserves invalid text', () => {
    expect(formatServerTimeLocal('')).toBe('-')
    expect(formatServerTimeLocal('not-a-time')).toBe('not-a-time')
  })

  it('formats server time with browser local getters', () => {
    const date = parseServerTime('2026-09-11 13:00:00')
    expect(date).not.toBeNull()
    if (!date) return

    const pad = (n: number) => String(n).padStart(2, '0')
    const expected = `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())} ${pad(date.getHours())}:${pad(date.getMinutes())}:${pad(date.getSeconds())}`

    expect(formatServerTimeLocal('2026-09-11 13:00:00')).toBe(expected)
    expect(formatServerTimeLocal('2026-09-11 13:00:00')).toMatch(/^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}$/)
  })
})

describe('formatShortAxisTime（task-5：时序 x 轴短本地标签，≤14 字符无 T）', () => {
  it('非本地零点 → HH:mm，且与 Date 本地字段一致（解析→格式化接线）', () => {
    const label = formatShortAxisTime('2026-11-04T00:05:00Z')
    expect(label).not.toContain('T')
    expect(label.length).toBeLessThanOrEqual(14)
    const d = new Date('2026-11-04T00:05:00Z')
    if (d.getHours() === 0 && d.getMinutes() === 0) {
      expect(label).toMatch(/^\d{2}-\d{2} 00:00$/)
    } else {
      const pad = (n: number) => String(n).padStart(2, '0')
      expect(label).toBe(`${pad(d.getHours())}:${pad(d.getMinutes())}`)
    }
  })

  it('本地零点标签带日期上下文 → MM-DD HH:mm（跨日窗口可读）', () => {
    const d = new Date()
    d.setHours(0, 0, 0, 0)
    const label = formatShortAxisTime(toISOWithTZ(d))
    expect(label).toMatch(/^\d{2}-\d{2} 00:00$/)
    expect(label.length).toBeLessThanOrEqual(14)
  })

  it('带时区偏移的后端时间戳按本地渲染；无法解析原样返回', () => {
    expect(formatShortAxisTime('not-a-time')).toBe('not-a-time')
    expect(formatShortAxisTime('')).toBe('')
    const label = formatShortAxisTime('2026-11-04T12:34:00+08:00')
    expect(label).not.toContain('T')
    expect(label.length).toBeLessThanOrEqual(14)
  })
})
