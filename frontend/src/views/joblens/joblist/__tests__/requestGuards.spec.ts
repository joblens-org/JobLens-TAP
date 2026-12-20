import { describe, expect, it } from 'vitest'

import { createRequestGuard } from '../requestGuards'

describe('createRequestGuard（真实行为：令牌发放/校验/失效，joblist 页面复用）', () => {
  it('新令牌有效；更新代次使旧令牌失效（乱序响应保护）', () => {
    const guard = createRequestGuard()
    const a = guard.begin()
    expect(guard.isValid(a)).toBe(true)
    const b = guard.begin() // 新请求代次（新筛选/新集群）
    expect(guard.isValid(b)).toBe(true)
    expect(guard.isValid(a)).toBe(false) // 旧在途响应不得写回
    expect(guard.begin()).not.toBe(b) // 令牌单调
  })

  it('必修5 时序：A live 在途 → 切簇 invalidate（B live 尚未发出）→ A 落地不得写回', () => {
    const guard = createRequestGuard()
    const aLive = guard.begin() // A 的 live 请求在途
    guard.invalidate() // switchCluster 同步失效：不等 B 的列表/live 发出
    expect(guard.isValid(aLive)).toBe(false) // A 落地被拒，复合键同 tag/jobid 也不得串簇
    const bLive = guard.begin() // B 的 live 请求随后发出
    expect(guard.isValid(bLive)).toBe(true) // B 自己的响应正常写回
  })

  it('invalidate 幂等累积：多次失效后旧令牌恒假，新令牌从新代次起有效', () => {
    const guard = createRequestGuard()
    const old = guard.begin()
    guard.invalidate()
    guard.invalidate()
    expect(guard.isValid(old)).toBe(false)
    const fresh = guard.begin()
    expect(guard.isValid(fresh)).toBe(true)
    guard.invalidate()
    expect(guard.isValid(fresh)).toBe(false)
  })
})
