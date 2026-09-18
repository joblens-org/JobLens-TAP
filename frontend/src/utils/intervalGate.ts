/** 固定间隔闸门：首轮立即放行，间隔内保持关闭；用于轮询里降频慢变量任务。 */
export function createIntervalGate(intervalMs: number, clock: () => number = Date.now): { due: () => boolean } {
  let last = Number.NEGATIVE_INFINITY
  return {
    due(): boolean {
      const now = clock()
      if (now - last < intervalMs) return false
      last = now
      return true
    },
  }
}
