/**
 * host 时序请求参数规划（review #3 适配，纯函数无 Vue 依赖）。
 *
 * 后端桶预算契约不变（backend/internal/viz/monitor/timeseries_agg.go）：
 *   host 模式 1 + timeBuckets*(1 + topN*(1 + refCount)) <= 65536，
 *   timeBuckets = ceil((to-from)/interval)+1；interval ∈[60s,1h]；显式 topN ∈[1,50]；
 *   授权配对去重后 ≤1000（超过即被后端拒绝，属明确范围限制，前端不得试图绕开）。
 *
 * 前端规划策略（brief F2）：以当前集群快照 total 保守估计 refCount（(tag,jobid) 配对数
 * 上界），优先保持 Top20、把 interval 沿整秒/整分合法粒度阶梯加粗到 ≤1h；仍超预算再减
 * topN。快照失败/partial 时用 1000 保守上界；估计超过 1000 判为不支持（页面明示限制，
 * 不发送必然被拒的请求）。窗口（档位）与 none 曲线参数不受本规划影响。
 */

/** ES search.max_buckets（与后端 tsBucketBudget 同源） */
export const HOST_BUCKET_BUDGET = 65536

/** 服务端授权配对去重上限（与后端 tsMaxRefs 同源） */
export const HOST_MAX_REFS = 1000

/** 前端优先保持的 TopN（后端缺省值，降级时只在 [1,该值] 内收缩） */
export const HOST_DEFAULT_TOPN = 20

/** 合法粒度阶梯：整秒/整分 Go duration，升序，上限 1h（禁止小数 duration 造成截断） */
const INTERVAL_LADDER: ReadonlyArray<{ label: string; ms: number }> = [
  { label: '60s', ms: 60_000 },
  { label: '90s', ms: 90_000 },
  { label: '2m', ms: 120_000 },
  { label: '3m', ms: 180_000 },
  { label: '5m', ms: 300_000 },
  { label: '10m', ms: 600_000 },
  { label: '15m', ms: 900_000 },
  { label: '20m', ms: 1_200_000 },
  { label: '30m', ms: 1_800_000 },
  { label: '45m', ms: 2_700_000 },
  { label: '1h', ms: 3_600_000 },
]

/** 与后端 tsBudgetOver("host")+tsTimeBucketCount 逐点同源的预算上界 */
export function hostBucketBudget(windowMs: number, intervalMs: number, topN: number, refCount: number): number {
  const timeBuckets = Math.ceil(windowMs / intervalMs) + 1
  return 1 + timeBuckets * (1 + topN * (1 + refCount))
}

export interface HostParamsPlan {
  /** 实际请求 interval（Go duration 字符串） */
  interval: string
  /** 实际请求 topN ∈[1,20] */
  topN: number
  /** true = interval 加粗或 topN 收缩（页面须明示降级；恢复非降级后提示消失） */
  degraded: boolean
  /** true = 估计超过服务端 1000 上限（页面明示支持限制，不发送 host 请求） */
  unsupported: boolean
  /** 本次规划使用的 refCount 估计（页面文案引用） */
  refEstimate: number
}

/** 估计值归一：非有限数（快照缺失/脏数据）回退保守上界；整数化向下取整 */
function normalizeRefEstimate(value: number): number {
  if (!Number.isFinite(value)) return HOST_MAX_REFS
  return Math.max(0, Math.floor(value))
}

function fits(windowMs: number, intervalMs: number, topN: number, refCount: number): boolean {
  return hostBucketBudget(windowMs, intervalMs, topN, refCount) <= HOST_BUCKET_BUDGET
}

/**
 * 为 host 模式规划 (interval, topN)：
 * 1. 估计 > 1000 → unsupported（服务端明确上限，页面明示，不偷偷取消约束）；
 * 2. 优先 Top20：从窗口缺省粒度起沿阶梯加粗，首个满足预算的粒度即用（缺省满足则不降级）；
 * 3. 粒度加粗到 1h 仍超预算 → 在 1h 下从 20 收缩 topN 到首个满足值。
 * 窗口 windowMs 恒取档位窗长：不缩短窗口、不截作业、不抬高预算。
 */
export function planHostParams(windowMs: number, defaultIntervalMs: number, refCountEstimate: number): HostParamsPlan {
  const refEstimate = normalizeRefEstimate(refCountEstimate)
  if (refEstimate > HOST_MAX_REFS) {
    return { interval: INTERVAL_LADDER[INTERVAL_LADDER.length - 1].label, topN: HOST_DEFAULT_TOPN, degraded: true, unsupported: true, refEstimate }
  }
  // 阶梯 1：保 Top20，从缺省粒度起加粗（缺省本身满足 → 不降级）
  for (const step of INTERVAL_LADDER) {
    if (step.ms < defaultIntervalMs) continue
    if (fits(windowMs, step.ms, HOST_DEFAULT_TOPN, refEstimate)) {
      return { interval: step.label, topN: HOST_DEFAULT_TOPN, degraded: step.ms !== defaultIntervalMs, unsupported: false, refEstimate }
    }
  }
  // 阶梯 2：粒度已到上限 1h，收缩 TopN（保最大可用值）
  const coarsest = INTERVAL_LADDER[INTERVAL_LADDER.length - 1]
  for (let topN = HOST_DEFAULT_TOPN; topN >= 1; topN--) {
    if (fits(windowMs, coarsest.ms, topN, refEstimate)) {
      return { interval: coarsest.label, topN, degraded: true, unsupported: false, refEstimate }
    }
  }
  // 理论不可达（windowMs ≤24h 且 refEstimate ≤1000 时 1h/topN=1 恒满足），防御性兜底
  return { interval: coarsest.label, topN: 1, degraded: true, unsupported: true, refEstimate }
}
