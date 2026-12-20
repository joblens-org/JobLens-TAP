import { describe, expect, it } from 'vitest'
import { resolveAdminOverviewEnabled } from '../featureFlags'

/**
 * 「资源与作业总览」入口开关：
 * 生产构建默认屏蔽（尚未调试完成），开发环境开放，均可用显式变量覆盖。
 */
describe('resolveAdminOverviewEnabled', () => {
  it('未显式设置时，生产环境屏蔽、开发环境开放', () => {
    expect(resolveAdminOverviewEnabled(undefined, true)).toBe(false)
    expect(resolveAdminOverviewEnabled(undefined, false)).toBe(true)
    expect(resolveAdminOverviewEnabled('', true)).toBe(false)
    expect(resolveAdminOverviewEnabled(null, true)).toBe(false)
  })

  it('显式覆盖优先于环境默认', () => {
    expect(resolveAdminOverviewEnabled('true', true)).toBe(true)
    expect(resolveAdminOverviewEnabled('false', false)).toBe(false)
  })

  it('仅精确的 true 视为开启', () => {
    expect(resolveAdminOverviewEnabled('TRUE', true)).toBe(false)
    expect(resolveAdminOverviewEnabled('1', true)).toBe(false)
    expect(resolveAdminOverviewEnabled('yes', true)).toBe(false)
  })
})
