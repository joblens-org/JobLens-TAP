/**
 * 请求作用域守卫（fix1 必修5）：joblist 页面的列表/用户组/live 在途请求作废，
 * 真实页面 index.vue 复用。切簇/卸载时 invalidate 立即递增代次——旧在途响应
 * （如 A 集群 live）即使晚于新集群状态落地，写回前校验即被拒绝，不串簇。
 */
export interface RequestGuard {
  /** 发放当前代次令牌（发起新请求时调用） */
  begin: () => number
  /** 响应写回前校验：令牌仍是最新代次才允许写回 */
  isValid: (token: number) => boolean
  /** 立即失效当前全部在途令牌（切簇/卸载；无新请求发出也生效） */
  invalidate: () => void
}

export function createRequestGuard(): RequestGuard {
  let seq = 0
  return {
    begin: () => ++seq,
    isValid: (token: number) => token === seq,
    invalidate: () => {
      seq++
    },
  }
}
