import { describe, expect, it } from 'vitest'

import { formatServerTimeLocal } from '@/domain/datetime'

import { tokenExpiry } from '../tokenExpiry'

const NOW = new Date('2026-11-07T00:00:00Z')

describe('tokenExpiry（Agent token 到期视图）', () => {
  it('远期到期：剩余天数取整、不警示、label 为绝对本地时间 + 相对描述', () => {
    const view = tokenExpiry('2026-12-07T00:00:00Z', NOW)
    expect(view.expiring).toBe(false)
    expect(view.expired).toBe(false)
    expect(view.daysLeft).toBe(30)
    expect(view.label).toBe(`${formatServerTimeLocal('2026-12-07T00:00:00Z')} (in 30 days)`)
  })

  it('临期（≤7 天）：expiring=true', () => {
    const view = tokenExpiry('2026-11-13T00:00:00Z', NOW)
    expect(view.expiring).toBe(true)
    expect(view.daysLeft).toBe(6)
    expect(view.label).toContain('in 6 days')
  })

  it('不足一天：daysLeft=0，仍属临期，相对描述为 <1 day', () => {
    const view = tokenExpiry('2026-11-07T12:00:00Z', NOW)
    expect(view.daysLeft).toBe(0)
    expect(view.expiring).toBe(true)
    expect(view.label).toContain('expires in <1 day')
  })

  it('已到期 / 无法解析：expired=true，label 不抛错', () => {
    expect(tokenExpiry('2026-11-01T00:00:00Z', NOW).expired).toBe(true)
    const bad = tokenExpiry('not-a-date', NOW)
    expect(bad.expired).toBe(true)
    expect(typeof bad.label).toBe('string')
    expect(tokenExpiry('', NOW).expired).toBe(true)
  })
})
