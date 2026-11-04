import { describe, expect, it } from 'vitest'

import {
  HOST_BUCKET_BUDGET,
  HOST_DEFAULT_TOPN,
  hostBucketBudget,
  planHostParams,
  type HostParamsPlan,
} from '../hostParams'

/** 与后端同源预算公式（backend/internal/viz/monitor/timeseries_agg.go tsBudgetOver/tsTimeBucketCount）：
 * host = 1 + timeBuckets*(1 + topN*(1+refCount))，timeBuckets = ceil(window/interval)+1，上限 65536。 */
function backendHostBudget(windowMs: number, intervalMs: number, topN: number, refCount: number): number {
  const timeBuckets = Math.ceil(windowMs / intervalMs) + 1
  return 1 + timeBuckets * (1 + topN * (1 + refCount))
}

/** 后端真实校验三件套：预算 ≤65536、interval ∈[60s,1h]、topN ∈[1,20]（前端优先域） */
function expectBackendLegal(windowMs: number, plan: HostParamsPlan): void {
  expect(plan.unsupported).toBe(false)
  expect(plan.topN).toBeGreaterThanOrEqual(1)
  expect(plan.topN).toBeLessThanOrEqual(HOST_DEFAULT_TOPN)
  const intervalMs = plan.interval === '60s' ? 60_000
    : plan.interval === '90s' ? 90_000
      : plan.interval === '2m' ? 120_000
        : plan.interval === '3m' ? 180_000
          : plan.interval === '5m' ? 300_000
            : plan.interval === '10m' ? 600_000
              : plan.interval === '15m' ? 900_000
                : plan.interval === '20m' ? 1_200_000
                  : plan.interval === '30m' ? 1_800_000
                    : plan.interval === '45m' ? 2_700_000
                      : plan.interval === '1h' ? 3_600_000
                        : Number.NaN
  expect(Number.isNaN(intervalMs)).toBe(false) // 整秒/整分合法粒度，无 Go duration 小数
  expect(intervalMs).toBeLessThanOrEqual(3_600_000)
  expect(hostBucketBudget(windowMs, intervalMs, plan.topN, plan.refEstimate)).toBeLessThanOrEqual(HOST_BUCKET_BUDGET)
  expect(backendHostBudget(windowMs, intervalMs, plan.topN, plan.refEstimate)).toBeLessThanOrEqual(65536)
}

describe('hostBucketBudget', () => {
  it('与后端公式逐点同源（timeBuckets=ceil+1）', () => {
    expect(hostBucketBudget(3_600_000, 60_000, 20, 52)).toBe(backendHostBudget(3_600_000, 60_000, 20, 52))
    expect(hostBucketBudget(3_600_000, 60_000, 20, 52)).toBe(64_722)
    expect(hostBucketBudget(21_600_000, 300_000, 20, 44)).toBe(65_774)
  })
})

describe('planHostParams', () => {
  it('小集群（含空集）保持窗口缺省粒度与 Top20，不降级', () => {
    for (const refEstimate of [0, 1, 5, 32]) {
      const plan = planHostParams(3_600_000, 60_000, refEstimate)
      expect(plan).toEqual({ interval: '60s', topN: 20, degraded: false, unsupported: false, refEstimate })
    }
    expect(planHostParams(21_600_000, 300_000, 43)).toEqual({
      interval: '5m', topN: 20, degraded: false, unsupported: false, refEstimate: 43,
    })
    expect(planHostParams(86_400_000, 900_000, 32)).toEqual({
      interval: '15m', topN: 20, degraded: false, unsupported: false, refEstimate: 32,
    })
  })

  it('1h 窗 53 条：默认 60s 超预算，优先保 Top20 加粗到 90s', () => {
    const plan = planHostParams(3_600_000, 60_000, 53)
    expect(plan).toEqual({ interval: '90s', topN: 20, degraded: true, unsupported: false, refEstimate: 53 })
    expectBackendLegal(3_600_000, plan)
  })

  it('6h 窗 44 条：5m 超预算，加粗到 10m 且保 Top20', () => {
    const plan = planHostParams(21_600_000, 300_000, 44)
    expect(plan).toEqual({ interval: '10m', topN: 20, degraded: true, unsupported: false, refEstimate: 44 })
    expectBackendLegal(21_600_000, plan)
  })

  it('24h 窗 33 条：15m 超预算，加粗到 20m 且保 Top20', () => {
    const plan = planHostParams(86_400_000, 900_000, 33)
    expect(plan).toEqual({ interval: '20m', topN: 20, degraded: true, unsupported: false, refEstimate: 33 })
    expectBackendLegal(86_400_000, plan)
  })

  it('1000 条保守上界三档窗口：interval 沿阶梯加粗（保 Top20 优先）、仍超再减 TopN', () => {
    // 1h 窗：30m 粒度 tb=3 → 1+3*(1+20*1001)=60064 ≤65536，无需到 1h、Top20 保住
    const oneHour = planHostParams(3_600_000, 60_000, 1000)
    expect(oneHour).toEqual({ interval: '30m', topN: 20, degraded: true, unsupported: false, refEstimate: 1000 })
    expectBackendLegal(3_600_000, oneHour)

    // 6h 窗：阶梯到 1h 仍超（1+7*20021=140148），1h 下收缩 TopN 至 9（1+7*9010=63071）
    const sixHours = planHostParams(21_600_000, 300_000, 1000)
    expect(sixHours).toEqual({ interval: '1h', topN: 9, degraded: true, unsupported: false, refEstimate: 1000 })
    expectBackendLegal(21_600_000, sixHours)

    // 24h 窗：1h 下 TopN=2（1+25*2003=50076；TopN=3 时 75101 超限）
    const day = planHostParams(86_400_000, 900_000, 1000)
    expect(day).toEqual({ interval: '1h', topN: 2, degraded: true, unsupported: false, refEstimate: 1000 })
    expectBackendLegal(86_400_000, day)
  })

  it('超过 1000：明确不支持（服务端授权配对上限）；非有限估计回退保守 1000 仍受支持', () => {
    for (const refEstimate of [1001, 1500]) {
      const plan = planHostParams(3_600_000, 60_000, refEstimate)
      expect(plan.unsupported).toBe(true)
      expect(plan.refEstimate).toBe(refEstimate)
    }
    // 快照缺失/脏数据（NaN/Infinity）走 1000 保守上界，属受支持规模而非超限
    for (const refEstimate of [Number.NaN, Number.POSITIVE_INFINITY]) {
      const plan = planHostParams(3_600_000, 60_000, refEstimate)
      expect(plan.unsupported).toBe(false)
      expect(plan.refEstimate).toBe(1000)
      expectBackendLegal(3_600_000, plan)
    }
  })

  it('降级结果全参数域可被后端校验接受（三窗 × 代表规模扫描）', () => {
    for (const [windowMs, defaultIntervalMs] of [
      [3_600_000, 60_000], [21_600_000, 300_000], [86_400_000, 900_000],
    ] as const) {
      for (const refEstimate of [0, 33, 44, 53, 74, 97, 500, 900, 1000]) {
        expectBackendLegal(windowMs, planHostParams(windowMs, defaultIntervalMs, refEstimate))
      }
    }
  })
})
