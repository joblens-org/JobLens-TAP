import { afterEach, describe, it, expect, vi } from 'vitest'
import { formatServerTimeLocal, hasTimezoneSuffix, normalizeTs, parseServerTime, toISOWithTZ, withTimezone } from '@/domain/datetime'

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
